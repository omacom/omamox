package manager

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"omamox/internal/config"
	"omamox/internal/model"
	"omamox/internal/qemu"
	"omamox/internal/sshkeys"
)

func waitPullJobDone(t *testing.T, m *Manager, id string) *model.PullJob {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		j, err := m.GetPullJob(id)
		if err != nil {
			t.Fatalf("GetPullJob(%s): %v", id, err)
		}
		if j.Status != "running" {
			return j
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("pull job %s did not finish within timeout", id)
	return nil
}

func TestStartImagePullSHA256GzipAndValidation(t *testing.T) {
	m, _ := newTestManager(t)

	// Reject insecure non-loopback http:// and non-http schemes
	for _, badURL := range []string{"http://example.com/a.iso", "ftp://example.com/a.iso", "file:///etc/passwd"} {
		if _, err := m.StartImagePull(model.PullImageRequest{URL: badURL, Name: "bad"}); !errors.Is(err, ErrInvalid) {
			t.Fatalf("expected ErrInvalid for URL %q, got %v", badURL, err)
		}
	}
	if _, err := m.StartImagePull(model.PullImageRequest{URL: "https://example.com/a.iso", Name: "bad", SHA256: "not-hex"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for malformed sha256, got %v", err)
	}

	isoPayload := bytes.Repeat([]byte("OMARCHY-ISO-DATA-"), 2048)
	isoHash := sha256.Sum256(isoPayload)
	isoHex := hex.EncodeToString(isoHash[:])

	var gzBuf bytes.Buffer
	gzw := gzip.NewWriter(&gzBuf)
	qcowPayload := []byte("QCOW2-UNCOMPRESSED-PAYLOAD-CONTENT")
	_, _ = gzw.Write(qcowPayload)
	_ = gzw.Close()
	gzBytes := gzBuf.Bytes()
	gzHash := sha256.Sum256(gzBytes)
	gzHex := hex.EncodeToString(gzHash[:])

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/test.iso":
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write(isoPayload)
		case "/base.qcow2.gz":
			w.Header().Set("Content-Type", "application/gzip")
			_, _ = w.Write(gzBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// 1. Successful ISO pull with SHA256 verification and events
	events, unsub := m.Subscribe()
	defer unsub()

	job, err := m.StartImagePull(model.PullImageRequest{
		URL:         srv.URL + "/test.iso",
		Name:        "omarchy-test",
		SHA256:      isoHex,
		Description: "test iso",
	})
	if err != nil {
		t.Fatalf("StartImagePull iso: %v", err)
	}
	doneJob := waitPullJobDone(t, m, job.ID)
	if doneJob.Status != "done" || doneJob.Percent != 100 || doneJob.BytesDone != int64(len(isoPayload)) {
		t.Fatalf("unexpected finished pull job: %+v", doneJob)
	}

	img, err := m.store.GetImage("omarchy-test")
	if err != nil {
		t.Fatalf("expected pulled image in store: %v", err)
	}
	if img.Kind != model.ImageKindISO || img.Format != "iso" {
		t.Fatalf("unexpected pulled image metadata: %+v", img)
	}
	if fi, err := os.Stat(img.Path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 pulled image file, got %v err=%v", fi, err)
	}

	gotPullEv, gotImgEv := false, false
	drainDeadline := time.After(300 * time.Millisecond)
	for !(gotPullEv && gotImgEv) {
		select {
		case ev := <-events:
			if ev.Type == "image.pull" {
				gotPullEv = true
			}
			if ev.Type == "image.updated" {
				gotImgEv = true
			}
		case <-drainDeadline:
			t.Fatalf("missing expected events: image.pull=%v image.updated=%v", gotPullEv, gotImgEv)
		}
	}

	// 2. Gzip-compressed base image pull with SHA256 verification
	gzJob, err := m.StartImagePull(model.PullImageRequest{
		URL:       srv.URL + "/base.qcow2.gz",
		Name:      "base-gz",
		SHA256:    gzHex,
		TinyReady: true,
	})
	if err != nil {
		t.Fatalf("StartImagePull gz: %v", err)
	}
	gzDone := waitPullJobDone(t, m, gzJob.ID)
	if gzDone.Status != "done" {
		t.Fatalf("expected gz pull done, got %+v", gzDone)
	}
	gzImg, err := m.store.GetImage("base-gz")
	if err != nil {
		t.Fatalf("expected base-gz in store: %v", err)
	}
	gotBytes, err := os.ReadFile(gzImg.Path)
	if err != nil || !bytes.Equal(gotBytes, qcowPayload) {
		t.Fatalf("decompressed content mismatch: got %q err=%v", string(gotBytes), err)
	}

	// 3. SHA256 mismatch fails cleanly and releases pending name reservation
	badJob, err := m.StartImagePull(model.PullImageRequest{
		URL:    srv.URL + "/test.iso",
		Name:   "retry-iso",
		SHA256: strings.Repeat("0", 64),
	})
	if err != nil {
		t.Fatalf("StartImagePull mismatch: %v", err)
	}
	badDone := waitPullJobDone(t, m, badJob.ID)
	if badDone.Status != "error" || !strings.Contains(badDone.Error, "sha256 mismatch") {
		t.Fatalf("expected sha256 mismatch error, got %+v", badDone)
	}
	if _, err := m.store.GetImage("retry-iso"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected failed pull not registered in store, got %v", err)
	}

	// ListPullJobs returns all 3 jobs newest first
	if jobs := m.ListPullJobs(); len(jobs) != 3 {
		t.Fatalf("expected 3 pull jobs, got %d", len(jobs))
	}
}

func TestStartImagePullDiskSpaceGuard(t *testing.T) {
	m, env := newTestManager(t)

	payload := bytes.Repeat([]byte("A"), 4096)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	// 1. Default 512 MiB headroom rejects when only 100 MiB is available
	env.mu.Lock()
	env.availableDiskBytesFn = func(dir string) (uint64, error) {
		return 100 * 1024 * 1024, nil
	}
	env.mu.Unlock()

	job, err := m.StartImagePull(model.PullImageRequest{
		URL:  srv.URL + "/tiny.iso",
		Name: "low-space",
	})
	if err != nil {
		t.Fatalf("StartImagePull low-space: %v", err)
	}
	done := waitPullJobDone(t, m, job.ID)
	if done.Status != "error" || !strings.Contains(done.Error, "insufficient disk space") {
		t.Fatalf("expected insufficient disk space error, got %+v", done)
	}
	if _, err := m.store.GetImage("low-space"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected failed pull not registered in store, got %v", err)
	}
	// No leftover temp files in ImagesDir
	entries, _ := os.ReadDir(m.Config().ImagesDir())
	if len(entries) != 0 {
		t.Fatalf("expected no temp files created when disk space guard triggers, got %d entries", len(entries))
	}

	// 2. Injectable zero-buffer hook allows pull when available >= Content-Length
	zeroBuf := int64(0)
	m.ops.pullDiskSpaceBuffer = &zeroBuf
	env.mu.Lock()
	env.availableDiskBytesFn = func(dir string) (uint64, error) {
		return uint64(len(payload)), nil
	}
	env.mu.Unlock()

	okJob, err := m.StartImagePull(model.PullImageRequest{
		URL:  srv.URL + "/tiny.iso",
		Name: "low-space", // pending reservation was cleanly released
	})
	if err != nil {
		t.Fatalf("StartImagePull retry after disk guard failure: %v", err)
	}
	okDone := waitPullJobDone(t, m, okJob.ID)
	if okDone.Status != "done" {
		t.Fatalf("expected retry pull with sufficient space to succeed, got %+v", okDone)
	}
}

func TestCancelPullJobAndCloseCleanup(t *testing.T) {
	m, _ := newTestManager(t)

	started := make(chan struct{}, 2)
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", strconv.Itoa(1024*1024))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(bytes.Repeat([]byte("X"), 4096))
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		select {
		case started <- struct{}{}:
		default:
		}
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer func() {
		close(release)
		srv.Close()
	}()

	// 1. CancelPullJob interrupts an active pull, cleans up temp files, and releases pending name.
	job, err := m.StartImagePull(model.PullImageRequest{
		URL:  srv.URL + "/slow.iso",
		Name: "cancel-me",
	})
	if err != nil {
		t.Fatalf("StartImagePull: %v", err)
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for pull stream to start")
	}

	if err := m.CancelPullJob(job.ID); err != nil {
		t.Fatalf("CancelPullJob: %v", err)
	}
	if err := m.CancelPullJob(job.ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict canceling already-canceled pull, got %v", err)
	}
	if err := m.CancelPullJob("nonexistent"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for unknown pull job, got %v", err)
	}

	got, err := m.GetPullJob(job.ID)
	if err != nil || got.Status != "canceled" {
		t.Fatalf("expected canceled job status, got %+v err=%v", got, err)
	}

	// Wait briefly for goroutine cleanup of temp file and pendingImages entry.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		entries, _ := os.ReadDir(m.Config().ImagesDir())
		m.catMu.Lock()
		_, stillPending := m.pendingImages["cancel-me"]
		m.catMu.Unlock()
		if len(entries) == 0 && !stillPending {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if entries, _ := os.ReadDir(m.Config().ImagesDir()); len(entries) != 0 {
		t.Fatalf("expected temp files removed after CancelPullJob, got %d entries", len(entries))
	}
	if _, err := m.store.GetImage("cancel-me"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("canceled pull must not register image, got err=%v", err)
	}

	// 2. Manager.Close() cancels all active pulls cleanly without leaking temp files.
	job2, err := m.StartImagePull(model.PullImageRequest{
		URL:  srv.URL + "/slow2.iso",
		Name: "close-me",
	})
	if err != nil {
		t.Fatalf("StartImagePull 2: %v", err)
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for second pull stream to start")
	}

	closeDone := make(chan error, 1)
	go func() { closeDone <- m.Close() }()
	select {
	case err := <-closeDone:
		if err != nil {
			t.Fatalf("Manager.Close: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Manager.Close hung waiting on active image pull")
	}
	if j2, err := m.GetPullJob(job2.ID); err != nil || j2.Status != "canceled" {
		t.Fatalf("expected job2 canceled on Close(), got %+v err=%v", j2, err)
	}
	if entries, _ := os.ReadDir(m.Config().ImagesDir()); len(entries) != 0 {
		t.Fatalf("expected no leftover temp files after Close(), got %d entries", len(entries))
	}
}

func TestOmarchyCloudManifestPullImportAndSeal(t *testing.T) {
	t.Setenv("OMAMOX_CLOUD_IMAGE_URL", "")
	cloudPayload := []byte("omarchy-cloud-qcow2-payload")
	cloudSum := sha256.Sum256(cloudPayload)
	cloudSHA := hex.EncodeToString(cloudSum[:])

	vmPayload := []byte("omarchy-vm-qcow2-payload")
	vmSum := sha256.Sum256(vmPayload)
	vmSHA := hex.EncodeToString(vmSum[:])

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/stable/latest.json":
			// Simulate stable before .cloud is published (has .vm only).
			fmt.Fprintf(w, `{"version":"4.6.3","channel":"stable","vm":{"url":"%s/omarchy-4.6.3.qcow2","sha256":"%s"}}`, srv.URL, vmSHA)
		case "/edge/latest.json":
			fmt.Fprintf(w, `{"version":"2026.12.25-edge","channel":"edge","cloud":{"x86_64":{"qcow2_url":"%s/omarchy-cloud-2026.12.25-x86_64.qcow2","sha256":"%s"},"aarch64":{"qcow2_url":"%s/omarchy-cloud-2026.12.25-aarch64.qcow2","sha256":"%s"}}}`, srv.URL, cloudSHA, srv.URL, cloudSHA)
		case "/omarchy-cloud-2026.12.25-x86_64.qcow2", "/omarchy-cloud-2026.12.25-aarch64.qcow2":
			_, _ = w.Write(cloudPayload)
		case "/omarchy-4.6.3.qcow2":
			_, _ = w.Write(vmPayload)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	m, _ := newTestManager(t)
	m.ops.manifestBaseURL = srv.URL

	// 1. omarchy-cloud returns a clear ErrNotFound when neither stable nor cloud-edge publishes .cloud yet.
	if _, err := m.StartImagePull(model.PullImageRequest{URL: "omarchy-cloud"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound when .cloud missing from manifest, got: %v", err)
	}

	// 1b. omarchy-cloud automatically falls back to cloud-edge/latest.json when published.
	cloudEdgeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cloud-edge/latest.json", "/cloud-edge-aarch64/latest.json":
			fmt.Fprintf(w, `{"version":"2026.12.27.558","channel":"cloud-edge","cloud":{"url":"%s/omarchy-cloud-2026.12.25-x86_64.qcow2","qcow2_url":"%s/omarchy-cloud-2026.12.25-x86_64.qcow2","sha256":"%s"}}`, srv.URL, srv.URL, cloudSHA)
		default:
			http.NotFound(w, r)
		}
	}))
	defer cloudEdgeSrv.Close()
	m.ops.manifestBaseURL = cloudEdgeSrv.URL
	ceJob, err := m.StartImagePull(model.PullImageRequest{URL: "omarchy-cloud"})
	if err != nil {
		t.Fatalf("StartImagePull omarchy-cloud via cloud-edge fallback: %v", err)
	}
	if ceDone := waitPullJobDone(t, m, ceJob.ID); ceDone.Status != "done" {
		t.Fatalf("omarchy-cloud via cloud-edge failed: %+v", ceDone)
	}
	if ceImg, err := m.store.GetImage("omarchy-cloud-2026.12.27.558"); err != nil || !ceImg.TinyReady {
		t.Fatalf("unexpected cloud-edge pulled image: %+v err=%v", ceImg, err)
	}
	m.ops.manifestBaseURL = srv.URL

	// 2. omarchy-cloud-edge resolves arch-specific .cloud.qcow2_url + SHA256 and marks TinyReady=true.
	job, err := m.StartImagePull(model.PullImageRequest{URL: "omarchy-cloud-edge"})
	if err != nil {
		t.Fatalf("StartImagePull omarchy-cloud-edge: %v", err)
	}
	done := waitPullJobDone(t, m, job.ID)
	if done.Status != "done" {
		t.Fatalf("omarchy-cloud-edge pull failed: %+v", done)
	}
	img, err := m.store.GetImage("omarchy-cloud-2026.12.25-edge")
	if err != nil || img.Kind != model.ImageKindBase || !img.TinyReady {
		t.Fatalf("unexpected pulled cloud image: %+v err=%v", img, err)
	}

	// 3. omarchy-vm resolves .vm.url + SHA256 from stable latest.json.
	vmJob, err := m.StartImagePull(model.PullImageRequest{URL: "omarchy-vm"})
	if err != nil {
		t.Fatalf("StartImagePull omarchy-vm: %v", err)
	}
	vmDone := waitPullJobDone(t, m, vmJob.ID)
	if vmDone.Status != "done" {
		t.Fatalf("omarchy-vm pull failed: %+v", vmDone)
	}
	if vmImg, err := m.store.GetImage("omarchy-4.6.3"); err != nil || vmImg.Kind != model.ImageKindBase || !vmImg.TinyReady {
		t.Fatalf("unexpected pulled vm image: %+v err=%v", vmImg, err)
	}

	// 4. OMAMOX_CLOUD_IMAGE_URL env override resolves omarchy-cloud directly.
	t.Setenv("OMAMOX_CLOUD_IMAGE_URL", srv.URL+"/omarchy-cloud-2026.12.25-x86_64.qcow2")
	envJob, err := m.StartImagePull(model.PullImageRequest{URL: "omarchy-cloud", Name: "cloud-env"})
	if err != nil {
		t.Fatalf("StartImagePull env override: %v", err)
	}
	if envDone := waitPullJobDone(t, m, envJob.ID); envDone.Status != "done" {
		t.Fatalf("env override cloud pull failed: %+v", envDone)
	}

	// 5. ImportImage auto-decompresses .raw.gz and auto-marks omarchy-cloud base images as TinyReady.
	var gzBuf bytes.Buffer
	gw := gzip.NewWriter(&gzBuf)
	_, _ = gw.Write([]byte("raw-cloud-disk-bytes"))
	_ = gw.Close()
	gzSrc := filepath.Join(t.TempDir(), "omarchy-cloud-2026.12.25-x86_64.raw.gz")
	if err := os.WriteFile(gzSrc, gzBuf.Bytes(), 0o600); err != nil {
		t.Fatalf("write gzSrc: %v", err)
	}
	imported, err := m.ImportImage(model.ImportImageRequest{
		Name:       "omarchy-cloud-local",
		SourcePath: gzSrc,
		Copy:       true,
	})
	if err != nil {
		t.Fatalf("ImportImage .raw.gz: %v", err)
	}
	if !imported.TinyReady || imported.Kind != model.ImageKindBase || !strings.HasSuffix(imported.Path, ".raw") {
		t.Fatalf("unexpected imported cloud image: %+v", imported)
	}
	rawBytes, err := os.ReadFile(imported.Path)
	if err != nil || string(rawBytes) != "raw-cloud-disk-bytes" {
		t.Fatalf("decompressed import content mismatch: %q err=%v", string(rawBytes), err)
	}

	// 6. sealAutoPrepScript performs a clean inline Omarchy Cloud reset when 99-omarchy.cfg is present.
	sealScript := sealAutoPrepScript()
	for _, want := range []string{
		"/etc/cloud/cloud.cfg.d/99-omarchy.cfg",
		"cloud-init clean --logs --seed --configs all",
		"/etc/ssh/ssh_host_*",
		"/var/lib/tailscale/*",
		"truncate -s 0 /etc/machine-id",
		"chmod 0444 /etc/machine-id",
		"/etc/pacman.d/gnupg",
		"/var/lib/omarchy/image/pacman-keyring",
		"/var/lib/omamox-*",
		"/etc/omamox/tailscale.env",
	} {
		if !strings.Contains(sealScript, want) {
			t.Fatalf("sealAutoPrepScript missing %q:\n%s", want, sealScript)
		}
	}
	if strings.Contains(sealScript, "omarchy-cloud-seal") {
		t.Fatalf("sealAutoPrepScript should no longer delegate to omarchy-cloud-seal:\n%s", sealScript)
	}
}

func TestTailscaleOAuthPrefixServeAndLogoutOnDelete(t *testing.T) {
	t.Setenv("OMAMOX_TAILSCALE_AUTHKEY", "")
	m, env := newTestManager(t)

	env.mu.Lock()
	env.hostTailscale = qemu.HostTailscaleStatus{
		Connected: true,
		IP:        "100.64.0.10",
		Tailnet:   "tail32f559.ts.net",
	}
	var mintCalls int
	var mintedTags string
	var mintedEphemeral bool
	env.mintTailscaleKeyFn = func(clientID, clientSecret, tags string, ephemeral bool) (string, error) {
		mintCalls++
		mintedTags = tags
		mintedEphemeral = ephemeral
		if clientID != "k1234567890CNTRL" || clientSecret != "tskey-client-secret-topsecret" {
			return "", errors.New("bad oauth creds")
		}
		return "tskey-auth-ephemeral-minted9999", nil
	}
	env.mu.Unlock()

	// Reject invalid hostname prefix and half-configured OAuth
	badPrefix := "-invalid"
	if _, err := m.SetTailscaleConfig(model.UpdateTailscaleRequest{HostnamePrefix: &badPrefix}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for bad hostname prefix, got %v", err)
	}
	if _, err := m.SetTailscaleConfig(model.UpdateTailscaleRequest{OAuthClientID: "only-id"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid when only OAuthClientID set, got %v", err)
	}

	// Configure OAuth + HostnamePrefix + DefaultTags
	prefix := "mbu-a2"
	st, err := m.SetTailscaleConfig(model.UpdateTailscaleRequest{
		OAuthClientID:     "k1234567890CNTRL",
		OAuthClientSecret: "tskey-client-secret-topsecret",
		DefaultTags:       "tag:omamox",
		HostnamePrefix:    &prefix,
	})
	if err != nil {
		t.Fatalf("SetTailscaleConfig oauth: %v", err)
	}
	if !st.Configured || !st.OAuthConfigured || st.HostnamePrefix != "mbu-a2" {
		t.Fatalf("unexpected OAuth TailscaleStatus: %+v", st)
	}
	if st.OAuthClientIDHint != "k123...NTRL" {
		t.Fatalf("unexpected masked OAuthClientIDHint: %q", st.OAuthClientIDHint)
	}
	rawStatusJSON, _ := json.Marshal(st)
	if strings.Contains(string(rawStatusJSON), "topsecret") {
		t.Fatalf("OAuth client_secret leaked in TailscaleStatus: %s", string(rawStatusJSON))
	}
	if fi, err := os.Stat(m.Config().TailscaleOAuthPath()); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 tailscale_oauth.json, got %v err=%v", fi, err)
	}

	// SetTailscaleServe toggles serve and returns refreshed status
	serveSt, err := m.SetTailscaleServe(true, "127.0.0.1:8090")
	if err != nil {
		t.Fatalf("SetTailscaleServe(true): %v", err)
	}
	if !serveSt.ServeEnabled || serveSt.ServeURL != "https://host.tail32f559.ts.net/" {
		t.Fatalf("unexpected serve status: %+v", serveSt)
	}
	env.mu.Lock()
	serveCalls := append([]string(nil), env.setServeCalls...)
	env.mu.Unlock()
	if len(serveCalls) != 1 || serveCalls[0] != "true:http://127.0.0.1:8090" {
		t.Fatalf("unexpected setServeCalls: %v", serveCalls)
	}

	// TailscaleStatus passes the manager's configured ListenAddr to Serve target matching
	m.cfg.ListenAddr = "127.0.0.1:18090"
	env.mu.Lock()
	env.serveStatusFn = func(listenAddr string) (bool, string) {
		if listenAddr == "127.0.0.1:8090" {
			return true, "https://host.tail32f559.ts.net/"
		}
		return false, ""
	}
	env.mu.Unlock()
	otherPortSt := m.TailscaleStatus()
	if otherPortSt.ServeEnabled || otherPortSt.ServeURL != "" {
		t.Fatalf("expected ServeEnabled=false for non-matching daemon port 18090, got %+v", otherPortSt)
	}
	env.mu.Lock()
	gotAddr := env.lastServeStatusAddr
	env.serveStatusFn = nil
	env.mu.Unlock()
	if gotAddr != "127.0.0.1:18090" {
		t.Fatalf("expected tailscaleServeStatus called with 127.0.0.1:18090, got %q", gotAddr)
	}

	// CreateVM auto-mints ephemeral OAuth key and sets prefixed TailscaleHostname in seed.iso
	vm, err := m.CreateVM(model.CreateVMRequest{Name: "devbox", StartNow: true})
	if err != nil {
		t.Fatalf("CreateVM devbox: %v", err)
	}
	if mintCalls != 1 || mintedTags != "tag:omamox" || !mintedEphemeral {
		t.Fatalf("expected 1 ephemeral OAuth mint with tag:omamox, got calls=%d tags=%q eph=%v", mintCalls, mintedTags, mintedEphemeral)
	}
	seedRaw, _ := os.ReadFile(m.VMPaths(vm.Name).SeedISO)
	if !strings.Contains(string(seedRaw), "tskey-auth-ephemeral-minted9999") {
		t.Fatalf("expected minted key in seed.iso")
	}
	if !strings.Contains(string(seedRaw), "mbu-a2-devbox") {
		t.Fatalf("expected prefixed hostname mbu-a2-devbox in seed.iso")
	}

	// Reconcile uses prefixed hostname for TailscaleDNS
	env.mu.Lock()
	env.guestIPs = []string{"100.64.0.55"}
	env.mu.Unlock()
	got, err := m.GetVM(vm.Name)
	if err != nil {
		t.Fatalf("GetVM devbox: %v", err)
	}
	if got.TailscaleDNS != "mbu-a2-devbox.tail32f559.ts.net" {
		t.Fatalf("expected prefixed TailscaleDNS mbu-a2-devbox.tail32f559.ts.net, got %q", got.TailscaleDNS)
	}

	// DeleteVM calls best-effort guestTailscaleLogout before stopping
	if err := m.DeleteVM(vm.Name); err != nil {
		t.Fatalf("DeleteVM devbox: %v", err)
	}
	env.mu.Lock()
	logouts := append([]string(nil), env.guestTSLogoutCalls...)
	env.mu.Unlock()
	if len(logouts) != 1 {
		t.Fatalf("expected guestTailscaleLogout called once on DeleteVM, got %v", logouts)
	}
}

func TestLiveProcCPUAndRSSSampling(t *testing.T) {
	m, env := newTestManager(t)

	t0 := time.Now()
	samples := []qemu.ProcSample{
		{CPUTicks: 100, SampledAt: t0, RSSBytes: 256 * 1024 * 1024},
		{CPUTicks: 150, SampledAt: t0.Add(time.Second), RSSBytes: 384 * 1024 * 1024},
	}
	idx := 0
	env.mu.Lock()
	env.readProcSampleFn = func(pid int) (qemu.ProcSample, error) {
		if idx >= len(samples) {
			return samples[len(samples)-1], nil
		}
		s := samples[idx]
		idx++
		return s, nil
	}
	env.mu.Unlock()

	vm, err := m.CreateVM(model.CreateVMRequest{Name: "metrics-vm", StartNow: true})
	if err != nil {
		t.Fatalf("CreateVM: %v", err)
	}

	// First reconcile captures baseline sample (RSS populated, CPU=0)
	v1, err := m.GetVM(vm.Name)
	if err != nil {
		t.Fatalf("GetVM 1: %v", err)
	}
	if v1.MemRSSBytes != 256*1024*1024 || v1.CPUPercent != 0 {
		t.Fatalf("unexpected first metrics sample: rss=%d cpu=%.1f", v1.MemRSSBytes, v1.CPUPercent)
	}

	// Second reconcile computes 50 ticks / 1s / 100Hz = 50.0% CPU and updated RSS
	v2, err := m.GetVM(vm.Name)
	if err != nil {
		t.Fatalf("GetVM 2: %v", err)
	}
	if v2.MemRSSBytes != 384*1024*1024 || v2.CPUPercent != 50.0 {
		t.Fatalf("unexpected second metrics sample: rss=%d cpu=%.1f", v2.MemRSSBytes, v2.CPUPercent)
	}

	// Stopping VM clears CPU% and RSS to 0
	stopped, err := m.StopVM(vm.Name, true)
	if err != nil {
		t.Fatalf("StopVM: %v", err)
	}
	if stopped.CPUPercent != 0 || stopped.MemRSSBytes != 0 {
		t.Fatalf("expected cleared metrics on stop, got rss=%d cpu=%.1f", stopped.MemRSSBytes, stopped.CPUPercent)
	}
	// The disk grows with use, and its size is still shown when the VM is stopped
	if err := os.WriteFile(m.VMPaths(vm.Name).Disk, make([]byte, 3<<20), 0o600); err != nil {
		t.Fatal(err)
	}
	if grown, err := m.GetVM(vm.Name); err != nil || grown.DiskActual < 3<<20 || grown.DiskActual <= stopped.DiskActual {
		t.Fatalf("expected the disk usage to follow the disk, got %+v err=%v (was %d)", grown, err, stopped.DiskActual)
	}

}

func TestEphemeralAutoDeleteAndGPUAccel(t *testing.T) {
	m, env := newTestManager(t)

	events, unsub := m.Subscribe()
	defer unsub()

	// 1. Ephemeral VM auto-deletes on StopVM
	vm1, err := m.CreateVM(model.CreateVMRequest{
		Name:      "scratch-stop",
		Ephemeral: true,
		GPUAccel:  true,
		StartNow:  true,
	})
	if err != nil {
		t.Fatalf("CreateVM scratch-stop: %v", err)
	}
	if !vm1.Ephemeral || !vm1.GPUAccel {
		t.Fatalf("expected Ephemeral=true GPUAccel=true, got %+v", vm1)
	}
	paths1 := m.VMPaths(vm1.Name)

	if _, err := m.StopVM(vm1.Name, true); err != nil {
		t.Fatalf("StopVM scratch-stop: %v", err)
	}
	if _, err := m.store.GetVM(vm1.Name); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ephemeral VM removed from store after StopVM, got %v", err)
	}
	if _, err := os.Stat(paths1.DataDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected ephemeral VM DataDir deleted, got err=%v", err)
	}

	// Confirm vm.deleted event emitted
	sawDeleted := false
	deadline := time.After(300 * time.Millisecond)
	for !sawDeleted {
		select {
		case ev := <-events:
			if ev.Type == "vm.deleted" && ev.VM == "scratch-stop" {
				sawDeleted = true
			}
		case <-deadline:
			t.Fatalf("expected vm.deleted event for scratch-stop")
		}
	}

	// 2. Ephemeral VM auto-deletes on guest self-shutdown detected during reconcile
	vm2, err := m.CreateVM(model.CreateVMRequest{
		Name:      "scratch-selfexit",
		Ephemeral: true,
		StartNow:  true,
	})
	if err != nil {
		t.Fatalf("CreateVM scratch-selfexit: %v", err)
	}
	paths2 := m.VMPaths(vm2.Name)

	// Simulate guest poweroff (QMP closes and PID exits)
	env.mu.Lock()
	env.alivePIDs[vm2.PID] = false
	if ln := env.liveQMP[paths2.QMPSock]; ln != nil {
		_ = ln.Close()
		delete(env.liveQMP, paths2.QMPSock)
	}
	env.mu.Unlock()

	if _, err := m.GetVM(vm2.Name); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound after ephemeral guest self-shutdown reconcile, got %v", err)
	}
	if _, err := os.Stat(paths2.DataDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected ephemeral VM DataDir deleted after self-shutdown, got err=%v", err)
	}

	// 3. GPUAccel=true bypasses standby pool claim; GPUAccel=false + Ephemeral=true can claim standby
	baseSrc := filepath.Join(t.TempDir(), "base.qcow2")
	_ = os.WriteFile(baseSrc, []byte("mock-base"), 0o600)
	if _, err := m.ImportImage(model.ImportImageRequest{Name: "base", SourcePath: baseSrc, Copy: true}); err != nil {
		t.Fatalf("ImportImage: %v", err)
	}
	specGPU := validatedCreateSpec{startNow: true, image: "base", gpuAccel: true}
	if specGPU.canClaimFromPool() {
		t.Fatalf("GPUAccel=true must not claim non-GPU warm standby")
	}
	specEph := validatedCreateSpec{startNow: true, image: "base", ephemeral: true, gpuAccel: false}
	if !specEph.canClaimFromPool() {
		t.Fatalf("Ephemeral=true with GPUAccel=false should be eligible to claim warm standby")
	}
}

func TestCloneVMFromSnapshot(t *testing.T) {
	m, env := newTestManager(t)

	src, err := m.CreateVM(model.CreateVMRequest{Name: "snap-src"})
	if err != nil {
		t.Fatalf("CreateVM snap-src: %v", err)
	}
	if _, err := m.CreateSnapshot(src.Name, "clean-base"); err != nil {
		t.Fatalf("CreateSnapshot: %v", err)
	}

	// Missing snapshot -> ErrNotFound
	if _, err := m.CloneVM(src.Name, model.CloneVMRequest{TargetName: "missing-branch", Snapshot: "no-such-snap"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for missing snapshot, got %v", err)
	}
	// Invalid snapshot name -> ErrInvalid
	if _, err := m.CloneVM(src.Name, model.CloneVMRequest{TargetName: "bad-branch", Snapshot: "../evil"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for bad snapshot name, got %v", err)
	}

	// Branch from existing snapshot
	branch, err := m.CloneVM(src.Name, model.CloneVMRequest{TargetName: "branch-vm", Snapshot: "clean-base"})
	if err != nil {
		t.Fatalf("CloneVM from snapshot: %v", err)
	}
	if branch.InstanceID == src.InstanceID || branch.MACAddress == src.MACAddress || branch.SSHPort == src.SSHPort {
		t.Fatalf("expected fresh InstanceID/MAC/SSHPort on branched VM: src=%+v dst=%+v", src, branch)
	}

	env.mu.Lock()
	calls := append([][3]string(nil), env.convertSnapshotCalls...)
	env.mu.Unlock()
	foundDiskConvert, foundVarsConvert := false, false
	branchPaths := m.VMPaths(branch.Name)
	for _, c := range calls {
		if c[1] == "clean-base" && c[2] == branchPaths.Disk {
			foundDiskConvert = true
		}
		if c[1] == "clean-base" && c[2] == branchPaths.OVMFVarsQCOW2 {
			foundVarsConvert = true
		}
	}
	if !foundDiskConvert || !foundVarsConvert {
		t.Fatalf("expected convertSnapshot called for BOTH disk and OVMF_VARS.qcow2 (disk=%v vars=%v), got %v", foundDiskConvert, foundVarsConvert, calls)
	}
}

func TestExecVM(t *testing.T) {
	m, env := newTestManager(t)

	vm, err := m.CreateVM(model.CreateVMRequest{Name: "exec-vm"})
	if err != nil {
		t.Fatalf("CreateVM: %v", err)
	}

	// Empty command -> ErrInvalid
	if _, err := m.ExecVM(vm.Name, model.ExecRequest{}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for empty command, got %v", err)
	}
	// Stopped VM -> ErrConflict
	if _, err := m.ExecVM(vm.Name, model.ExecRequest{Command: []string{"uname", "-a"}}); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict on stopped VM, got %v", err)
	}

	if _, err := m.StartVM(vm.Name); err != nil {
		t.Fatalf("StartVM: %v", err)
	}

	env.mu.Lock()
	env.guestExecFn = func(sockPath, path string, args []string, stdin []byte) (int, string, string, error) {
		if path == "/bin/echo" && len(args) == 1 && args[0] == "hello" {
			return 0, "hello\n", "", nil
		}
		return 42, "", "boom\n", nil
	}
	env.mu.Unlock()

	res, err := m.ExecVM(vm.Name, model.ExecRequest{Command: []string{"/bin/echo", "hello"}, TimeoutSec: 5})
	if err != nil {
		t.Fatalf("ExecVM echo: %v", err)
	}
	if res.ExitCode != 0 || res.Stdout != "hello\n" || res.Stderr != "" {
		t.Fatalf("unexpected ExecVM result: %+v", res)
	}

	res2, err := m.ExecVM(vm.Name, model.ExecRequest{Command: []string{"/bin/false"}})
	if err != nil {
		t.Fatalf("ExecVM false: %v", err)
	}
	if res2.ExitCode != 42 || res2.Stderr != "boom\n" {
		t.Fatalf("unexpected non-zero ExecVM result: %+v", res2)
	}
}

func TestExportImportRoundTripAndTraversalRejection(t *testing.T) {
	m, _ := newTestManager(t)

	vm, err := m.CreateVM(model.CreateVMRequest{
		Name:     "export-src",
		Notes:    "important notes",
		GPUAccel: true,
		StartNow: true,
	})
	if err != nil {
		t.Fatalf("CreateVM: %v", err)
	}

	// Cannot export while running
	if _, err := m.ExportVM(vm.Name, ""); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict exporting running VM, got %v", err)
	}

	if _, err := m.StopVM(vm.Name, true); err != nil {
		t.Fatalf("StopVM: %v", err)
	}

	// Export to default ExportsDir
	archivePath, err := m.ExportVM(vm.Name, "")
	if err != nil {
		t.Fatalf("ExportVM: %v", err)
	}
	if !strings.HasPrefix(archivePath, m.Config().ExportsDir()) {
		t.Fatalf("expected default export inside ExportsDir, got %q", archivePath)
	}

	// Import under a new name
	imported, err := m.ImportVM(archivePath, "imported-vm")
	if err != nil {
		t.Fatalf("ImportVM: %v", err)
	}
	if imported.Name != "imported-vm" || imported.Notes != "important notes" || !imported.GPUAccel {
		t.Fatalf("unexpected imported VM metadata: %+v", imported)
	}
	if imported.InstanceID == "" || imported.InstanceID == vm.InstanceID {
		t.Fatalf("expected fresh InstanceID on import")
	}
	if imported.MACAddress == "" || imported.MACAddress == vm.MACAddress {
		t.Fatalf("expected fresh MACAddress on import")
	}
	if imported.SSHPort == 0 || imported.SSHPort == vm.SSHPort {
		t.Fatalf("expected fresh SSHPort on import")
	}
	impPaths := m.VMPaths(imported.Name)
	if fi, err := os.Stat(impPaths.DataDir); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("expected 0700 imported VM dir, got %v err=%v", fi, err)
	}
	if fi, err := os.Stat(impPaths.Disk); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 imported disk, got %v err=%v", fi, err)
	}
	if _, err := os.Stat(impPaths.OVMFVarsQCOW2); err != nil {
		t.Fatalf("expected OVMF_VARS.qcow2 imported: %v", err)
	}
	if _, err := os.Stat(impPaths.SeedISO); err != nil {
		t.Fatalf("expected seed.iso regenerated on import: %v", err)
	}

	// A disk that builds on a base image is exported merged with it
	srcDisk := m.VMPaths(vm.Name).Disk
	inspect := m.ops.inspectDisk
	m.ops.inspectDisk = func(path string) (*qemu.DiskInfo, error) {
		info, err := inspect(path)
		if err == nil && path == srcDisk {
			info.BackingFile = "/images/base.qcow2"
		}
		return info, err
	}
	m.ops.convertToBase = func(srcPath, destPath string) error {
		return os.WriteFile(destPath, []byte("merged:"+srcPath), 0o644)
	}
	if archivePath, err = m.ExportVM(vm.Name, ""); err != nil {
		t.Fatalf("ExportVM with base image: %v", err)
	}
	merged, err := m.ImportVM(archivePath, "imported-merged")
	if err != nil {
		t.Fatalf("ImportVM with base image: %v", err)
	}
	if got, err := os.ReadFile(m.VMPaths(merged.Name).Disk); err != nil || string(got) != "merged:"+srcDisk {
		t.Fatalf("expected the merged disk in the archive, got %q err=%v", got, err)
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(srcDisk), ".export-*")); len(left) != 0 {
		t.Fatalf("export left files behind: %v", left)
	}

	// Reject malicious archives: path traversal, absolute path, symlink, unknown file
	badCases := []struct {
		label string
		hdr   *tar.Header
		body  []byte
	}{
		{
			label: "traversal",
			hdr:   &tar.Header{Name: "../escape.qcow2", Mode: 0o600, Size: 4, Typeflag: tar.TypeReg},
			body:  []byte("evil"),
		},
		{
			label: "absolute",
			hdr:   &tar.Header{Name: "/etc/passwd", Mode: 0o600, Size: 4, Typeflag: tar.TypeReg},
			body:  []byte("evil"),
		},
		{
			label: "symlink",
			hdr:   &tar.Header{Name: "disk.qcow2", Mode: 0o777, Typeflag: tar.TypeSymlink, Linkname: "/etc/shadow"},
		},
		{
			label: "unknown",
			hdr:   &tar.Header{Name: "unexpected.sh", Mode: 0o600, Size: 4, Typeflag: tar.TypeReg},
			body:  []byte("evil"),
		},
		{
			label: "huge-meta",
			hdr:   &tar.Header{Name: "vm.json", Mode: 0o600, Size: maxExportMetaBytes + 64, Typeflag: tar.TypeReg},
			body:  bytes.Repeat([]byte("{"), maxExportMetaBytes+64),
		},
	}
	for _, tc := range badCases {
		badPath := filepath.Join(t.TempDir(), tc.label+".tar.gz")
		writeTestTarGz(t, badPath, tc.hdr, tc.body)
		if _, err := m.ImportVM(badPath, "bad-"+tc.label); !errors.Is(err, ErrInvalid) {
			t.Fatalf("case %s: expected ErrInvalid, got %v", tc.label, err)
		}
	}

	// Reject invalid VM name in ExportVM before creating any temp file
	if _, err := m.ExportVM("../escape", ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for unsafe ExportVM name, got %v", err)
	}
}

func writeTestTarGz(t *testing.T, path string, hdr *tar.Header, body []byte) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(hdr); err != nil {
		t.Fatal(err)
	}
	if len(body) > 0 {
		if _, err := tw.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestStopAllVMsGracefulAndStandbyDrain(t *testing.T) {
	m, env := newTestManager(t)

	// Start 2 regular VMs
	vm1, err := m.CreateVM(model.CreateVMRequest{Name: "app-1", StartNow: true})
	if err != nil {
		t.Fatalf("CreateVM app-1: %v", err)
	}
	vm2, err := m.CreateVM(model.CreateVMRequest{Name: "app-2", StartNow: true})
	if err != nil {
		t.Fatalf("CreateVM app-2: %v", err)
	}

	// Create a base image, configure pool target=1, and spawn a standby VM
	baseSrc := filepath.Join(t.TempDir(), "base.qcow2")
	_ = os.WriteFile(baseSrc, []byte("mock-base"), 0o600)
	if _, err := m.ImportImage(model.ImportImageRequest{Name: "base", SourcePath: baseSrc, Copy: true}); err != nil {
		t.Fatalf("ImportImage: %v", err)
	}
	target := 1
	if _, err := m.SetPoolConfig(model.UpdatePoolRequest{Target: &target}); err != nil {
		t.Fatalf("SetPoolConfig: %v", err)
	}
	baseImg, _ := m.store.GetImage("base")
	standbyName, err := m.spawnStandby(m.poolCfg, baseImg)
	if err != nil {
		t.Fatalf("spawnStandby: %v", err)
	}

	// Ensure mock QGA shutdown shuts down the mock QEMU processes cleanly
	env.mu.Lock()
	env.guestShutdownFn = func(sockPath, mode string) error {
		env.mu.Lock()
		defer env.mu.Unlock()
		for _, v := range []*model.VM{vm1, vm2} {
			p := m.VMPaths(v.Name)
			if p.QGASock == sockPath {
				env.alivePIDs[v.PID] = false
				if ln := env.liveQMP[p.QMPSock]; ln != nil {
					_ = ln.Close()
					delete(env.liveQMP, p.QMPSock)
				}
				return nil
			}
		}
		return errors.New("unknown sock")
	}
	env.mu.Unlock()

	errs := m.StopAllVMs()
	if len(errs) != 0 {
		t.Fatalf("StopAllVMs returned errors: %v", errs)
	}

	for _, name := range []string{"app-1", "app-2"} {
		got, err := m.GetVM(name)
		if err != nil {
			t.Fatalf("GetVM %s: %v", name, err)
		}
		if got.State != model.StateStopped {
			t.Fatalf("expected %s stopped, got %s", name, got.State)
		}
	}
	if _, err := m.store.GetVM(standbyName); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected standby %s drained/deleted on StopAllVMs, got %v", standbyName, err)
	}
	// Saved pool target must remain 1 (not wiped to 0!)
	if st := m.PoolStatus(); st.Target != 1 {
		t.Fatalf("expected StopAllVMs to preserve pool target=1, got %d", st.Target)
	}
}

func TestAutoAuthorizeHostSSHKeyFirstBoot(t *testing.T) {
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	hostKeyLine := sshkeys.MarshalAuthorizedKey(pub, "dhh@omarchy")
	hostKeyFP := sshkeys.FingerprintFromPublicKey(pub)

	root := t.TempDir()
	cfg := config.Config{
		DataDir:    filepath.Join(root, "data"),
		RuntimeDir: filepath.Join(root, "run"),
		ListenAddr: "127.0.0.1:0",
		SocketPath: filepath.Join(root, "run", "omamoxd.sock"),
	}
	ops := defaultBackendOps()
	ops.ensureSSHInclude = func(string) error { return nil }
	ops.hostSSHKey = func() string { return hostKeyLine + "\n" }

	// 1. First boot with no authorized_keys.json auto-authorizes host key as "Host Key" (0600)
	m1, err := newWithOps(cfg, ops)
	if err != nil {
		t.Fatalf("first boot newWithOps: %v", err)
	}
	keys := m1.ListAuthorizedSSHKeys()
	if len(keys) != 1 || keys[0].Label != "Host Key" || keys[0].Fingerprint != hostKeyFP {
		_ = m1.Close()
		t.Fatalf("expected auto-authorized Host Key, got %+v", keys)
	}
	if fi, err := os.Stat(cfg.AuthorizedKeysPath()); err != nil || fi.Mode().Perm() != 0o600 {
		_ = m1.Close()
		t.Fatalf("expected 0600 authorized_keys.json, got %v err=%v", fi, err)
	}

	// 2. User intentionally deletes all keys -> next restart must NOT re-add Host Key
	if err := m1.DeleteAuthorizedSSHKey("Host Key"); err != nil {
		_ = m1.Close()
		t.Fatalf("DeleteAuthorizedSSHKey: %v", err)
	}
	_ = m1.Close()

	m2, err := newWithOps(cfg, ops)
	if err != nil {
		t.Fatalf("second boot newWithOps: %v", err)
	}
	defer m2.Close()
	if got := m2.ListAuthorizedSSHKeys(); len(got) != 0 {
		t.Fatalf("expected cleared authorized_keys.json preserved on restart, got %+v", got)
	}

	// 3. Invalid host key is ignored gracefully on first boot
	badRoot := t.TempDir()
	badCfg := config.Config{
		DataDir:    filepath.Join(badRoot, "data"),
		RuntimeDir: filepath.Join(badRoot, "run"),
		ListenAddr: "127.0.0.1:0",
		SocketPath: filepath.Join(badRoot, "run", "omamoxd.sock"),
	}
	badOps := ops
	badOps.hostSSHKey = func() string { return "not-a-valid-ssh-key\n" }
	m3, err := newWithOps(badCfg, badOps)
	if err != nil {
		t.Fatalf("invalid host key should not fail startup: %v", err)
	}
	defer m3.Close()
	if got := m3.ListAuthorizedSSHKeys(); len(got) != 0 {
		t.Fatalf("expected 0 keys for invalid host key, got %+v", got)
	}
}

func TestAutoNameEphemeralAndAutoGPUForFullMode(t *testing.T) {
	m, env := newTestManager(t)

	// 1. Empty name with Ephemeral=true auto-generates scratch-<4hex>
	vm1, err := m.CreateVM(model.CreateVMRequest{Ephemeral: true, Mode: model.ModeTiny})
	if err != nil {
		t.Fatalf("CreateVM ephemeral unnamed: %v", err)
	}
	if !strings.HasPrefix(vm1.Name, "scratch-") || len(vm1.Name) != len("scratch-")+4 {
		t.Fatalf("expected scratch-<4hex>, got %q", vm1.Name)
	}
	if _, err := hex.DecodeString(strings.TrimPrefix(vm1.Name, "scratch-")); err != nil {
		t.Fatalf("expected hex suffix in %q: %v", vm1.Name, err)
	}

	// Non-ephemeral empty name is still rejected
	if _, err := m.CreateVM(model.CreateVMRequest{Ephemeral: false}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for non-ephemeral empty name, got %v", err)
	}

	// 2. GPUAccel is explicit opt-in only (not auto-enabled for full mode, since virtio-gpu-gl
	// exposes a stray renderD128 node that breaks vkms software rendering under omarchy-cloud-headless)
	vmFullNoCaps, err := m.CreateVM(model.CreateVMRequest{Name: "full-nocaps", Mode: model.ModeFull})
	if err != nil {
		t.Fatalf("CreateVM full-nocaps: %v", err)
	}
	if vmFullNoCaps.GPUAccel {
		t.Fatalf("expected GPUAccel=false when GPUAccelAvailable=false")
	}

	env.mu.Lock()
	env.gpuAccelAvailable = true
	env.mu.Unlock()

	vmFullDefault, err := m.CreateVM(model.CreateVMRequest{Name: "full-default", Mode: model.ModeFull})
	if err != nil {
		t.Fatalf("CreateVM full-default: %v", err)
	}
	if vmFullDefault.GPUAccel {
		t.Fatalf("expected GPUAccel=false by default for full mode unless explicitly requested")
	}

	vmFullExplicit, err := m.CreateVM(model.CreateVMRequest{Name: "full-gpu", Mode: model.ModeFull, GPUAccel: true})
	if err != nil {
		t.Fatalf("CreateVM full-gpu: %v", err)
	}
	if !vmFullExplicit.GPUAccel {
		t.Fatalf("expected GPUAccel=true when explicitly requested")
	}

	vmTinyNoGPU, err := m.CreateVM(model.CreateVMRequest{Name: "tiny-nogpu", Mode: model.ModeTiny})
	if err != nil {
		t.Fatalf("CreateVM tiny-nogpu: %v", err)
	}
	if vmTinyNoGPU.GPUAccel {
		t.Fatalf("expected GPUAccel=false for tiny mode even when GPUAccelAvailable=true")
	}
}

func TestSealVMAutoPrepRunningAndUnresponsiveQGA(t *testing.T) {
	m, env := newTestManager(t)

	// 1. Running VM with responsive QGA: auto-prep via GuestExec -> graceful QGA shutdown -> seal!
	vm, err := m.CreateVM(model.CreateVMRequest{Name: "live-tpl", StartNow: true})
	if err != nil {
		t.Fatalf("CreateVM live-tpl: %v", err)
	}
	paths := m.VMPaths(vm.Name)
	env.mu.Lock()
	env.guestShutdownFn = func(sockPath, mode string) error {
		if sockPath != paths.QGASock || mode != "powerdown" {
			return errors.New("unexpected shutdown args")
		}
		env.mu.Lock()
		env.alivePIDs[vm.PID] = false
		if ln := env.liveQMP[paths.QMPSock]; ln != nil {
			_ = ln.Close()
			delete(env.liveQMP, paths.QMPSock)
		}
		env.mu.Unlock()
		return nil
	}
	env.mu.Unlock()

	img, err := m.SealVM(vm.Name, model.SealVMRequest{
		ImageName:   "auto-base",
		Description: "Auto-prepped base",
		TinyReady:   true,
	})
	if err != nil {
		t.Fatalf("SealVM running with QGA: %v", err)
	}
	if img.Name != "auto-base" || img.Kind != model.ImageKindBase {
		t.Fatalf("unexpected sealed image: %+v", img)
	}
	env.mu.Lock()
	execCalls := append([]mockGuestExecCall(nil), env.guestExecCalls...)
	shutCalls := append([]string(nil), env.guestShutdownCalls...)
	env.mu.Unlock()
	if len(execCalls) != 1 || execCalls[0].Path != "/bin/bash" {
		t.Fatalf("expected 1 auto-prep GuestExec bash call, got %+v", execCalls)
	}
	script := execCalls[0].Stdin
	for _, want := range []string{"omamox-firstboot", "omamox-firstboot.service", "tailscaled.state", "ssh_host_*", "/etc/machine-id", "sync"} {
		if !strings.Contains(script, want) {
			t.Fatalf("auto-prep script missing %q", want)
		}
	}
	if strings.Contains(script, "pacman -S --needed --noconfirm qemu-guest-agent") || strings.Contains(script, "mkinitcpio") {
		t.Fatalf("auto-prep script should not run top-level pacman -S or mkinitcpio")
	}
	if len(shutCalls) != 1 || shutCalls[0] != "powerdown" {
		t.Fatalf("expected graceful QGA powerdown after auto-prep, got %v", shutCalls)
	}
	afterVM, err := m.GetVM(vm.Name)
	if err != nil || afterVM.State != model.StateStopped {
		t.Fatalf("expected sealed VM stopped after auto-seal, got %+v err=%v", afterVM, err)
	}

	// 2. Running VM with unresponsive QGA fails with ErrConflict and leaves VM running
	vm2, err := m.CreateVM(model.CreateVMRequest{Name: "no-qga-tpl", StartNow: true})
	if err != nil {
		t.Fatalf("CreateVM no-qga-tpl: %v", err)
	}
	env.mu.Lock()
	env.guestPingErr = errors.New("qga timeout")
	env.mu.Unlock()
	if _, err := m.SealVM(vm2.Name, model.SealVMRequest{ImageName: "no-qga-base"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict when QGA is unresponsive, got %v", err)
	}
	if st, err := m.GetVM(vm2.Name); err != nil || st.State != model.StateRunning {
		t.Fatalf("expected VM still running after QGA ping failure, got %+v err=%v", st, err)
	}

	// 3. Running VM where GuestExec returns non-zero fails without shutting down VM
	env.mu.Lock()
	env.guestPingErr = nil
	env.guestExecFn = func(sockPath, path string, args []string, stdin []byte) (int, string, string, error) {
		return 1, "", "prep failed\n", nil
	}
	env.mu.Unlock()
	if _, err := m.SealVM(vm2.Name, model.SealVMRequest{ImageName: "fail-prep-base"}); err == nil || !strings.Contains(err.Error(), "prep failed") {
		t.Fatalf("expected auto-prep exit error, got %v", err)
	}
	if st, err := m.GetVM(vm2.Name); err != nil || st.State != model.StateRunning {
		t.Fatalf("expected VM still running after prep failure, got %+v err=%v", st, err)
	}
}
