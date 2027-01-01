package manager

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"syscall"
	"time"

	"omamox/internal/model"
)

const (
	defaultOmarchyManifestBase = "https://nightly.omarchy.org"
	defaultOmarchyISOName      = "omarchy-4.6.3"
	defaultOmarchyISODesc      = "Official Omarchy 4.6.3 installer ISO"
	defaultPullDiskSpaceBuffer = int64(512 * 1024 * 1024) // 512 MiB headroom
)

type omarchyManifest struct {
	Version   string             `json:"version"`
	Channel   string             `json:"channel"`
	URL       string             `json:"url"`
	SHA256    string             `json:"sha256"`
	Size      int64              `json:"size,omitempty"`
	SizeBytes int64              `json:"size_bytes,omitempty"`
	VM        *omarchyImageEntry `json:"vm,omitempty"`
	Cloud     *omarchyCloudEntry `json:"cloud,omitempty"`
}

type omarchyImageEntry struct {
	URL       string `json:"url"`
	QCOW2URL  string `json:"qcow2_url,omitempty"`
	SHA256    string `json:"sha256,omitempty"`
	Version   string `json:"version,omitempty"`
	Size      int64  `json:"size,omitempty"`
	SizeBytes int64  `json:"size_bytes,omitempty"`
}

type omarchyCloudEntry struct {
	URL       string                        `json:"url,omitempty"`
	QCOW2URL  string                        `json:"qcow2_url,omitempty"`
	SHA256    string                        `json:"sha256,omitempty"`
	Version   string                        `json:"version,omitempty"`
	Size      int64                         `json:"size,omitempty"`
	SizeBytes int64                         `json:"size_bytes,omitempty"`
	X8664     *omarchyImageEntry            `json:"x86_64,omitempty"`
	AArch64   *omarchyImageEntry            `json:"aarch64,omitempty"`
	Arches    map[string]*omarchyImageEntry `json:"arches,omitempty"`
}

func isOmarchyCloudImageName(names ...string) bool {
	for _, n := range names {
		if strings.Contains(strings.ToLower(n), "omarchy-cloud") {
			return true
		}
	}
	return false
}

func hostArchName() string {
	if runtime.GOARCH == "arm64" {
		return "aarch64"
	}
	return "x86_64"
}

func (m *Manager) manifestBase() string {
	if m != nil && strings.TrimSpace(m.ops.manifestBaseURL) != "" {
		return strings.TrimRight(strings.TrimSpace(m.ops.manifestBaseURL), "/")
	}
	return defaultOmarchyManifestBase
}

type pullSpec struct {
	URL       string
	Name      string
	Kind      model.ImageKind
	Desc      string
	SHA256    string
	TinyReady bool
}

func newPullHTTPClient(headerTimeout time.Duration, maxRedirects int) *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			ResponseHeaderTimeout: headerTimeout,
		},
		CheckRedirect: func(r *http.Request, via []*http.Request) error {
			if len(via) >= maxRedirects {
				return fmt.Errorf("stopped after %d redirects", maxRedirects)
			}
			_, err := validatePullURL(r.URL.String())
			return err
		},
	}
}

func fetchOmarchyManifest(manifestURL string) (*omarchyManifest, error) {
	if _, err := validatePullURL(manifestURL); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, manifestURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := newPullHTTPClient(10*time.Second, 5).Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch Omarchy manifest (%s): %w", manifestURL, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetch Omarchy manifest (%s): unexpected HTTP status %s", manifestURL, resp.Status)
	}
	var mf omarchyManifest
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&mf); err != nil {
		return nil, fmt.Errorf("decode Omarchy manifest (%s): %w", manifestURL, err)
	}
	return &mf, nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func pickCloudEntry(c *omarchyCloudEntry, arch string) (urlStr, sha, ver string, size int64) {
	if c == nil {
		return "", "", "", 0
	}
	var entry *omarchyImageEntry
	if arch == "aarch64" {
		entry = c.AArch64
	} else {
		entry = c.X8664
	}
	if entry == nil && c.Arches != nil {
		entry = c.Arches[arch]
	}
	if entry != nil {
		urlStr = firstNonEmpty(entry.QCOW2URL, entry.URL)
		sha = strings.TrimSpace(entry.SHA256)
		ver = strings.TrimSpace(entry.Version)
		size = firstPositiveInt64(entry.Size, entry.SizeBytes)
	}
	urlStr = firstNonEmpty(urlStr, c.QCOW2URL, c.URL)
	sha = firstNonEmpty(sha, c.SHA256)
	ver = firstNonEmpty(ver, c.Version)
	size = firstPositiveInt64(size, c.Size, c.SizeBytes)
	return urlStr, sha, ver, size
}

func (m *Manager) resolvePullShortcut(spec pullSpec) (pullSpec, error) {
	return m.resolvePullShortcutForArch(spec, hostArchName())
}

func (m *Manager) resolvePullShortcutForArch(spec pullSpec, arch string) (pullSpec, error) {
	shortcut := strings.ToLower(strings.TrimSpace(spec.URL))
	channel := "stable"
	explicitChannel := false
	if strings.HasSuffix(shortcut, "-edge") {
		channel = "edge"
		explicitChannel = true
	} else if strings.HasSuffix(shortcut, "-rc") {
		channel = "rc"
		explicitChannel = true
	} else if strings.HasSuffix(shortcut, "-stable") {
		channel = "stable"
		explicitChannel = true
	}

	switch shortcut {
	case "", "omarchy-cloud", "omarchy-cloud-stable", "omarchy-cloud-rc", "omarchy-cloud-edge":
		if !explicitChannel {
			channel = m.hostCloudTrack()
		}
		if envURL := strings.TrimSpace(os.Getenv("OMAMOX_CLOUD_IMAGE_URL")); envURL != "" && !explicitChannel {
			spec.URL = envURL
			spec.Name = firstNonEmpty(spec.Name, "omarchy-cloud")
			if spec.Kind == "" {
				spec.Kind = model.ImageKindBase
			}
			spec.Desc = firstNonEmpty(spec.Desc, fmt.Sprintf("Omarchy Cloud (%s)", arch))
			spec.TinyReady = true
			return spec, nil
		}
		var candidates []string
		if explicitChannel {
			candidates = []string{cloudChannelName(channel, arch), channel}
		} else {
			candidates = cloudManifestCandidates(channel, arch)
		}
		var mf *omarchyManifest
		var imgURL, imgSHA, imgVer string
		var lastErr error
		sawManifest := false
		for _, cand := range candidates {
			candMF, cerr := fetchOmarchyManifest(fmt.Sprintf("%s/%s/latest.json", m.manifestBase(), cand))
			if cerr != nil {
				lastErr = cerr
				continue
			}
			sawManifest = true
			if u, s, v, _ := pickCloudEntry(candMF.Cloud, arch); u != "" {
				mf, imgURL, imgSHA, imgVer = candMF, u, s, v
				break
			}
		}
		if imgURL == "" {
			if !sawManifest && lastErr != nil {
				return pullSpec{}, lastErr
			}
			return pullSpec{}, fmt.Errorf(
				"%w: Omarchy Cloud image (%s/%s) is not yet published in latest.json — build and import locally with omarchy-cloud-make/omarchy-cloud-export + `omamox image import`, set OMAMOX_CLOUD_IMAGE_URL, or pull `omarchy-vm` / `omarchy-iso`",
				ErrNotFound, channel, arch,
			)
		}
		imgVer = firstNonEmpty(imgVer, mf.Version)
		defaultName := "omarchy-cloud"
		if imgVer != "" {
			defaultName = "omarchy-cloud-" + imgVer
		} else if channel == "edge" {
			defaultName = "omarchy-cloud-edge"
		}
		spec.URL = imgURL
		spec.Name = firstNonEmpty(spec.Name, defaultName)
		if spec.Kind == "" {
			spec.Kind = model.ImageKindBase
		}
		spec.Desc = firstNonEmpty(spec.Desc, strings.TrimSpace(fmt.Sprintf("Omarchy %s %s (%s)", cloudTrackLabel(channel), imgVer, arch)))
		spec.SHA256 = firstNonEmpty(spec.SHA256, imgSHA)
		spec.TinyReady = true
		return spec, nil

	case "omarchy-vm", "omarchy-vm-edge":
		mf, err := fetchOmarchyManifest(fmt.Sprintf("%s/%s/latest.json", m.manifestBase(), channel))
		if err != nil {
			return pullSpec{}, err
		}
		if mf.VM == nil || strings.TrimSpace(mf.VM.URL) == "" {
			return pullSpec{}, fmt.Errorf("%w: Omarchy VM image (%s) not found in latest.json", ErrNotFound, channel)
		}
		ver := strings.TrimSpace(mf.Version)
		defaultName := shortcut
		if ver != "" {
			defaultName = "omarchy-" + ver
			if channel == "edge" {
				defaultName = "omarchy-edge-" + ver
			}
		}
		spec.URL = strings.TrimSpace(mf.VM.URL)
		spec.Name = firstNonEmpty(spec.Name, defaultName)
		if spec.Kind == "" {
			spec.Kind = model.ImageKindBase
		}
		spec.Desc = firstNonEmpty(spec.Desc, fmt.Sprintf("Official Omarchy %s VM image (%s)", ver, channel))
		spec.SHA256 = firstNonEmpty(spec.SHA256, mf.VM.SHA256)
		spec.TinyReady = true
		return spec, nil

	case "omarchy-iso":
		suffix := "x86"
		defaultName := defaultOmarchyISOName
		if arch == "aarch64" {
			suffix = arch
			// Older ARM hosts may already have the x86 ISO under the unsuffixed name.
			defaultName += "-" + arch
		}
		spec.URL = fmt.Sprintf("https://iso.omarchy.org/%s-%s.iso", defaultOmarchyISOName, suffix)
		spec.Name = firstNonEmpty(spec.Name, defaultName)
		if spec.Kind == "" {
			spec.Kind = model.ImageKindISO
		}
		spec.Desc = firstNonEmpty(spec.Desc, defaultOmarchyISODesc)
		return spec, nil

	case "virtio-win":
		spec.URL = "https://fedorapeople.org/groups/virt/virtio-win/direct-downloads/stable-virtio/virtio-win.iso"
		spec.Name = firstNonEmpty(spec.Name, "virtio-win")
		if spec.Kind == "" {
			spec.Kind = model.ImageKindISO
		}
		spec.Desc = firstNonEmpty(spec.Desc, "Fedora VirtIO Windows drivers & QEMU Guest Agent ISO")
		return spec, nil

	case "omarchy-iso-edge":
		if arch == "aarch64" {
			channel = "edge-aarch64"
		}
		mf, err := fetchOmarchyManifest(fmt.Sprintf("%s/%s/latest.json", m.manifestBase(), channel))
		if err != nil {
			return pullSpec{}, err
		}
		if strings.TrimSpace(mf.URL) == "" {
			return pullSpec{}, fmt.Errorf("%w: Omarchy edge ISO not found in latest.json", ErrNotFound)
		}
		ver := strings.TrimSpace(mf.Version)
		defaultName := "omarchy-edge"
		if ver != "" {
			defaultName = "omarchy-edge-" + ver
		}
		if arch == "aarch64" {
			defaultName += "-" + arch
		}
		spec.URL = strings.TrimSpace(mf.URL)
		spec.Name = firstNonEmpty(spec.Name, defaultName)
		if spec.Kind == "" {
			spec.Kind = model.ImageKindISO
		}
		spec.Desc = firstNonEmpty(spec.Desc, fmt.Sprintf("Official Omarchy %s edge ISO", ver))
		spec.SHA256 = firstNonEmpty(spec.SHA256, mf.SHA256)
		return spec, nil
	}

	return spec, nil
}

func statfsAvailableBytes(dir string) (uint64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, err
	}
	return st.Bavail * uint64(st.Bsize), nil
}

func (m *Manager) checkPullDiskSpace(dir string, contentLength int64) error {
	if contentLength <= 0 {
		return nil
	}
	availFn := m.ops.availableDiskBytes
	if availFn == nil {
		availFn = statfsAvailableBytes
	}
	avail, err := availFn(dir)
	if err != nil {
		return fmt.Errorf("check free disk space in %s: %w", dir, err)
	}
	buf := defaultPullDiskSpaceBuffer
	if m.ops.pullDiskSpaceBuffer != nil {
		buf = *m.ops.pullDiskSpaceBuffer
		if buf < 0 {
			buf = 0
		}
	}
	need := uint64(contentLength) + uint64(buf)
	if avail < need {
		return fmt.Errorf(
			"insufficient disk space in %s: need %s (%s image + %s safety headroom), only %s available",
			dir,
			formatHumanBytes(need),
			formatHumanBytes(uint64(contentLength)),
			formatHumanBytes(uint64(buf)),
			formatHumanBytes(avail),
		)
	}
	return nil
}

func formatHumanBytes(n uint64) string {
	const (
		kib = 1024
		mib = 1024 * kib
		gib = 1024 * mib
	)
	switch {
	case n >= gib:
		return fmt.Sprintf("%.2f GiB", float64(n)/float64(gib))
	case n >= mib:
		return fmt.Sprintf("%.1f MiB", float64(n)/float64(mib))
	case n >= kib:
		return fmt.Sprintf("%.1f KiB", float64(n)/float64(kib))
	default:
		return fmt.Sprintf("%d B", n)
	}
}

// StartImagePull validates a pull request and asynchronously downloads an image
// or ISO into ImagesDir, verifying optional SHA256, decompressing .gz/.zst if
// needed, registering the image in Store, and emitting live image.pull events.
func (m *Manager) StartImagePull(req model.PullImageRequest) (*model.PullJob, error) {
	spec, err := m.resolvePullShortcut(pullSpec{
		URL:       strings.TrimSpace(req.URL),
		Name:      strings.TrimSpace(req.Name),
		Kind:      req.Kind,
		Desc:      strings.TrimSpace(req.Description),
		SHA256:    strings.ToLower(strings.TrimSpace(req.SHA256)),
		TinyReady: req.TinyReady,
	})
	if err != nil {
		return nil, err
	}
	rawURL, name, kind, desc, wantSHA, tinyReady := spec.URL, spec.Name, spec.Kind, spec.Desc, spec.SHA256, spec.TinyReady

	parsedURL, err := validatePullURL(rawURL)
	if err != nil {
		return nil, err
	}

	uncompBase, compression := splitCompressionExt(path.Base(parsedURL.Path))
	if name == "" {
		name = derivePullImageName(uncompBase)
	}
	if err := validateName(name, "image name"); err != nil {
		return nil, err
	}

	uncompExt := strings.ToLower(path.Ext(uncompBase))
	if kind == "" {
		if uncompExt == ".iso" {
			kind = model.ImageKindISO
		} else {
			kind = model.ImageKindBase
		}
	}
	if kind != model.ImageKindBase && kind != model.ImageKindISO {
		return nil, fmt.Errorf("%w: image kind must be \"base\" or \"iso\"", ErrInvalid)
	}
	if kind == model.ImageKindBase && isOmarchyCloudImageName(name, uncompBase) {
		tinyReady = true
		if desc == "" {
			desc = "Omarchy Cloud base image"
		}
	}

	wantSHA = strings.ToLower(strings.TrimSpace(wantSHA))
	if wantSHA != "" {
		if len(wantSHA) != 64 {
			return nil, fmt.Errorf("%w: sha256 must be 64 hex characters", ErrInvalid)
		}
		if _, err := hex.DecodeString(wantSHA); err != nil {
			return nil, fmt.Errorf("%w: invalid sha256 hex digest", ErrInvalid)
		}
	}

	m.catMu.Lock()
	if _, err := m.store.GetImage(name); err == nil {
		m.catMu.Unlock()
		return nil, fmt.Errorf("%w: image %q already exists", ErrExists, name)
	}
	if _, pending := m.pendingImages[name]; pending {
		m.catMu.Unlock()
		return nil, fmt.Errorf("%w: image %q is already being imported or pulled", ErrExists, name)
	}
	m.pendingImages[name] = struct{}{}
	m.catMu.Unlock()

	job := &model.PullJob{
		ID:        generatePullJobID(),
		Name:      name,
		URL:       parsedURL.String(),
		Status:    "running",
		StartedAt: time.Now().UTC(),
	}

	ctx, cancel := context.WithCancel(context.Background())

	m.pullMu.Lock()
	if m.pullClosed {
		m.pullMu.Unlock()
		cancel()
		m.catMu.Lock()
		delete(m.pendingImages, name)
		m.catMu.Unlock()
		return nil, fmt.Errorf("%w: manager is shutting down", ErrConflict)
	}
	m.pullJobs[job.ID] = job
	m.pullCancels[job.ID] = cancel
	snap := clonePullJob(job)
	m.pullMu.Unlock()

	m.emit("image.pull", "", snap)

	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		m.runImagePull(ctx, cancel, job.ID, parsedURL.String(), name, kind, desc, tinyReady, wantSHA, uncompExt, compression)
	}()

	return snap, nil
}

// ListPullJobs returns all tracked image pull jobs sorted newest-first.
func (m *Manager) ListPullJobs() []*model.PullJob {
	m.pullMu.Lock()
	out := make([]*model.PullJob, 0, len(m.pullJobs))
	for _, j := range m.pullJobs {
		out = append(out, clonePullJob(j))
	}
	m.pullMu.Unlock()

	sort.Slice(out, func(i, j int) bool {
		if !out[i].StartedAt.Equal(out[j].StartedAt) {
			return out[i].StartedAt.After(out[j].StartedAt)
		}
		return out[i].ID > out[j].ID
	})
	return out
}

// GetPullJob returns a single pull job by ID.
func (m *Manager) GetPullJob(id string) (*model.PullJob, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, fmt.Errorf("%w: pull job id is required", ErrInvalid)
	}
	m.pullMu.Lock()
	j, ok := m.pullJobs[id]
	var snap *model.PullJob
	if ok {
		snap = clonePullJob(j)
	}
	m.pullMu.Unlock()
	if !ok {
		return nil, fmt.Errorf("%w: pull job %q not found", ErrNotFound, id)
	}
	return snap, nil
}

// CancelPullJob cancels an active image download job, interrupting its HTTP
// request / decompression and triggering temp file cleanup.
func (m *Manager) CancelPullJob(id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return fmt.Errorf("%w: pull job id is required", ErrInvalid)
	}
	m.pullMu.Lock()
	j, ok := m.pullJobs[id]
	if !ok {
		m.pullMu.Unlock()
		return fmt.Errorf("%w: pull job %q not found", ErrNotFound, id)
	}
	if j.Status != "running" {
		status := j.Status
		m.pullMu.Unlock()
		return fmt.Errorf("%w: pull job %q is not running (status=%s)", ErrConflict, id, status)
	}
	cancel := m.pullCancels[id]
	delete(m.pullCancels, id)
	now := time.Now().UTC()
	j.Status = "canceled"
	j.Error = "canceled by user"
	j.FinishedAt = &now
	snap := clonePullJob(j)
	m.pullMu.Unlock()

	if cancel != nil {
		cancel()
	}
	m.emit("image.pull", "", snap)
	return nil
}

func (m *Manager) cancelAllPulls() {
	m.pullMu.Lock()
	m.pullClosed = true
	cancels := make([]context.CancelFunc, 0, len(m.pullCancels))
	for id, c := range m.pullCancels {
		if c != nil {
			cancels = append(cancels, c)
		}
		delete(m.pullCancels, id)
	}
	m.pullMu.Unlock()
	for _, c := range cancels {
		c()
	}
}

func (m *Manager) runImagePull(
	ctx context.Context,
	cancel context.CancelFunc,
	jobID, targetURL, name string,
	kind model.ImageKind,
	desc string,
	tinyReady bool,
	wantSHA, uncompExt, compression string,
) {
	defer func() {
		m.pullMu.Lock()
		delete(m.pullCancels, jobID)
		m.pullMu.Unlock()
		cancel()
	}()

	released := false
	releasePending := func() {
		if released {
			return
		}
		m.catMu.Lock()
		delete(m.pendingImages, name)
		released = true
		m.catMu.Unlock()
	}
	defer releasePending()

	failJob := func(err error) {
		now := time.Now().UTC()
		m.pullMu.Lock()
		j := m.pullJobs[jobID]
		delete(m.pullCancels, jobID)
		if j.Status == "canceled" {
			m.pullMu.Unlock()
			return
		}
		if ctx.Err() != nil {
			j.Status = "canceled"
			j.Error = "canceled"
		} else {
			j.Status = "error"
			j.Error = err.Error()
		}
		j.FinishedAt = &now
		snap := clonePullJob(j)
		m.pullMu.Unlock()
		m.emit("image.pull", "", snap)
	}

	if err := os.MkdirAll(m.cfg.ImagesDir(), 0o700); err != nil {
		failJob(fmt.Errorf("create images dir: %w", err))
		return
	}

	client := newPullHTTPClient(30*time.Second, 10)

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		failJob(err)
		return
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		failJob(fmt.Errorf("download image: %w", err))
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		failJob(fmt.Errorf("download image: unexpected HTTP status %s", resp.Status))
		return
	}

	total := resp.ContentLength
	if total < 0 {
		total = 0
	}
	if total > 0 {
		if err := m.checkPullDiskSpace(m.cfg.ImagesDir(), total); err != nil {
			failJob(err)
			return
		}
	}

	tmpFile, err := os.CreateTemp(m.cfg.ImagesDir(), ".pull-*.tmp")
	if err != nil {
		failJob(fmt.Errorf("create temp file: %w", err))
		return
	}
	tmpPath := tmpFile.Name()
	keepTmp := false
	defer func() {
		if !keepTmp && tmpPath != "" {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := os.Chmod(tmpPath, 0o600); err != nil {
		_ = tmpFile.Close()
		failJob(err)
		return
	}

	m.pullMu.Lock()
	m.pullJobs[jobID].BytesTotal = total
	m.pullMu.Unlock()

	var hasher hash.Hash
	var dst io.Writer = tmpFile
	if wantSHA != "" {
		hasher = sha256.New()
		dst = io.MultiWriter(tmpFile, hasher)
	}

	buf := make([]byte, 128*1024)
	var done int64
	lastEmit := time.Now()
	lastPct := -1.0

	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			if _, writeErr := dst.Write(buf[:n]); writeErr != nil {
				_ = tmpFile.Close()
				failJob(fmt.Errorf("write temp image: %w", writeErr))
				return
			}
			done += int64(n)
			pct := 0.0
			if total > 0 {
				pct = math.Round((float64(done)*100.0/float64(total))*10) / 10
				if pct > 100 {
					pct = 100
				}
			}
			now := time.Now()
			if now.Sub(lastEmit) >= 250*time.Millisecond || (total > 0 && pct-lastPct >= 1.0) {
				m.pullMu.Lock()
				j := m.pullJobs[jobID]
				var snap *model.PullJob
				if j.Status == "running" {
					j.BytesDone = done
					j.BytesTotal = total
					j.Percent = pct
					snap = clonePullJob(j)
				}
				m.pullMu.Unlock()
				if snap != nil {
					m.emit("image.pull", "", snap)
				}
				lastEmit = now
				lastPct = pct
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			_ = tmpFile.Close()
			failJob(fmt.Errorf("read download stream: %w", readErr))
			return
		}
	}

	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		failJob(err)
		return
	}
	if err := tmpFile.Close(); err != nil {
		failJob(err)
		return
	}

	if wantSHA != "" {
		actual := hex.EncodeToString(hasher.Sum(nil))
		if actual != wantSHA {
			failJob(fmt.Errorf("sha256 mismatch: expected %s, got %s", wantSHA, actual))
			return
		}
	}

	finalTmp := tmpPath
	switch compression {
	case ".gz":
		decompPath, err := decompressGzipFile(ctx, m.cfg.ImagesDir(), tmpPath)
		if err != nil {
			failJob(fmt.Errorf("decompress gzip image: %w", err))
			return
		}
		_ = os.Remove(tmpPath)
		tmpPath = decompPath
		finalTmp = decompPath
	case ".zst", ".zstd":
		decompPath, err := decompressZstdFile(ctx, m.cfg.ImagesDir(), tmpPath)
		if err != nil {
			failJob(fmt.Errorf("decompress zstd image: %w", err))
			return
		}
		_ = os.Remove(tmpPath)
		tmpPath = decompPath
		finalTmp = decompPath
	}

	if err := ctx.Err(); err != nil {
		failJob(err)
		return
	}

	st, err := os.Stat(finalTmp)
	if err != nil {
		failJob(err)
		return
	}

	format := "raw"
	sizeBytes, virtualSize := st.Size(), st.Size()
	if kind == model.ImageKindISO {
		format = "iso"
	} else if info, err := m.ops.inspectDisk(finalTmp); err == nil && info != nil {
		if info.Format != "" {
			format = info.Format
		}
		if info.ActualSize > 0 {
			sizeBytes = info.ActualSize
		}
		if info.VirtualSize > 0 {
			virtualSize = info.VirtualSize
		}
	} else if uncompExt == ".qcow2" {
		format = "qcow2"
	}

	destExt := uncompExt
	if kind == model.ImageKindISO {
		destExt = ".iso"
	} else if destExt == "" {
		destExt = "." + format
	}
	destPath := filepath.Join(m.cfg.ImagesDir(), name+destExt)

	if err := ctx.Err(); err != nil {
		failJob(err)
		return
	}

	_ = os.Chmod(finalTmp, 0o600)
	if err := os.Rename(finalTmp, destPath); err != nil {
		failJob(fmt.Errorf("finalize pulled image: %w", err))
		return
	}
	keepTmp = true

	img := &model.Image{
		Name:        name,
		Kind:        kind,
		Format:      format,
		Path:        destPath,
		SizeBytes:   sizeBytes,
		VirtualSize: virtualSize,
		Description: desc,
		TinyReady:   tinyReady,
		CreatedAt:   time.Now().UTC(),
	}

	m.catMu.Lock()
	err = m.store.PutImage(img)
	delete(m.pendingImages, name)
	released = true
	m.catMu.Unlock()
	if err != nil {
		_ = os.Remove(destPath)
		failJob(err)
		return
	}

	finished := time.Now().UTC()
	m.pullMu.Lock()
	j := m.pullJobs[jobID]
	j.Status = "done"
	j.BytesDone = done
	if j.BytesTotal <= 0 {
		j.BytesTotal = done
	}
	j.Percent = 100
	j.Error = ""
	j.FinishedAt = &finished
	snap := clonePullJob(j)
	m.pullMu.Unlock()

	m.emit("image.updated", "", img)
	m.emit("image.pull", "", snap)
	if img.Kind == model.ImageKindBase {
		if cloudImageTrack(img) == m.hostCloudTrack() {
			m.repointPoolToCloudImage(img.Name)
		} else {
			m.wakePool()
		}
	}
}

func validatePullURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil, fmt.Errorf("%w: invalid pull URL %q", ErrInvalid, raw)
	}
	scheme := strings.ToLower(u.Scheme)
	switch scheme {
	case "https":
		return u, nil
	case "http":
		host := strings.ToLower(u.Hostname())
		if host == "127.0.0.1" || host == "localhost" || host == "::1" {
			return u, nil
		}
		return nil, fmt.Errorf("%w: insecure http:// pull URL %q rejected (use https://)", ErrInvalid, raw)
	default:
		return nil, fmt.Errorf("%w: unsupported pull URL scheme %q (use https://)", ErrInvalid, u.Scheme)
	}
}

func splitCompressionExt(filename string) (base string, compression string) {
	lower := strings.ToLower(filename)
	for _, suf := range []string{".gz", ".zst", ".zstd"} {
		if strings.HasSuffix(lower, suf) {
			return filename[:len(filename)-len(suf)], suf
		}
	}
	return filename, ""
}

func derivePullImageName(uncompBase string) string {
	name := strings.TrimSpace(uncompBase)
	lower := strings.ToLower(name)
	for _, ext := range []string{".qcow2", ".iso", ".raw", ".img"} {
		if strings.HasSuffix(lower, ext) {
			name = name[:len(name)-len(ext)]
			break
		}
	}
	return strings.TrimSpace(name)
}

type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (cr ctxReader) Read(p []byte) (int, error) {
	if err := cr.ctx.Err(); err != nil {
		return 0, err
	}
	return cr.r.Read(p)
}

func writeTempFile(dir, pattern string, writeFn func(*os.File) error) (string, error) {
	out, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return "", err
	}
	outPath := out.Name()
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(outPath)
		}
	}()
	if err := os.Chmod(outPath, 0o600); err != nil {
		_ = out.Close()
		return "", err
	}
	if err := writeFn(out); err != nil {
		_ = out.Close()
		return "", err
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		return "", err
	}
	if err := out.Close(); err != nil {
		return "", err
	}
	ok = true
	return outPath, nil
}

func decompressGzipFile(ctx context.Context, dir, srcPath string) (string, error) {
	in, err := os.Open(srcPath)
	if err != nil {
		return "", err
	}
	defer in.Close()

	gz, err := gzip.NewReader(ctxReader{ctx: ctx, r: in})
	if err != nil {
		return "", err
	}
	defer gz.Close()

	return writeTempFile(dir, ".pull-gz-*.tmp", func(out *os.File) error {
		_, err := io.Copy(out, ctxReader{ctx: ctx, r: gz})
		return err
	})
}

func decompressZstdFile(ctx context.Context, dir, srcPath string) (string, error) {
	zstdBin, err := exec.LookPath("zstd")
	if err != nil {
		return "", errors.New("zstd not installed (install zstd to decompress .zst images)")
	}
	return writeTempFile(dir, ".pull-zst-*.tmp", func(out *os.File) error {
		var stderr bytes.Buffer
		cmd := exec.CommandContext(ctx, zstdBin, "-dc", srcPath)
		cmd.Stdout = out
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			detail := strings.TrimSpace(stderr.String())
			if detail != "" {
				return fmt.Errorf("zstd -dc failed: %v: %s", err, detail)
			}
			return fmt.Errorf("zstd -dc failed: %w", err)
		}
		return nil
	})
}

func generatePullJobID() string {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("pull-%08x", time.Now().UnixNano()&0xffffffff)
	}
	return "pull-" + hex.EncodeToString(b[:])
}

func clonePullJob(j *model.PullJob) *model.PullJob {
	if j == nil {
		return nil
	}
	cp := *j
	if j.FinishedAt != nil {
		t := *j.FinishedAt
		cp.FinishedAt = &t
	}
	return &cp
}
