package manager

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"
	"time"

	"omamox/internal/model"
)

const (
	imageUpdateCacheTTL         = 10 * time.Minute
	defaultAutoImageUpdateEvery = 1 * time.Hour
	defaultAutoImageUpdateDelay = 30 * time.Second
)

type cachedCloudManifest struct {
	fetchedAt time.Time
	track     string
	channel   string
	version   string
	name      string
	url       string
	sha256    string
	sizeBytes int64
}

func firstPositiveInt64(vals ...int64) int64 {
	for _, v := range vals {
		if v > 0 {
			return v
		}
	}
	return 0
}

func validateCloudChannelSetting(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "":
		return "", nil
	case "stable", "rc", "edge":
		return strings.ToLower(strings.TrimSpace(raw)), nil
	default:
		return "", fmt.Errorf("cloud_channel must be \"\", \"stable\", \"rc\", or \"edge\" (got %q)", raw)
	}
}

func cloudTrackLabel(track string) string {
	switch normalizeCloudTrack(track) {
	case "rc":
		return "RC"
	case "edge":
		return "Edge"
	default:
		return "Stable"
	}
}

// normalizeCloudTrack maps Omarchy's package channels (stable|rc|edge|dev) to
// the three published cloud image tracks (stable|rc|edge).
func normalizeCloudTrack(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "edge", "dev":
		return "edge"
	case "rc":
		return "rc"
	case "stable":
		return "stable"
	default:
		return "stable"
	}
}

func detectHostOmarchyChannel() string {
	if env := strings.TrimSpace(os.Getenv("OMAMOX_CHANNEL")); env != "" {
		return env
	}
	bin, err := exec.LookPath("omarchy-channel-current")
	if err != nil {
		return "stable"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin).Output()
	if err != nil {
		return "stable"
	}
	fields := strings.Fields(string(out))
	if len(fields) == 0 {
		return "stable"
	}
	return fields[0]
}

func (m *Manager) detectedHostCloudTrack() string {
	if m.ops.hostChannel != nil {
		return normalizeCloudTrack(m.ops.hostChannel())
	}
	return normalizeCloudTrack(detectHostOmarchyChannel())
}

func (m *Manager) hostCloudTrack() string {
	if env := strings.TrimSpace(os.Getenv("OMAMOX_CHANNEL")); env != "" {
		return normalizeCloudTrack(env)
	}
	if configured := strings.TrimSpace(m.GetDefaults().CloudChannel); configured != "" {
		return normalizeCloudTrack(configured)
	}
	return m.detectedHostCloudTrack()
}

func cloudChannelName(track, arch string) string {
	if arch == "aarch64" {
		return "cloud-" + track + "-aarch64"
	}
	return "cloud-" + track
}

func cloudManifestCandidates(track, arch string) []string {
	candidates := []string{cloudChannelName(track, arch), track}
	if track != "edge" {
		candidates = append(candidates, cloudChannelName("edge", arch))
	}
	return candidates
}

// cloudImageTrack identifies which Omarchy Cloud channel a base image belongs to.
func cloudImageTrack(img *model.Image) string {
	if img == nil || img.Kind != model.ImageKindBase {
		return ""
	}
	name := strings.ToLower(strings.TrimSpace(img.Name))
	if !strings.HasPrefix(name, "omarchy-cloud") {
		return ""
	}
	desc := strings.ToLower(strings.TrimSpace(img.Description))
	switch {
	case strings.HasPrefix(desc, "omarchy rc "):
		return "rc"
	case strings.HasPrefix(desc, "omarchy stable "):
		return "stable"
	case strings.HasPrefix(desc, "omarchy edge "):
		return "edge"
	}
	ver := strings.TrimPrefix(name, "omarchy-cloud-")
	if ver == name {
		return "edge"
	}
	if ver == "rc" || strings.HasSuffix(ver, "-rc") || strings.Contains(ver, "rc") {
		return "rc"
	}
	if ver == "edge" || strings.HasSuffix(ver, "-edge") {
		return "edge"
	}
	if len(ver) >= 10 && ver[4] == '.' && ver[7] == '.' {
		return "edge"
	}
	if len(ver) > 0 && ver[0] >= '0' && ver[0] <= '9' {
		return "stable"
	}
	return "edge"
}

func (m *Manager) resolveLatestCloudManifest(refresh bool) (cachedCloudManifest, error) {
	track := m.hostCloudTrack()
	if !refresh {
		m.updateMu.Lock()
		if m.updateCache != nil && m.updateCache.track == track && time.Since(m.updateCache.fetchedAt) < imageUpdateCacheTTL {
			hit := *m.updateCache
			m.updateMu.Unlock()
			return hit, nil
		}
		m.updateMu.Unlock()
	}

	arch := hostArchName()
	candidates := cloudManifestCandidates(track, arch)
	var mf *omarchyManifest
	var chosen string
	var imgURL, imgSHA, imgVer string
	var imgSize int64
	var lastErr error
	for _, cand := range candidates {
		manifestURL := fmt.Sprintf("%s/%s/latest.json", m.manifestBase(), cand)
		candMF, cerr := fetchOmarchyManifest(manifestURL)
		if cerr != nil {
			lastErr = cerr
			continue
		}
		u, s, v, sz := pickCloudEntry(candMF.Cloud, arch)
		u = firstNonEmpty(u, candMF.URL)
		if u == "" || (candMF.Cloud == nil && !strings.HasPrefix(cand, "cloud-")) {
			continue
		}
		mf, chosen = candMF, cand
		imgURL = u
		imgSHA = firstNonEmpty(s, candMF.SHA256)
		imgVer = firstNonEmpty(v, candMF.Version)
		imgSize = firstPositiveInt64(sz, candMF.Size, candMF.SizeBytes)
		break
	}
	if imgURL == "" || mf == nil {
		if lastErr != nil {
			return cachedCloudManifest{}, lastErr
		}
		return cachedCloudManifest{}, fmt.Errorf("%w: Omarchy Cloud image (%s/%s) not found in latest.json", ErrNotFound, cloudChannelName(track, arch), arch)
	}

	latestName := "omarchy-cloud"
	if imgVer != "" {
		latestName = "omarchy-cloud-" + imgVer
	}

	entry := cachedCloudManifest{
		fetchedAt: time.Now(),
		track:     track,
		channel:   chosen,
		version:   imgVer,
		name:      latestName,
		url:       imgURL,
		sha256:    imgSHA,
		sizeBytes: imgSize,
	}

	m.updateMu.Lock()
	cp := entry
	m.updateCache = &cp
	m.updateMu.Unlock()

	return entry, nil
}

func currentInstalledCloudImage(imgs []*model.Image, latestName string) (currentName string, hasLatest bool) {
	return currentInstalledCloudImageForTrack(imgs, "", latestName)
}

func currentInstalledCloudImageForTrack(imgs []*model.Image, track, latestName string) (currentName string, hasLatest bool) {
	var cloudImgs []*model.Image
	for _, img := range imgs {
		if img == nil || img.Kind != model.ImageKindBase {
			continue
		}
		if !strings.HasPrefix(strings.ToLower(img.Name), "omarchy-cloud") {
			continue
		}
		if latestName != "" && img.Name == latestName {
			return img.Name, true
		}
		if track != "" && cloudImageTrack(img) != track {
			continue
		}
		cloudImgs = append(cloudImgs, img)
	}
	if len(cloudImgs) == 0 {
		return "", false
	}
	sort.Slice(cloudImgs, func(i, j int) bool {
		if !cloudImgs[i].CreatedAt.Equal(cloudImgs[j].CreatedAt) {
			return cloudImgs[i].CreatedAt.After(cloudImgs[j].CreatedAt)
		}
		return cloudImgs[i].Name > cloudImgs[j].Name
	})
	return cloudImgs[0].Name, false
}

// CheckImageUpdate fetches the latest Omarchy Cloud manifest for the host's
// active Omarchy channel (with a 10-minute in-memory cache unless refresh is
// true) and compares it against installed omarchy-cloud* base images.
func (m *Manager) CheckImageUpdate(refresh bool) (*model.ImageUpdateInfo, error) {
	latest, err := m.resolveLatestCloudManifest(refresh)
	if err != nil {
		return nil, err
	}

	imgs := m.store.ListImages()
	currentName, hasLatest := currentInstalledCloudImageForTrack(imgs, latest.track, latest.name)
	anyCloud, _ := currentInstalledCloudImage(imgs, "")
	if currentName == "" {
		currentName = anyCloud
	}
	available := anyCloud != "" && !hasLatest && latest.name != ""

	return &model.ImageUpdateInfo{
		Available:     available,
		CurrentName:   currentName,
		LatestVersion: latest.version,
		LatestName:    latest.name,
		SizeBytes:     latest.sizeBytes,
		URL:           latest.url,
		Channel:       latest.track,
		HostChannel:   m.detectedHostCloudTrack(),
	}, nil
}

// StartImageUpdate pulls the latest upstream Omarchy Cloud base image via StartImagePull.
func (m *Manager) StartImageUpdate() (*model.PullJob, error) {
	latest, err := m.resolveLatestCloudManifest(true)
	if err != nil {
		return nil, err
	}
	arch := hostArchName()
	return m.StartImagePull(model.PullImageRequest{
		URL:         latest.url,
		Name:        latest.name,
		Kind:        model.ImageKindBase,
		Description: strings.TrimSpace(fmt.Sprintf("Omarchy %s %s (%s)", cloudTrackLabel(latest.track), latest.version, arch)),
		TinyReady:   true,
		SHA256:      latest.sha256,
	})
}

func (m *Manager) onCloudChannelChanged() {
	m.updateMu.Lock()
	m.updateCache = nil
	m.updateMu.Unlock()

	track := m.hostCloudTrack()
	imgs := m.store.ListImages()
	installedForTrack, _ := currentInstalledCloudImageForTrack(imgs, track, "")
	if installedForTrack != "" {
		m.repointPoolToCloudImage(installedForTrack)
		return
	}
	if m.hasActivePull() {
		return
	}
	// Pull the newly chosen channel immediately in the background when missing.
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		select {
		case <-m.stopCh:
			return
		default:
		}
		_, _ = m.StartImageUpdate()
	}()
}

// repointPoolToCloudImage keeps Warm Standby aligned with the active channel's
// cloud image when Warm Standby is enabled and using an omarchy-cloud* image.
func (m *Manager) repointPoolToCloudImage(imageName string) {
	if imageName == "" {
		return
	}
	m.poolMu.Lock()
	cfg := m.poolCfg
	if cfg.Target <= 0 || cfg.Image == imageName || (!strings.HasPrefix(strings.ToLower(cfg.Image), "omarchy-cloud") && cfg.Image != defaultPoolImage) {
		m.poolMu.Unlock()
		return
	}
	cfg.Image = imageName
	_ = m.savePoolConfigLocked(cfg)
	m.poolCfg = cfg
	m.poolMu.Unlock()
	m.wakePool()
}

func (m *Manager) hasActivePull() bool {
	m.pullMu.Lock()
	defer m.pullMu.Unlock()
	for _, j := range m.pullJobs {
		if j != nil && (j.Status == "queued" || j.Status == "downloading" || j.Status == "extracting" || j.Status == "verifying") {
			return true
		}
	}
	return false
}

func (m *Manager) checkAndAutoUpdateCloudImage() {
	if m.hasActivePull() {
		return
	}
	current, _ := currentInstalledCloudImage(m.store.ListImages(), "")
	if current == "" {
		return
	}
	info, err := m.CheckImageUpdate(true)
	if err != nil || !info.Available {
		return
	}
	_, _ = m.StartImageUpdate()
}

// StartAutoImageUpdater periodically checks the host's Omarchy Cloud channel
// and pulls newer base images automatically whenever an omarchy-cloud base
// image is already installed.
func (m *Manager) StartAutoImageUpdater() {
	interval := m.ops.autoUpdateInterval
	delay := defaultAutoImageUpdateDelay
	if interval <= 0 {
		interval = defaultAutoImageUpdateEvery
	} else if interval < delay {
		delay = interval
	}

	m.wg.Add(1)
	go func() {
		defer m.wg.Done()

		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-m.stopCh:
			return
		case <-timer.C:
			m.checkAndAutoUpdateCloudImage()
		}

		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-m.stopCh:
				return
			case <-ticker.C:
				m.checkAndAutoUpdateCloudImage()
			}
		}
	}()
}
