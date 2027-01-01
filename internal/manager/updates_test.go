package manager

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"omamox/internal/model"
)

func TestCheckAndStartImageUpdateCachingAndComparison(t *testing.T) {
	payload := []byte("omarchy-cloud-new-qcow2-payload")
	sum := sha256.Sum256(payload)
	shaHex := hex.EncodeToString(sum[:])

	var manifestFetches atomic.Int32
	var version atomic.Value
	version.Store("2026.12.28.559")

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cloud-edge/latest.json", "/cloud-edge-aarch64/latest.json":
			manifestFetches.Add(1)
			v := version.Load().(string)
			fmt.Fprintf(w, `{"version":"%s","channel":"cloud-edge","size":%d,"cloud":{"qcow2_url":"%s/cloud-%s.qcow2","sha256":"%s","size":%d}}`,
				v, len(payload), srv.URL, v, shaHex, len(payload))
		case "/cloud-2026.12.28.559.qcow2", "/cloud-2026.12.29.560.qcow2":
			_, _ = w.Write(payload)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	m, _ := newTestManager(t)
	m.ops.manifestBaseURL = srv.URL

	// 1. No omarchy-cloud image installed yet: available is false, latest metadata populated.
	info, err := m.CheckImageUpdate(false)
	if err != nil {
		t.Fatalf("CheckImageUpdate (empty): %v", err)
	}
	if info.Available || info.CurrentName != "" || info.LatestVersion != "2026.12.28.559" || info.LatestName != "omarchy-cloud-2026.12.28.559" || info.SizeBytes != int64(len(payload)) {
		t.Fatalf("unexpected empty update info: %+v", info)
	}
	if got := manifestFetches.Load(); got != 1 {
		t.Fatalf("expected 1 manifest fetch, got %d", got)
	}

	// 2. Install an older omarchy-cloud base image -> cached manifest immediately reports available=true without extra HTTP fetch.
	if err := m.store.PutImage(&model.Image{
		Name:      "omarchy-cloud-2026.12.27.558",
		Kind:      model.ImageKindBase,
		Format:    "qcow2",
		TinyReady: true,
		CreatedAt: time.Now().Add(-24 * time.Hour).UTC(),
	}); err != nil {
		t.Fatalf("PutImage old: %v", err)
	}
	info, err = m.CheckImageUpdate(false)
	if err != nil {
		t.Fatalf("CheckImageUpdate (cached): %v", err)
	}
	if !info.Available || info.CurrentName != "omarchy-cloud-2026.12.27.558" || info.LatestName != "omarchy-cloud-2026.12.28.559" {
		t.Fatalf("expected update available from cache: %+v", info)
	}
	if got := manifestFetches.Load(); got != 1 {
		t.Fatalf("expected cache hit (still 1 fetch), got %d", got)
	}

	// 3. ?refresh=1 bypasses the 10-minute cache and picks up newer version.
	version.Store("2026.12.29.560")
	info, err = m.CheckImageUpdate(true)
	if err != nil {
		t.Fatalf("CheckImageUpdate (refresh): %v", err)
	}
	if !info.Available || info.LatestVersion != "2026.12.29.560" || info.LatestName != "omarchy-cloud-2026.12.29.560" {
		t.Fatalf("expected refreshed version: %+v", info)
	}
	if got := manifestFetches.Load(); got != 2 {
		t.Fatalf("expected 2 fetches after refresh, got %d", got)
	}

	// 4. StartImageUpdate pulls the latest version via StartImagePull.
	job, err := m.StartImageUpdate()
	if err != nil {
		t.Fatalf("StartImageUpdate: %v", err)
	}
	done := waitPullJobDone(t, m, job.ID)
	if done.Status != "done" || done.Name != "omarchy-cloud-2026.12.29.560" {
		t.Fatalf("unexpected update pull job: %+v", done)
	}

	// 5. After pull completes, CheckImageUpdate reports available=false even while older image remains installed.
	info, err = m.CheckImageUpdate(false)
	if err != nil {
		t.Fatalf("CheckImageUpdate (after pull): %v", err)
	}
	if info.Available || info.CurrentName != "omarchy-cloud-2026.12.29.560" {
		t.Fatalf("expected up-to-date after pull: %+v", info)
	}
}

func TestCloudUpdatesFollowHostChannelAndAutoPull(t *testing.T) {
	payload := []byte("omarchy-cloud-channel-payload")
	sum := sha256.Sum256(payload)
	shaHex := hex.EncodeToString(sum[:])

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cloud-stable/latest.json", "/cloud-stable-aarch64/latest.json":
			fmt.Fprintf(w, `{"version":"4.6.3","channel":"cloud-stable","size":%d,"cloud":{"qcow2_url":"%s/stable.qcow2","sha256":"%s","size":%d}}`,
				len(payload), srv.URL, shaHex, len(payload))
		case "/cloud-rc/latest.json", "/cloud-rc-aarch64/latest.json":
			fmt.Fprintf(w, `{"version":"2027.01.02.10","channel":"cloud-rc","size":%d,"cloud":{"qcow2_url":"%s/rc.qcow2","sha256":"%s","size":%d}}`,
				len(payload), srv.URL, shaHex, len(payload))
		case "/cloud-edge/latest.json", "/cloud-edge-aarch64/latest.json":
			fmt.Fprintf(w, `{"version":"2027.01.02.11","channel":"cloud-edge","size":%d,"cloud":{"qcow2_url":"%s/edge.qcow2","sha256":"%s","size":%d}}`,
				len(payload), srv.URL, shaHex, len(payload))
		case "/stable.qcow2", "/rc.qcow2", "/edge.qcow2":
			_, _ = w.Write(payload)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	var currentChannel atomic.Value
	currentChannel.Store("stable")

	m, _ := newTestManager(t)
	m.ops.manifestBaseURL = srv.URL
	m.ops.hostChannel = func() string { return currentChannel.Load().(string) }

	// stable -> cloud-stable
	info, err := m.CheckImageUpdate(false)
	if err != nil || info.LatestVersion != "4.6.3" {
		t.Fatalf("expected stable 4.6.3, got %+v err=%v", info, err)
	}

	// rc -> cloud-rc (cache invalidates automatically on channel change)
	currentChannel.Store("rc")
	info, err = m.CheckImageUpdate(false)
	if err != nil || info.LatestVersion != "2027.01.02.10" {
		t.Fatalf("expected rc 2027.01.02.10, got %+v err=%v", info, err)
	}

	// dev -> cloud-edge
	currentChannel.Store("dev")
	info, err = m.CheckImageUpdate(false)
	if err != nil || info.LatestVersion != "2027.01.02.11" {
		t.Fatalf("expected dev->edge 2027.01.02.11, got %+v err=%v", info, err)
	}

	// Seed an older cloud image and verify StartAutoImageUpdater automatically pulls the channel's latest image.
	if err := m.store.PutImage(&model.Image{
		Name:      "omarchy-cloud-2027.01.01.1",
		Kind:      model.ImageKindBase,
		Format:    "qcow2",
		TinyReady: true,
		CreatedAt: time.Now().Add(-24 * time.Hour).UTC(),
	}); err != nil {
		t.Fatalf("PutImage old: %v", err)
	}
	m.ops.autoUpdateInterval = 20 * time.Millisecond
	m.StartAutoImageUpdater()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if img, err := m.store.GetImage("omarchy-cloud-2027.01.02.11"); err == nil && img != nil {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if img, err := m.store.GetImage("omarchy-cloud-2027.01.02.11"); err != nil || img == nil {
		t.Fatalf("expected StartAutoImageUpdater to pull omarchy-cloud-2027.01.02.11")
	}

	// Explicit CloudChannel setting in HostDefaults overrides host auto-detection and pulls the new channel immediately.
	stableCh := "stable"
	if _, err := m.SetDefaults(model.UpdateHostDefaultsRequest{CloudChannel: &stableCh}); err != nil {
		t.Fatalf("SetDefaults CloudChannel=stable: %v", err)
	}
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if img, err := m.store.GetImage("omarchy-cloud-4.6.3"); err == nil && img != nil {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if img, err := m.store.GetImage("omarchy-cloud-4.6.3"); err != nil || img == nil {
		t.Fatalf("expected switching CloudChannel to stable to pull omarchy-cloud-4.6.3")
	}
	info, err = m.CheckImageUpdate(false)
	if err != nil || info.Channel != "stable" || info.HostChannel != "edge" || info.Available {
		t.Fatalf("unexpected update info after switching to stable: %+v err=%v", info, err)
	}
}

func TestCloudImageTrackClassification(t *testing.T) {
	cases := []struct {
		name string
		desc string
		want string
	}{
		{"omarchy-cloud-2027.01.01.565", "Omarchy Cloud 2027.01.01.565 (x86_64)", "edge"},
		{"omarchy-cloud-2027.01.01.566-rc", "Omarchy RC 2027.01.01.566-rc (x86_64)", "rc"},
		{"omarchy-cloud-4.6.3", "Omarchy Cloud 4.6.3 (x86_64)", "stable"},
		{"omarchy-cloud-4.6.4rc1", "", "rc"},
		{"omarchy-cloud-edge", "", "edge"},
		{"custom-ubuntu", "Ubuntu 24.04", ""},
	}
	for _, tc := range cases {
		got := cloudImageTrack(&model.Image{Name: tc.name, Kind: model.ImageKindBase, Description: tc.desc})
		if got != tc.want {
			t.Fatalf("cloudImageTrack(%q, %q) = %q, want %q", tc.name, tc.desc, got, tc.want)
		}
	}
}
