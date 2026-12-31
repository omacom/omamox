package cli

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"flag"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"omamox/internal/api"
	"omamox/internal/config"
	"omamox/internal/manager"
	"omamox/internal/model"
	"omamox/internal/sshkeys"
	"omamox/internal/store"
)

func TestReorderFlags(t *testing.T) {
	bools := map[string]bool{"no-start": true, "no-passwordless-login": true}
	in := []string{"dev1", "--mode", "full", "--no-start", "--user=alice", "--preset", "medium"}
	got := reorderFlags(in, bools)
	want := []string{"--mode", "full", "--no-start", "--user=alice", "--preset", "medium", "dev1"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("reorderFlags:\n got  %v\n want %v", got, want)
	}

	// --help / -h must always be treated as boolean flags
	gotHelp := reorderFlags([]string{"dev1", "--help", "extra"}, nil)
	wantHelp := []string{"--help", "dev1", "extra"}
	if !reflect.DeepEqual(gotHelp, wantHelp) {
		t.Fatalf("reorderFlags --help:\n got  %v\n want %v", gotHelp, wantHelp)
	}

	// parseFlags auto-discovers bool flags from FlagSet
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	mode := fs.String("mode", "tiny", "")
	noStart := fs.Bool("no-start", false, "")
	if err := parseFlags(fs, []string{"vm1", "--no-start", "--mode", "full"}); err != nil {
		t.Fatalf("parseFlags: %v", err)
	}
	if !*noStart || *mode != "full" || fs.Arg(0) != "vm1" {
		t.Fatalf("parseFlags mismatch: noStart=%v mode=%q arg=%q", *noStart, *mode, fs.Arg(0))
	}
}

func TestParseSharesAndPorts(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}

	shares, err := parseShares([]string{"code:~/Work", "docs:/tmp/docs:ro", "~/Work", "/tmp/My Project:ro", "~/sub/Work"})
	if err != nil {
		t.Fatalf("parseShares: %v", err)
	}
	wantWork := filepath.Join(home, "Work")
	if len(shares) != 5 ||
		shares[0].Tag != "code" || shares[0].HostPath != wantWork || shares[0].ReadOnly ||
		!shares[1].ReadOnly ||
		shares[2].Tag != "work" || shares[2].HostPath != wantWork || shares[2].ReadOnly ||
		shares[3].Tag != "my-project" || shares[3].HostPath != "/tmp/My Project" || !shares[3].ReadOnly ||
		shares[4].Tag != "work-2" {
		t.Fatalf("unexpected shares: %+v (want %s)", shares, wantWork)
	}

	ports, err := parsePorts([]string{"8080:80", "udp:5353:53"})
	if err != nil {
		t.Fatalf("parsePorts: %v", err)
	}
	if len(ports) != 2 || ports[0].Protocol != "tcp" || ports[0].HostPort != 8080 || ports[1].Protocol != "udp" || ports[1].GuestPort != 53 {
		t.Fatalf("unexpected ports: %+v", ports)
	}

	if _, err := parsePorts([]string{"sctp:8080:80"}); err == nil {
		t.Fatal("expected error for invalid protocol")
	}
	if _, err := parsePorts([]string{"70000:80"}); err == nil {
		t.Fatal("expected error for port > 65535")
	}
}

func TestIsLoopbackListenAddr(t *testing.T) {
	for _, addr := range []string{"127.0.0.1:8090", "localhost:8090", "[::1]:8090"} {
		if !isLoopbackListenAddr(addr) {
			t.Errorf("expected %q to be loopback", addr)
		}
	}
	for _, addr := range []string{"0.0.0.0:8090", ":8090", "192.168.1.10:8090", "[::]:8090"} {
		if isLoopbackListenAddr(addr) {
			t.Errorf("expected %q to be non-loopback", addr)
		}
	}
}

func TestFormatDuration(t *testing.T) {
	if got := formatDuration(38 * time.Millisecond); got != "38ms" {
		t.Errorf("got %q, want 38ms", got)
	}
	if got := formatDuration(2150 * time.Millisecond); got != "2.1s" && got != "2.2s" {
		t.Errorf("got %q, want ~2.1s", got)
	}
}

func TestTailscaleCLICommandsAndNewFlags(t *testing.T) {
	t.Setenv("OMAMOX_TAILSCALE_AUTHKEY", "")
	tmp := t.TempDir()
	cfg := config.Config{
		DataDir:    filepath.Join(tmp, "data"),
		RuntimeDir: filepath.Join(tmp, "run"),
		ListenAddr: "127.0.0.1:0",
		SocketPath: filepath.Join(tmp, "run", "omamoxd.sock"),
	}
	mgr, err := manager.New(cfg)
	if err != nil {
		t.Fatalf("manager.New: %v", err)
	}
	defer mgr.Close()

	srv := api.NewServer(mgr, nil)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	client := api.NewClient(cfg, ts.URL)
	client.SetToken(srv.Token())

	// 1. tailscale set-key
	if err := cmdTailscale(client, []string{"set-key", "tskey-auth-k999999CNTRL-abcd4321", "--tags", "tag:omarchy", "--no-ssh"}); err != nil {
		t.Fatalf("cmdTailscale set-key: %v", err)
	}
	st, err := client.TailscaleStatus()
	if err != nil || !st.Configured || st.KeyHint != "tskey-auth-...4321" || st.DefaultTags != "tag:omarchy" || st.TailscaleSSH {
		t.Fatalf("unexpected status after set-key: %+v err=%v", st, err)
	}

	// Rotating key without --tags preserves existing default tags
	if err := cmdTailscale(client, []string{"set-key", "tskey-auth-k999999CNTRL-efgh8765"}); err != nil {
		t.Fatalf("cmdTailscale rotate key: %v", err)
	}
	st, err = client.TailscaleStatus()
	if err != nil || st.KeyHint != "tskey-auth-...8765" || st.DefaultTags != "tag:omarchy" {
		t.Fatalf("expected tags preserved on key rotation: %+v err=%v", st, err)
	}

	// 2. tailscale status
	if err := cmdTailscale(client, []string{"status"}); err != nil {
		t.Fatalf("cmdTailscale status: %v", err)
	}

	// 3. Mutual exclusion of --tailscale and --no-tailscale
	if err := cmdNew(client, []string{"conflict-vm", "--no-start", "--tailscale", "--no-tailscale"}); err == nil {
		t.Fatal("expected error when both --tailscale and --no-tailscale are specified")
	}

	// 4. tailscale clear-key
	if err := cmdTailscale(client, []string{"clear-key"}); err != nil {
		t.Fatalf("cmdTailscale clear-key: %v", err)
	}
	st, err = client.TailscaleStatus()
	if err != nil || st.Configured {
		t.Fatalf("expected cleared key: %+v err=%v", st, err)
	}

	// 5. vmTailnetCol helper formatting
	if got := vmTailnetCol(&model.VM{}); got != "-" {
		t.Errorf("got %q, want -", got)
	}
	if got := vmTailnetCol(&model.VM{Tailscale: true, State: model.StateRunning}); got != "enrolling" {
		t.Errorf("got %q, want enrolling", got)
	}
	if got := vmTailnetCol(&model.VM{Tailscale: true, TailscaleIP: "100.77.1.2"}); got != "100.77.1.2" {
		t.Errorf("got %q, want 100.77.1.2", got)
	}

	// Verify cmdNew --no-tailscale / --tailscale-key flag parsing via parseFlags
	fs := flag.NewFlagSet("new-ts-test", flag.ContinueOnError)
	tsEnable := fs.Bool("tailscale", false, "")
	noTS := fs.Bool("no-tailscale", false, "")
	tsKey := fs.String("tailscale-key", "", "")
	tsTags := fs.String("tailscale-tags", "", "")
	noTSSSH := fs.Bool("no-tailscale-ssh", false, "")
	if err := parseFlags(fs, []string{"box1", "--tailscale", "--tailscale-key", "tskey-auth-12345678", "--tailscale-tags", "tag:omarchy", "--no-tailscale-ssh"}); err != nil {
		t.Fatalf("parseFlags tailscale: %v", err)
	}
	if !*tsEnable || *noTS || *tsKey != "tskey-auth-12345678" || *tsTags != "tag:omarchy" || !*noTSSSH || fs.Arg(0) != "box1" {
		t.Fatalf("unexpected parsed flags: ts=%v noTS=%v key=%q tags=%q noSSH=%v arg=%q", *tsEnable, *noTS, *tsKey, *tsTags, *noTSSSH, fs.Arg(0))
	}
	if strings.Contains(st.KeyHint, "efgh8765") {
		t.Fatalf("cleared key hint must not retain secret")
	}
}

func TestPoolCLICommands(t *testing.T) {
	tmp := t.TempDir()
	cfg := config.Config{
		DataDir:    filepath.Join(tmp, "data"),
		RuntimeDir: filepath.Join(tmp, "run"),
		ListenAddr: "127.0.0.1:0",
		SocketPath: filepath.Join(tmp, "run", "omamoxd.sock"),
	}
	mgr, err := manager.New(cfg)
	if err != nil {
		t.Fatalf("manager.New: %v", err)
	}
	defer mgr.Close()

	// Import a base image so --image validation passes
	imgFile := filepath.Join(tmp, "base.qcow2")
	if err := os.WriteFile(imgFile, []byte("mock-base"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.ImportImage(model.ImportImageRequest{Name: "base", SourcePath: imgFile, Copy: true}); err != nil {
		t.Fatalf("ImportImage: %v", err)
	}

	srv := api.NewServer(mgr, nil)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	client := api.NewClient(cfg, ts.URL)
	client.SetToken(srv.Token())

	// 1. Default status
	if err := cmdPool(client, nil); err != nil {
		t.Fatalf("cmdPool default: %v", err)
	}

	// 2. pool set
	if err := cmdPool(client, []string{"set", "2", "--image", "base", "--preset", "medium", "--mode", "full"}); err != nil {
		t.Fatalf("cmdPool set: %v", err)
	}
	st, err := client.PoolStatus()
	if err != nil || st.Target != 2 || st.Image != "base" || st.Preset != "medium" || st.Mode != model.ModeFull {
		t.Fatalf("unexpected pool status after set: %+v err=%v", st, err)
	}

	// 3. Reject out-of-range target
	if err := cmdPool(client, []string{"set", "9"}); err == nil {
		t.Fatal("expected error for pool target 9")
	}

	// 4. pool status --json
	if err := cmdPool(client, []string{"status", "--json"}); err != nil {
		t.Fatalf("cmdPool status --json: %v", err)
	}

	// 5. pool drain
	if err := cmdPool(client, []string{"drain"}); err != nil {
		t.Fatalf("cmdPool drain: %v", err)
	}
	st, err = client.PoolStatus()
	if err != nil || st.Target != 0 {
		t.Fatalf("expected target=0 after drain, got %+v err=%v", st, err)
	}
}

func captureStdout(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	orig := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	os.Stdout = w
	runErr := fn()
	_ = w.Close()
	os.Stdout = orig
	out, readErr := io.ReadAll(r)
	_ = r.Close()
	if readErr != nil {
		t.Fatalf("read pipe: %v", readErr)
	}
	return string(out), runErr
}

func TestSystemdUnitKillModeProcess(t *testing.T) {
	unit := renderSystemdUnit("/usr/bin/omamox")
	for _, want := range []string{
		"[Service]",
		`EnvironmentFile=-%h/.config/omamox/daemon.env`,
		`ExecStart="/usr/bin/omamox" daemon`,
		"KillMode=process",
	} {
		if !strings.Contains(unit, want) {
			t.Fatalf("systemd unit missing %q:\n%s", want, unit)
		}
	}

	spaced := renderSystemdUnit(`/opt/my apps/omamox`)
	if !strings.Contains(spaced, `ExecStart="/opt/my apps/omamox" daemon`) {
		t.Fatalf("expected quoted ExecStart for path with spaces:\n%s", spaced)
	}

	env := renderSystemdEnvFile(func(k string) string {
		switch k {
		case "OMAMOX_LISTEN":
			return "0.0.0.0:8090"
		case "OMAMOX_TOKEN":
			return "secret token"
		case "OMAMOX_ALLOW_HOSTS":
			return "omamox.lan"
		default:
			return ""
		}
	})
	for _, want := range []string{
		"OMAMOX_LISTEN=0.0.0.0:8090\n",
		`OMAMOX_TOKEN="secret token"` + "\n",
		"OMAMOX_ALLOW_HOSTS=omamox.lan\n",
	} {
		if !strings.Contains(env, want) {
			t.Fatalf("daemon.env missing %q:\n%s", want, env)
		}
	}

	cfg := config.Config{ListenAddr: "127.0.0.1:8090"}
	printed, err := captureStdout(t, func() error {
		return cmdSystemd(cfg, []string{"print"})
	})
	if err != nil {
		t.Fatalf("cmdSystemd print: %v", err)
	}
	if !strings.Contains(printed, "KillMode=process") || !strings.Contains(printed, "EnvironmentFile=-%h/.config/omamox/daemon.env") {
		t.Fatalf("cmdSystemd print missing expected directives:\n%s", printed)
	}
	for _, want := range []string{
		"omamox-shutdown.service",
		"Type=oneshot",
		"RemainAfterExit=yes",
		"ExecStart=/bin/true",
		"shutdown",
		"TimeoutStopSec=30",
	} {
		if !strings.Contains(printed, want) {
			t.Fatalf("cmdSystemd print missing shutdown unit directive %q:\n%s", want, printed)
		}
	}

	shutUnit := renderSystemdShutdownUnit(`/opt/my apps/omamox`)
	if !strings.Contains(shutUnit, `ExecStop="/opt/my apps/omamox" shutdown`) {
		t.Fatalf("expected quoted ExecStop in shutdown unit:\n%s", shutUnit)
	}
}

func TestSystemdInstallRestartsActiveServiceOnly(t *testing.T) {
	fakeBinDir := t.TempDir()
	logPath := filepath.Join(t.TempDir(), "systemctl.log")
	fakeSystemctl := filepath.Join(fakeBinDir, "systemctl")
	script := `#!/bin/sh
echo "$@" >> "$FAKE_SYSTEMCTL_LOG"
if [ "$2" = "is-active" ]; then
  if [ "$FAKE_OMAMOX_ACTIVE" = "1" ]; then
    exit 0
  fi
  exit 3
fi
exit 0
`
	if err := os.WriteFile(fakeSystemctl, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	// Provide a stub loginctl too so warnIfLingerDisabled does not touch host loginctl
	fakeLoginctl := filepath.Join(fakeBinDir, "loginctl")
	if err := os.WriteFile(fakeLoginctl, []byte("#!/bin/sh\necho yes\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	t.Setenv("HOME", t.TempDir())
	t.Setenv("PATH", fakeBinDir)
	t.Setenv("FAKE_SYSTEMCTL_LOG", logPath)

	// 1. Fresh install (inactive): daemon-reload + enable --now, NO restart
	t.Setenv("FAKE_OMAMOX_ACTIVE", "0")
	out, err := captureStdout(t, func() error {
		return cmdSystemd(config.Config{}, []string{"install"})
	})
	if err != nil {
		t.Fatalf("cmdSystemd install (fresh): %v", err)
	}
	if !strings.Contains(out, "Enabled and started") {
		t.Fatalf("unexpected fresh install output: %q", out)
	}
	logRaw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	logStr := string(logRaw)
	if !strings.Contains(logStr, "--user daemon-reload") || !strings.Contains(logStr, "--user enable --now omamox.service omamox-shutdown.service") {
		t.Fatalf("missing expected systemctl calls on fresh install:\n%s", logStr)
	}
	if strings.Contains(logStr, "restart omamox.service") {
		t.Fatalf("did not expect restart on fresh install:\n%s", logStr)
	}

	// 2. Upgrade install (already active): daemon-reload + enable --now + restart omamox.service
	if err := os.WriteFile(logPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_OMAMOX_ACTIVE", "1")
	out, err = captureStdout(t, func() error {
		return cmdSystemd(config.Config{}, []string{"install"})
	})
	if err != nil {
		t.Fatalf("cmdSystemd install (upgrade): %v", err)
	}
	if !strings.Contains(out, "restarted omamox.service") {
		t.Fatalf("unexpected upgrade install output: %q", out)
	}
	logRaw, err = os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	logStr = string(logRaw)
	for _, want := range []string{
		"--user daemon-reload",
		"--user is-active --quiet omamox.service",
		"--user enable --now omamox.service omamox-shutdown.service",
		"--user restart omamox.service",
	} {
		if !strings.Contains(logStr, want) {
			t.Fatalf("missing expected systemctl call %q on upgrade:\n%s", want, logStr)
		}
	}
}

func TestTokenCommand(t *testing.T) {
	t.Setenv("OMAMOX_TOKEN", "")
	tmp := t.TempDir()
	cfg := config.Config{
		DataDir:    filepath.Join(tmp, "data"),
		RuntimeDir: filepath.Join(tmp, "run"),
		ListenAddr: "127.0.0.1:8090",
		SocketPath: filepath.Join(tmp, "run", "omamoxd.sock"),
	}

	// Missing token returns error
	if _, err := captureStdout(t, func() error { return cmdToken(cfg, nil) }); err == nil {
		t.Fatal("expected error when api.token does not exist")
	}

	// Persisted token is printed cleanly
	tok, err := api.EnsureAPIToken(cfg.APITokenPath())
	if err != nil {
		t.Fatal(err)
	}
	out, err := captureStdout(t, func() error { return cmdToken(cfg, nil) })
	if err != nil || strings.TrimSpace(out) != tok {
		t.Fatalf("cmdToken from file: out=%q want=%q err=%v", out, tok, err)
	}

	// OMAMOX_TOKEN override wins
	t.Setenv("OMAMOX_TOKEN", "env-override-token")
	out, err = captureStdout(t, func() error { return cmdToken(cfg, nil) })
	if err != nil || strings.TrimSpace(out) != "env-override-token" {
		t.Fatalf("cmdToken from env: out=%q err=%v", out, err)
	}
}

func TestSSHRejectsRemoteAddr(t *testing.T) {
	cfg := config.Config{ListenAddr: "127.0.0.1:8090"}
	client := api.NewClient(cfg, "http://remote.example:8090")
	err := cmdSSH(cfg, "http://remote.example:8090", client, []string{"dev1"})
	if err == nil || !strings.Contains(err.Error(), "Web UI Terminal") {
		t.Fatalf("expected remote addr rejection with hint, got: %v", err)
	}
	// --serial delegates to remote console (which contacts the remote daemon over HTTP/WS)
	for _, args := range [][]string{{"--serial", "dev1"}, {"dev1", "--serial"}} {
		err := cmdSSH(cfg, "http://remote.example:8090", client, args)
		if err == nil || !strings.Contains(err.Error(), "cannot reach omamox daemon") {
			t.Fatalf("cmdSSH(%v) expected remote daemon reachability error, got: %v", args, err)
		}
	}
}

func TestNewJSONWaitWaitsBeforePrinting(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	readyCalls := 0
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/images":
			_ = json.NewEncoder(w).Encode([]model.Image{{Name: "omarchy-cloud", Kind: model.ImageKindBase, TinyReady: true}})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/vms":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(model.VM{
				Name:    "waitbox",
				Mode:    model.ModeTiny,
				Preset:  "small",
				State:   model.StateRunning,
				SSHPort: ln.Addr().(*net.TCPAddr).Port,
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/vms/waitbox":
			_ = json.NewEncoder(w).Encode(model.VM{
				Name:     "waitbox",
				Mode:     model.ModeTiny,
				Preset:   "small",
				State:    model.StateRunning,
				GuestIPs: []string{"10.0.2.15"},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/vms/waitbox/ssh-ready":
			readyCalls++
			_ = json.NewEncoder(w).Encode(api.SSHReadyStatus{
				Ready: readyCalls >= 2,
				Host:  "127.0.0.1",
				Port:  ln.Addr().(*net.TCPAddr).Port,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	cfg := config.Config{ListenAddr: ts.URL}
	client := api.NewClient(cfg, ts.URL)

	out, err := captureStdout(t, func() error {
		return cmdNew(client, []string{"waitbox", "--json", "--wait", "--wait-timeout", "5s"})
	})
	if err != nil {
		t.Fatalf("cmdNew --json --wait: %v", err)
	}
	if readyCalls < 2 {
		t.Fatalf("expected cmdNew --json --wait to poll ssh-ready before returning, got %d calls", readyCalls)
	}
	var got model.VM
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("expected valid JSON stdout, got %q (err=%v)", out, err)
	}
	if got.Name != "waitbox" || len(got.GuestIPs) != 1 || got.GuestIPs[0] != "10.0.2.15" {
		t.Fatalf("expected post-wait refreshed VM JSON, got %+v", got)
	}
}

func TestVersionCommandAndFlag(t *testing.T) {
	orig := Version
	Version = "0.4.2-test"
	defer func() { Version = orig }()

	for _, args := range [][]string{{"version"}, {"--version"}, {"-v"}} {
		out, err := captureStdout(t, func() error {
			return run(args)
		})
		if err != nil {
			t.Fatalf("run(%v): %v", args, err)
		}
		if got, want := strings.TrimSpace(out), "omamox 0.4.2-test"; got != want {
			t.Fatalf("run(%v) output = %q, want %q", args, got, want)
		}
	}
}

func TestKeysCLICommands(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	cfg := config.Config{
		DataDir:    filepath.Join(tmp, "data"),
		RuntimeDir: filepath.Join(tmp, "run"),
		ListenAddr: "127.0.0.1:0",
		SocketPath: filepath.Join(tmp, "run", "omamoxd.sock"),
	}
	mgr, err := manager.New(cfg)
	if err != nil {
		t.Fatalf("manager.New: %v", err)
	}
	defer mgr.Close()

	srv := api.NewServer(mgr, nil)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	client := api.NewClient(cfg, ts.URL)
	client.SetToken(srv.Token())

	pub1, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pub2, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	line1 := sshkeys.MarshalAuthorizedKey(pub1, "alice@macbook")
	line2 := sshkeys.MarshalAuthorizedKey(pub2, "bob@linux")

	// 1. Empty list
	out, err := captureStdout(t, func() error { return cmdKeys(client, nil) })
	if err != nil || !strings.Contains(out, "No authorized SSH keys") {
		t.Fatalf("cmdKeys empty: out=%q err=%v", out, err)
	}

	// 2. Add inline key with --label
	out, err = captureStdout(t, func() error {
		return cmdKeys(client, []string{"add", "--label", "MacBook Pro", line1})
	})
	if err != nil || !strings.Contains(out, "MacBook Pro") {
		t.Fatalf("cmdKeys add inline: out=%q err=%v", out, err)
	}

	// 3. Add keys from @file (includes duplicate of line1 + comment + new line2)
	keyFile := filepath.Join(tmp, "authorized.pub")
	if err := os.WriteFile(keyFile, []byte("# team keys\n"+line1+"\n"+line2+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err = captureStdout(t, func() error {
		return cmdKeys(client, []string{"add", "@" + keyFile})
	})
	if err != nil || !strings.Contains(out, "bob@linux") {
		t.Fatalf("cmdKeys add @file: out=%q err=%v", out, err)
	}

	// 4. List keys + omamox key shows managed key and authorized keys
	out, err = captureStdout(t, func() error { return cmdKeys(client, []string{"ls"}) })
	if err != nil || !strings.Contains(out, "MacBook Pro") || !strings.Contains(out, "bob@linux") {
		t.Fatalf("cmdKeys ls: out=%q err=%v", out, err)
	}
	keyOut, err := captureStdout(t, func() error { return cmdKey(cfg, ts.URL, client, nil) })
	if err != nil || !strings.Contains(keyOut, "Authorized Keys (2):") || !strings.Contains(keyOut, "MacBook Pro") {
		t.Fatalf("cmdKey output: out=%q err=%v", keyOut, err)
	}

	// 5. Remove by label and by ID
	keys, err := client.ListAuthorizedSSHKeys()
	if err != nil || len(keys) != 2 {
		t.Fatalf("expected 2 keys, got %+v err=%v", keys, err)
	}
	if err := cmdKeys(client, []string{"rm", "MacBook Pro"}); err != nil {
		t.Fatalf("cmdKeys rm by label: %v", err)
	}
	if err := cmdKeys(client, []string{"rm", keys[1].ID}); err != nil {
		t.Fatalf("cmdKeys rm by ID: %v", err)
	}
	keys, err = client.ListAuthorizedSSHKeys()
	if err != nil || len(keys) != 0 {
		t.Fatalf("expected 0 keys after rm, got %+v err=%v", keys, err)
	}
}

func TestNewCLICommands(t *testing.T) {
	var (
		pullPolls       int
		lastCloneReq    model.CloneVMRequest
		lastCreateReq   model.CreateVMRequest
		lastTailscale   model.UpdateTailscaleRequest
		lastServeEnable *bool
		lastExecReq     model.ExecRequest
		lastImportReq   model.ImportVMRequest
		shutdownCalled  bool
	)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/images/pull":
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(model.PullJob{
				ID:         "job-1",
				Name:       "omarchy-4.6.3",
				Status:     "running",
				BytesDone:  512,
				BytesTotal: 1024,
				Percent:    50,
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/images/pulls/job-1":
			pullPolls++
			_ = json.NewEncoder(w).Encode(model.PullJob{
				ID:         "job-1",
				Name:       "omarchy-4.6.3",
				Status:     "done",
				BytesDone:  1024,
				BytesTotal: 1024,
				Percent:    100,
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/tailscale":
			_ = json.NewEncoder(w).Encode(model.TailscaleConfig{
				DefaultTags:       "tag:existing",
				TailscaleSSH:      true,
				OAuthConfigured:   true,
				OAuthClientIDHint: "kOAu...",
				HostnamePrefix:    "nuc1",
			})
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/tailscale":
			_ = json.NewDecoder(r.Body).Decode(&lastTailscale)
			prefix := ""
			if lastTailscale.HostnamePrefix != nil {
				prefix = *lastTailscale.HostnamePrefix
			}
			_ = json.NewEncoder(w).Encode(model.TailscaleConfig{
				OAuthConfigured:   lastTailscale.OAuthClientID != "",
				OAuthClientIDHint: "kOAu...",
				DefaultTags:       lastTailscale.DefaultTags,
				HostnamePrefix:    prefix,
				TailscaleSSH:      true,
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/tailscale/serve":
			var body struct {
				Enable bool `json:"enable"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			lastServeEnable = &body.Enable
			urlVal := ""
			if body.Enable {
				urlVal = "https://nuc1.tailnet.ts.net/"
			}
			_ = json.NewEncoder(w).Encode(model.TailscaleConfig{
				ServeEnabled: body.Enable,
				ServeURL:     urlVal,
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/images":
			_ = json.NewEncoder(w).Encode([]model.Image{{Name: "omarchy-cloud", Kind: model.ImageKindBase, TinyReady: true}})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/vms":
			_ = json.NewDecoder(r.Body).Decode(&lastCreateReq)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(model.VM{
				Name:      lastCreateReq.Name,
				Mode:      lastCreateReq.Mode,
				Preset:    lastCreateReq.Preset,
				Ephemeral: lastCreateReq.Ephemeral,
				GPUAccel:  lastCreateReq.GPUAccel,
				State:     model.StateRunning,
				VCPUs:     2,
				MemoryMB:  2048,
				DiskGB:    30,
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/vms":
			_ = json.NewEncoder(w).Encode([]*model.VM{
				{
					Name:        "scratch-1",
					Mode:        model.ModeTiny,
					Preset:      "small",
					State:       model.StateRunning,
					VCPUs:       2,
					MemoryMB:    2048,
					MemRSSBytes: 380 * 1024 * 1024,
					CPUPercent:  1.4,
					Ephemeral:   true,
					SSHPort:     22201,
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/images":
			_ = json.NewEncoder(w).Encode([]model.Image{{Name: "omarchy-cloud", Kind: model.ImageKindBase, TinyReady: true}})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/vms/scratch-run":
			_ = json.NewEncoder(w).Encode(model.VM{Name: "scratch-run", State: model.StateRunning, Mode: model.ModeTiny})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/vms/scratch-run/ssh-ready":
			_ = json.NewEncoder(w).Encode(api.SSHReadyStatus{Ready: true, Host: "127.0.0.1", Port: 22201})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/vms/scratch-run/gliff":
			_ = json.NewEncoder(w).Encode(model.GliffInfo{
				GliffAvailable:  true,
				SSHAlias:        "omamox-scratch-run",
				Command:         "gliff omamox-scratch-run",
				HeadlessCommand: "gliff --headless omamox-scratch-run",
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/vms/scratch-run/stop":
			_ = json.NewEncoder(w).Encode(model.VM{Name: "scratch-run", State: model.StateStopped})
		case r.Method == http.MethodDelete && r.URL.Path == "/api/v1/vms/scratch-run":
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/vms/scratch-run/gliff":
			_ = json.NewEncoder(w).Encode(model.GliffInfo{GliffAvailable: true, Launched: true, SSHAlias: "omamox-scratch-run"})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/vms/dev1/clone":
			_ = json.NewDecoder(r.Body).Decode(&lastCloneReq)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(model.VM{Name: lastCloneReq.TargetName, State: model.StateRunning})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/vms/dev1/exec":
			_ = json.NewDecoder(r.Body).Decode(&lastExecReq)
			code := 0
			if len(lastExecReq.Command) > 0 && lastExecReq.Command[0] == "false" {
				code = 7
			}
			_ = json.NewEncoder(w).Encode(model.ExecResult{
				ExitCode: code,
				Stdout:   "guest-out\n",
				Stderr:   "",
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/vms/dev1/export":
			w.Header().Set("Content-Type", "application/gzip")
			_, _ = w.Write([]byte("fake-tar-gz-bytes"))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/vms/import":
			_ = json.NewDecoder(r.Body).Decode(&lastImportReq)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(model.VM{
				Name:     lastImportReq.Name,
				Mode:     model.ModeTiny,
				Preset:   "small",
				VCPUs:    2,
				MemoryMB: 2048,
				DiskGB:   30,
				State:    model.StateStopped,
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/system/shutdown":
			shutdownCalled = true
			_ = json.NewEncoder(w).Encode(api.ShutdownResult{Stopped: true, Errors: []string{}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	cfg := config.Config{ListenAddr: ts.URL}
	client := api.NewClient(cfg, ts.URL)

	// 1. image pull
	out, err := captureStdout(t, func() error {
		return cmdImage(cfg, ts.URL, client, []string{"pull", "omarchy-iso"})
	})
	if err != nil || pullPolls < 1 || !strings.Contains(out, `Pulled image "omarchy-4.6.3"`) {
		t.Fatalf("image pull: out=%q polls=%d err=%v", out, pullPolls, err)
	}

	// 2. tailscale set-oauth via env var (must not print secret)
	t.Setenv("OMAMOX_TAILSCALE_OAUTH_SECRET", "tskey-client-super-secret")
	out, err = captureStdout(t, func() error {
		return cmdTailscale(client, []string{"set-oauth", "kOAuthClientID", "--tags", "tag:omamox", "--prefix", "nuc1"})
	})
	if err != nil || lastTailscale.OAuthClientID != "kOAuthClientID" || lastTailscale.OAuthClientSecret != "tskey-client-super-secret" ||
		lastTailscale.HostnamePrefix == nil || *lastTailscale.HostnamePrefix != "nuc1" {
		t.Fatalf("tailscale set-oauth: req=%+v err=%v", lastTailscale, err)
	}
	if strings.Contains(out, "super-secret") {
		t.Fatalf("tailscale set-oauth leaked secret in output: %q", out)
	}

	// 3. tailscale set-prefix & serve on/off
	if _, err := captureStdout(t, func() error {
		return cmdTailscale(client, []string{"set-prefix", "box2"})
	}); err != nil || lastTailscale.HostnamePrefix == nil || *lastTailscale.HostnamePrefix != "box2" {
		t.Fatalf("tailscale set-prefix: req=%+v err=%v", lastTailscale, err)
	}
	out, err = captureStdout(t, func() error {
		return cmdTailscale(client, []string{"serve", "on"})
	})
	if err != nil || lastServeEnable == nil || !*lastServeEnable || !strings.Contains(out, "https://nuc1.tailnet.ts.net/") {
		t.Fatalf("tailscale serve on: out=%q enable=%v err=%v", out, lastServeEnable, err)
	}
	if _, err := captureStdout(t, func() error {
		return cmdTailscale(client, []string{"serve", "off"})
	}); err != nil || lastServeEnable == nil || *lastServeEnable {
		t.Fatalf("tailscale serve off: enable=%v err=%v", lastServeEnable, err)
	}

	// 4. new --ephemeral --gpu
	if _, err := captureStdout(t, func() error {
		return cmdNew(client, []string{"scratch-gpu", "--ephemeral", "--gpu"})
	}); err != nil || !lastCreateReq.Ephemeral || !lastCreateReq.GPUAccel {
		t.Fatalf("cmdNew --ephemeral --gpu: req=%+v err=%v", lastCreateReq, err)
	}

	// 5. ls shows live RSS / CPU and [scratch]
	out, err = captureStdout(t, func() error {
		return cmdList(client, nil)
	})
	if err != nil || !strings.Contains(out, "scratch-1 [scratch]") || !strings.Contains(out, "380M / 2G (1.4%)") {
		t.Fatalf("cmdList live usage: out=%q err=%v", out, err)
	}

	// 6. clone with @snapshot
	if _, err := captureStdout(t, func() error {
		return cmdClone(client, []string{"dev1@before-upgrade", "dev2", "--start"})
	}); err != nil || lastCloneReq.Snapshot != "before-upgrade" || lastCloneReq.TargetName != "dev2" || !lastCloneReq.StartNow {
		t.Fatalf("cmdClone @snap: req=%+v err=%v", lastCloneReq, err)
	}

	// 7. exec propagates stdout and guest exit code
	out, err = captureStdout(t, func() error {
		return cmdExec(client, []string{"dev1", "--", "uname", "-a"})
	})
	if err != nil || out != "guest-out\n" || !reflect.DeepEqual(lastExecReq.Command, []string{"uname", "-a"}) {
		t.Fatalf("cmdExec ok: out=%q req=%+v err=%v", out, lastExecReq, err)
	}
	if err := cmdExec(client, []string{"dev1", "--", "false"}); err == nil {
		t.Fatal("expected non-zero exitCodeError from cmdExec")
	} else if ec, ok := err.(exitCodeError); !ok || ec.code != 7 {
		t.Fatalf("expected exitCodeError{7}, got %T %v", err, err)
	}

	// 8. cp rejects remote addr and parses <vm>:<path> specs cleanly
	if err := cmdCP("http://remote.example:8090", client, []string{"dev1:/tmp/a", "./a"}); err == nil || !strings.Contains(err.Error(), "local access") {
		t.Fatalf("expected remote addr rejection from cmdCP, got %v", err)
	}
	if vm, p, ok := parseVMCopySpec("dev1:/etc/hosts"); !ok || vm != "dev1" || p != "/etc/hosts" {
		t.Fatalf("parseVMCopySpec remote: vm=%q p=%q ok=%v", vm, p, ok)
	}
	if _, _, ok := parseVMCopySpec("./local:file"); ok {
		t.Fatal("expected local ./ path not parsed as VM spec")
	}

	// 9. export & import
	exportDest := filepath.Join(t.TempDir(), "dev1.tar.gz")
	if _, err := captureStdout(t, func() error {
		return cmdExport(client, []string{"dev1", exportDest})
	}); err != nil {
		t.Fatalf("cmdExport: %v", err)
	}
	rawExport, err := os.ReadFile(exportDest)
	if err != nil || string(rawExport) != "fake-tar-gz-bytes" {
		t.Fatalf("exported file mismatch: %q err=%v", string(rawExport), err)
	}
	if _, err := captureStdout(t, func() error {
		return cmdImport(client, []string{exportDest, "--name", "dev1-copy"})
	}); err != nil || lastImportReq.Name != "dev1-copy" || lastImportReq.ArchivePath != exportDest {
		t.Fatalf("cmdImport: req=%+v err=%v", lastImportReq, err)
	}

	// 10. shutdown
	out, err = captureStdout(t, func() error {
		return cmdShutdown(client, nil)
	})
	if err != nil || !shutdownCalled || !strings.Contains(out, "All running instances stopped") {
		t.Fatalf("cmdShutdown: out=%q called=%v err=%v", out, shutdownCalled, err)
	}

	// 11. run --rm --control (and backwards-compatible --gliff alias)
	origGliffRunner := runVMGliffForeground
	var gliffAlias string
	runVMGliffForeground = func(ctx context.Context, info *model.GliffInfo, headless bool) error {
		gliffAlias = info.SSHAlias
		return nil
	}
	defer func() { runVMGliffForeground = origGliffRunner }()

	out, err = captureStdout(t, func() error {
		return cmdRun("", client, []string{"scratch-run", "--rm", "--control", "--gpu"})
	})
	if err != nil || !lastCreateReq.Ephemeral || !lastCreateReq.GPUAccel || gliffAlias != "omamox-scratch-run" || !strings.Contains(out, "Controlling scratch-run via Gliff (omamox-scratch-run)") {
		t.Fatalf("cmdRun --rm --control: out=%q alias=%q req=%+v err=%v", out, gliffAlias, lastCreateReq, err)
	}

	gliffAlias = ""
	out, err = captureStdout(t, func() error {
		return cmdRun("", client, []string{"scratch-run", "--rm", "--gliff"})
	})
	if err != nil || gliffAlias != "omamox-scratch-run" || !strings.Contains(out, "Controlling scratch-run via Gliff") {
		t.Fatalf("cmdRun --rm --gliff alias: out=%q alias=%q err=%v", out, gliffAlias, err)
	}

	// 12. control command + hidden gliff alias (launch & --print)
	out, err = captureStdout(t, func() error {
		return cmdControl(client, []string{"scratch-run", "--print", "--headless"})
	})
	if err != nil || strings.TrimSpace(out) != "gliff --headless omamox-scratch-run" {
		t.Fatalf("cmdControl --print --headless: out=%q err=%v", out, err)
	}
	out, err = captureStdout(t, func() error {
		return run([]string{"--addr", ts.URL, "control", "scratch-run"})
	})
	if err != nil || !strings.Contains(out, "Controlling scratch-run (desktop via Gliff)") {
		t.Fatalf("run control: out=%q err=%v", out, err)
	}
	out, err = captureStdout(t, func() error {
		return run([]string{"--addr", ts.URL, "gliff", "scratch-run"})
	})
	if err != nil || !strings.Contains(out, "Controlling scratch-run (desktop via Gliff)") {
		t.Fatalf("run gliff alias: out=%q err=%v", out, err)
	}
}

func TestForceRemoveEphemeralVM(t *testing.T) {
	t.Setenv("OMAMOX_NO_SSH_INCLUDE", "1")
	cfg := config.Config{DataDir: t.TempDir(), RuntimeDir: t.TempDir()}
	st, err := store.Open(cfg.StatePath())
	if err != nil {
		t.Fatal(err)
	}
	// A failed boot exercises the same delete-on-stop path without starting QEMU.
	for _, name := range []string{"scratch-cli", "scratch-api"} {
		if err := st.CreateVM(&model.VM{Name: name, Ephemeral: true, State: model.StateError}); err != nil {
			t.Fatal(err)
		}
	}
	mgr, err := manager.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()
	srv := api.NewServer(mgr, nil)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	client := api.NewClient(cfg, ts.URL)
	client.SetToken(srv.Token())

	if err := cmdRemove(client, []string{"scratch-cli", "--force"}); err != nil {
		t.Errorf("rm --force: %v", err)
	}
	req, _ := http.NewRequest(http.MethodDelete, ts.URL+"/api/v1/vms/scratch-api?force=true", nil)
	req.Header.Set("Authorization", "Bearer "+srv.Token())
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("forced DELETE: %s", resp.Status)
	}
	if vms := mgr.ListVMs(); len(vms) != 0 {
		t.Errorf("expected both disposable VMs to be removed, got %d left", len(vms))
	}
}

func TestRunEphemeralCleanupOnCancelAndError(t *testing.T) {
	var (
		mu         sync.Mutex
		forceStops []string
		deletes    []string
		failGliff  bool
		sshReady   bool
		vmExists   bool
	)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/images":
			_ = json.NewEncoder(w).Encode([]model.Image{{Name: "omarchy-cloud", Kind: model.ImageKindBase, TinyReady: true}})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/vms":
			var req model.CreateVMRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			vmExists = true
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(model.VM{Name: req.Name, State: model.StateRunning, Ephemeral: req.Ephemeral, Mode: req.Mode, Preset: req.Preset})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/vms/") && strings.HasSuffix(r.URL.Path, "/ssh-ready"):
			_ = json.NewEncoder(w).Encode(api.SSHReadyStatus{Ready: sshReady})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/gliff"):
			if failGliff {
				http.Error(w, `{"error":"gliff crashed"}`, http.StatusInternalServerError)
				return
			}
			name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/vms/"), "/gliff")
			_ = json.NewEncoder(w).Encode(model.GliffInfo{GliffAvailable: true, SSHAlias: "omamox-" + name})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/vms/"):
			if !vmExists {
				http.Error(w, `{"error":"not found"}`, http.StatusNotFound)
				return
			}
			name := strings.TrimPrefix(r.URL.Path, "/api/v1/vms/")
			_ = json.NewEncoder(w).Encode(model.VM{Name: name, State: model.StateRunning, Ephemeral: true})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/stop"):
			name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/vms/"), "/stop")
			if r.URL.Query().Get("force") == "true" {
				forceStops = append(forceStops, name)
			}
			_ = json.NewEncoder(w).Encode(model.VM{Name: name, State: model.StateStopped})
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/api/v1/vms/"):
			name := strings.TrimPrefix(r.URL.Path, "/api/v1/vms/")
			vmExists = false
			deletes = append(deletes, name)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/gliff"):
			if failGliff {
				http.Error(w, `{"error":"gliff crashed"}`, http.StatusInternalServerError)
				return
			}
			_ = json.NewEncoder(w).Encode(model.GliffInfo{GliffAvailable: true, Launched: true})
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	cfg := config.Config{ListenAddr: ts.URL}
	client := api.NewClient(cfg, ts.URL)

	// 1. Ctrl+C (canceled context) during waitForVMSSH cleans up ephemeral VM immediately via force stop + delete.
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(60 * time.Millisecond)
		cancel()
	}()
	err := cmdRunWithContext(ctx, "", client, []string{"scratch-ctrlc", "--rm", "--wait-timeout", "5s"})
	if ec, ok := err.(exitCodeError); !ok || ec.code != 130 {
		t.Fatalf("expected exitCodeError{130} on cancel, got %T %v", err, err)
	}
	mu.Lock()
	gotStops := append([]string(nil), forceStops...)
	gotDeletes := append([]string(nil), deletes...)
	mu.Unlock()
	if len(gotStops) != 1 || gotStops[0] != "scratch-ctrlc" || len(gotDeletes) != 1 || gotDeletes[0] != "scratch-ctrlc" {
		t.Fatalf("expected force stop & delete of scratch-ctrlc, got stops=%v deletes=%v", gotStops, gotDeletes)
	}

	// 2. Gliff launch error with --rm cleans up ephemeral VM immediately via force stop + delete.
	mu.Lock()
	forceStops, deletes = nil, nil
	sshReady, failGliff = true, true
	mu.Unlock()
	if err := cmdRunWithContext(context.Background(), "", client, []string{"scratch-gliff-err", "--rm", "--gliff"}); err == nil {
		t.Fatal("expected error when GliffInfo fails")
	}
	mu.Lock()
	gotStops = append([]string(nil), forceStops...)
	gotDeletes = append([]string(nil), deletes...)
	mu.Unlock()
	if len(gotStops) != 1 || gotStops[0] != "scratch-gliff-err" || len(gotDeletes) != 1 || gotDeletes[0] != "scratch-gliff-err" {
		t.Fatalf("expected force stop & delete of scratch-gliff-err, got stops=%v deletes=%v", gotStops, gotDeletes)
	}

	// 3. Foreground --rm --gliff waits until Gliff closes, then destroys disposable VM immediately.
	origRunner := runVMGliffForeground
	gliffEntered := make(chan struct{})
	closeGliff := make(chan struct{})
	runVMGliffForeground = func(ctx context.Context, info *model.GliffInfo, headless bool) error {
		close(gliffEntered)
		<-closeGliff
		return nil
	}
	defer func() { runVMGliffForeground = origRunner }()

	mu.Lock()
	forceStops, deletes = nil, nil
	sshReady, failGliff = true, false
	mu.Unlock()

	runDone := make(chan error, 1)
	go func() {
		runDone <- cmdRunWithContext(context.Background(), "", client, []string{"scratch-gliff-fg", "--rm", "--gliff"})
	}()

	<-gliffEntered
	// While Gliff window is still open, VM must NOT be deleted yet.
	time.Sleep(40 * time.Millisecond)
	mu.Lock()
	earlyDeletes := len(deletes)
	mu.Unlock()
	if earlyDeletes != 0 {
		t.Fatalf("expected VM kept alive while foreground Gliff is open, got %d deletes", earlyDeletes)
	}

	// Close Gliff window -> cmdRun immediately destroys the ephemeral VM.
	close(closeGliff)
	if err := <-runDone; err != nil {
		t.Fatalf("cmdRun --rm --gliff foreground: %v", err)
	}
	mu.Lock()
	gotDeletes = append([]string(nil), deletes...)
	mu.Unlock()
	if len(gotDeletes) != 1 || gotDeletes[0] != "scratch-gliff-fg" {
		t.Fatalf("expected ephemeral VM deleted on Gliff exit, got deletes=%v", gotDeletes)
	}
}

func TestV1OpenPanelStatusAndShortcuts(t *testing.T) {
	t.Setenv("OMAMOX_TOKEN", "")
	t.Setenv("OMAMOX_ADDR", "")

	// Use short temp dir so Unix socket path fits within 108 bytes.
	root, err := os.MkdirTemp("", "omxcli-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })

	cfg := config.Config{
		DataDir:    filepath.Join(root, "data"),
		RuntimeDir: filepath.Join(root, "run"),
		ListenAddr: "127.0.0.1:0",
		SocketPath: filepath.Join(root, "run", "omamoxd.sock"),
	}

	// 1. panel-status when daemon is stopped -> {"daemon_running":false} with exit 0
	out, err := captureStdout(t, func() error {
		return cmdPanelStatus(cfg, "", api.NewClient(cfg, ""), []string{"--json"})
	})
	if err != nil {
		t.Fatalf("cmdPanelStatus offline: %v", err)
	}
	var off map[string]any
	if err := json.Unmarshal([]byte(out), &off); err != nil || off["daemon_running"] != false {
		t.Fatalf("expected daemon_running=false JSON, got %q err=%v", out, err)
	}

	// 2. open when daemon stopped and no systemctl service -> helpful hint
	emptyBin := t.TempDir()
	origPath := os.Getenv("PATH")
	t.Setenv("PATH", emptyBin)
	if err := cmdOpen(cfg, "", "", func() *api.Client { return api.NewClient(cfg, "") }, []string{"--print"}); err == nil || !strings.Contains(err.Error(), "omamox daemon") {
		t.Fatalf("expected daemon hint when stopped, got: %v", err)
	}
	t.Setenv("PATH", origPath)

	// 3. Start a real lightweight API server on a real Unix socket + TCP listener
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	freePortAddr := ln.Addr().String()
	_ = ln.Close()

	cfg.ListenAddr = freePortAddr
	mgr, err := manager.New(cfg)
	if err != nil {
		t.Fatalf("manager.New: %v", err)
	}
	defer mgr.Close()

	baseFile := filepath.Join(root, "base.qcow2")
	if err := os.WriteFile(baseFile, []byte("mock-base"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.ImportImage(model.ImportImageRequest{Name: "base", SourcePath: baseFile, TinyReady: true, Copy: true}); err != nil {
		t.Fatalf("ImportImage: %v", err)
	}

	tok, err := api.EnsureAPIToken(cfg.APITokenPath())
	if err != nil {
		t.Fatal(err)
	}
	srv := api.NewServer(mgr, nil)
	srv.SetToken(tok)
	ctx, cancel := context.WithCancel(context.Background())
	srvDone := make(chan error, 1)
	go func() { srvDone <- srv.ListenAndServe(ctx) }()
	defer func() {
		cancel()
		<-srvDone
	}()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && !dialUnixSocketReady(cfg.SocketPath) {
		time.Sleep(15 * time.Millisecond)
	}
	if !dialUnixSocketReady(cfg.SocketPath) {
		t.Fatalf("unix socket %s did not become ready", cfg.SocketPath)
	}

	// Verify open --print discovers daemon's real ListenAddr even when client cfg has default port!
	clientCfg := cfg
	clientCfg.ListenAddr = config.DefaultListenAddr
	mkClient := func() *api.Client { return api.NewClient(clientCfg, "") }

	gotURL, err := captureStdout(t, func() error {
		return cmdOpen(clientCfg, "", "", mkClient, []string{"--print"})
	})
	wantBase := "http://" + freePortAddr + "/#unlock=" + tok
	if err != nil || strings.TrimSpace(gotURL) != wantBase {
		t.Fatalf("open --print: got %q want %q err=%v", strings.TrimSpace(gotURL), wantBase, err)
	}

	gotNewURL, err := captureStdout(t, func() error {
		return cmdOpen(clientCfg, "", "", mkClient, []string{"--new", "--print"})
	})
	if err != nil || strings.TrimSpace(gotNewURL) != wantBase+"&next=new" {
		t.Fatalf("open --new --print: got %q err=%v", strings.TrimSpace(gotNewURL), err)
	}

	gotVMURL, err := captureStdout(t, func() error {
		return cmdOpen(clientCfg, "", "", mkClient, []string{"dev1", "--print"})
	})
	if err != nil || strings.TrimSpace(gotVMURL) != wantBase+"&next=vm/dev1/terminal" {
		t.Fatalf("open dev1 --print: got %q err=%v", strings.TrimSpace(gotVMURL), err)
	}

	// 4. panel-status when daemon is running -> compact JSON with daemon_running:true, vms, pool, host, has_base_image:true
	psOut, err := captureStdout(t, func() error {
		return cmdPanelStatus(clientCfg, "", mkClient(), nil)
	})
	if err != nil {
		t.Fatalf("cmdPanelStatus online: %v", err)
	}
	var ps panelStatusPayload
	if err := json.Unmarshal([]byte(psOut), &ps); err != nil {
		t.Fatalf("decode panel-status: %v (%q)", err, psOut)
	}
	if !ps.DaemonRunning || !ps.HasBaseImage || ps.DefaultBaseImage != "base" || ps.Pool == nil || ps.Host == nil || ps.VMs == nil {
		t.Fatalf("unexpected panel-status payload: %+v", ps)
	}

	// 5. --full and --size s|m|l shortcuts + conflict checks
	var gotReq model.CreateVMRequest
	mockSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost && r.URL.Path == "/api/v1/vms" {
			_ = json.NewDecoder(r.Body).Decode(&gotReq)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(model.VM{Name: gotReq.Name, Mode: gotReq.Mode, Preset: gotReq.Preset, State: model.StateStopped})
			return
		}
		http.NotFound(w, r)
	}))
	defer mockSrv.Close()
	mockClient := api.NewClient(cfg, mockSrv.URL)

	if _, err := captureStdout(t, func() error {
		return cmdNew(mockClient, []string{"desk1", "--full", "--size", "l", "--no-start"})
	}); err != nil || gotReq.Mode != "full" || gotReq.Preset != "large" {
		t.Fatalf("cmdNew --full --size l: req=%+v err=%v", gotReq, err)
	}
	if err := cmdNew(mockClient, []string{"bad1", "--full", "--mode", "tiny"}); err == nil {
		t.Fatal("expected error for --full with --mode tiny")
	}
	if err := cmdNew(mockClient, []string{"bad2", "--size", "m", "--preset", "small"}); err == nil {
		t.Fatal("expected error for --size with --preset")
	}
	// A command that takes one name doesn't act on the first of several
	for _, run := range []func() error{
		func() error { return cmdNew(mockClient, []string{"extra1", "extra2", "--no-start"}) },
		func() error { return cmdRemove(mockClient, []string{"desk1", "desk2", "--force"}) },
		func() error { return cmdLifecycle(mockClient, "restart", []string{"desk1", "desk2"}) },
		func() error { return cmdImport(mockClient, []string{"vm.tar.gz", "desk2"}) },
	} {
		if err := run(); err == nil || !strings.HasPrefix(err.Error(), "usage: ") {
			t.Fatalf("expected a usage error for an extra argument, got %v", err)
		}
	}
	if err := cmdNew(mockClient, []string{"bad3", "--size", "xxl"}); err == nil {
		t.Fatal("expected error for invalid --size")
	}

	// 6. daemon doctor subcommand works
	docOut, err := captureStdout(t, func() error {
		return cmdDaemon(clientCfg, "", "", mkClient, []string{"doctor", "--json"})
	})
	if err != nil || !strings.Contains(docOut, `"name"`) {
		t.Fatalf("daemon doctor --json: out=%q err=%v", docOut, err)
	}
}

func TestRunRejectsMissingBaseImageAndWaitsForLocalSSH(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet && r.URL.Path == "/api/v1/images" {
			_ = json.NewEncoder(w).Encode([]model.Image{})
			return
		}
		http.NotFound(w, r)
	}))
	defer ts.Close()

	client := api.NewClient(config.Config{ListenAddr: ts.URL}, ts.URL)
	err := cmdRunWithContext(context.Background(), "", client, []string{"devbox"})
	if err == nil || !strings.Contains(err.Error(), "no base image installed") {
		t.Fatalf("expected missing base image error, got: %v", err)
	}

	// Verify waitForLocalSSHReady waits cleanly until guest emits SSH- banner
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port

	var ready atomic.Bool
	go func() {
		time.Sleep(150 * time.Millisecond)
		ready.Store(true)
	}()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			if ready.Load() {
				_, _ = conn.Write([]byte("SSH-2.0-OpenSSH_9.9\r\n"))
			}
			_ = conn.Close()
		}
	}()

	vm := &model.VM{Name: "devbox", State: model.StateRunning, SSHPort: port}
	if err := waitForLocalSSHReady(context.Background(), nil, vm); err != nil {
		t.Fatalf("waitForLocalSSHReady: %v", err)
	}

	// Verify waitForDaemonSocket returns true once socket appears
	sockPath := filepath.Join(t.TempDir(), "omamox.sock")
	go func() {
		time.Sleep(120 * time.Millisecond)
		if uln, uerr := net.Listen("unix", sockPath); uerr == nil {
			defer uln.Close()
			time.Sleep(400 * time.Millisecond)
		}
	}()
	if !waitForDaemonSocket(sockPath, 2*time.Second) {
		t.Fatal("expected waitForDaemonSocket to succeed once unix socket binds")
	}
}

func TestAutoStartLocalDaemonPolicyAndFlow(t *testing.T) {
	// Verify skip vs auto-start commands
	for _, skip := range []string{"daemon", "serve", "systemd", "panel-status", "stop", "shutdown", "version", "help", "unknown-cmd"} {
		if shouldAutoStartDaemon(skip, nil) {
			t.Fatalf("expected shouldAutoStartDaemon(%q) == false", skip)
		}
	}
	for _, want := range []string{"ls", "new", "run", "start", "image", "pool", "defaults", "open"} {
		if !shouldAutoStartDaemon(want, nil) {
			t.Fatalf("expected shouldAutoStartDaemon(%q) == true", want)
		}
		if shouldAutoStartDaemon(want, []string{"--help"}) {
			t.Fatalf("expected shouldAutoStartDaemon(%q, --help) == false", want)
		}
	}

	// Verify ensureLocalDaemonRunning runs systemctl enable --now when loaded and waits for socket
	tmp := t.TempDir()
	sockPath := filepath.Join(tmp, "omamoxd.sock")
	cfg := config.Config{DataDir: filepath.Join(tmp, "data"), RuntimeDir: tmp, SocketPath: sockPath}

	origRunner := runSystemctlUser
	origTimeout := daemonStartTimeout
	t.Cleanup(func() {
		runSystemctlUser = origRunner
		daemonStartTimeout = origTimeout
	})
	daemonStartTimeout = 2 * time.Second

	var calls [][]string
	var ulnMu sync.Mutex
	var uln net.Listener
	t.Cleanup(func() {
		ulnMu.Lock()
		defer ulnMu.Unlock()
		if uln != nil {
			_ = uln.Close()
		}
	})
	runSystemctlUser = func(args ...string) (string, string, error) {
		calls = append(calls, append([]string(nil), args...))
		if len(args) >= 4 && args[0] == "show" {
			return "loaded\n", "", nil
		}
		if len(args) >= 3 && args[0] == "enable" && args[1] == "--now" {
			go func() {
				time.Sleep(80 * time.Millisecond)
				if ln, err := net.Listen("unix", sockPath); err == nil {
					ulnMu.Lock()
					uln = ln
					ulnMu.Unlock()
				}
			}()
			return "", "", nil
		}
		return "", "", nil
	}

	if err := ensureLocalDaemonRunning(cfg); err != nil {
		t.Fatalf("ensureLocalDaemonRunning: %v", err)
	}
	if len(calls) != 2 || calls[0][0] != "show" || calls[1][0] != "enable" {
		t.Fatalf("unexpected systemctl calls: %+v", calls)
	}

	// Subsequent call returns immediately on socket check without calling systemctl again.
	if err := ensureLocalDaemonRunning(cfg); err != nil {
		t.Fatalf("ensureLocalDaemonRunning (already up): %v", err)
	}
	if len(calls) != 2 {
		t.Fatalf("expected no extra systemctl calls when socket ready, got %d", len(calls))
	}
}

func TestImageUpdateCheckPullAndPruneOld(t *testing.T) {
	var deleted []string
	var pulled atomic.Bool

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/images/updates", func(w http.ResponseWriter, r *http.Request) {
		info := model.ImageUpdateInfo{
			Available:     !pulled.Load(),
			CurrentName:   "omarchy-cloud-2026.12.27.558",
			LatestVersion: "2026.12.28.559",
			LatestName:    "omarchy-cloud-2026.12.28.559",
			SizeBytes:     2575237120,
			URL:           "https://nightly.omarchy.org/cloud-edge/2026.12.28.559/omarchy-cloud.qcow2",
		}
		if pulled.Load() {
			info.CurrentName = info.LatestName
		}
		_ = json.NewEncoder(w).Encode(info)
	})
	mux.HandleFunc("POST /api/v1/images/update", func(w http.ResponseWriter, _ *http.Request) {
		pulled.Store(true)
		now := time.Now().UTC()
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(&model.PullJob{
			ID:         "pull-upd1",
			Name:       "omarchy-cloud-2026.12.28.559",
			Status:     "done",
			BytesDone:  2575237120,
			BytesTotal: 2575237120,
			Percent:    100,
			StartedAt:  now,
			FinishedAt: &now,
		})
	})
	mux.HandleFunc("GET /api/v1/images", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode([]*model.Image{
			{Name: "omarchy-cloud-2026.12.26.550", Kind: model.ImageKindBase},
			{Name: "omarchy-cloud-2026.12.27.558", Kind: model.ImageKindBase},
			{Name: "omarchy-cloud-2026.12.28.559", Kind: model.ImageKindBase},
			{Name: "custom-template", Kind: model.ImageKindBase},
		})
	})
	mux.HandleFunc("GET /api/v1/vms", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode([]*model.VM{
			{Name: "tiny-1", Image: "omarchy-cloud-2026.12.27.558"},
		})
	})
	mux.HandleFunc("DELETE /api/v1/images/{name}", func(w http.ResponseWriter, r *http.Request) {
		deleted = append(deleted, r.PathValue("name"))
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	})

	ts := httptest.NewServer(mux)
	defer ts.Close()

	// 1. --check reports update available without pulling.
	out, err := captureStdout(t, func() error {
		return run([]string{"--addr", ts.URL, "image", "update", "--check"})
	})
	if err != nil {
		t.Fatalf("image update --check: %v", err)
	}
	if !strings.Contains(out, "Update available: omarchy-cloud-2026.12.27.558 -> omarchy-cloud-2026.12.28.559") {
		t.Fatalf("unexpected --check output: %q", out)
	}
	if pulled.Load() {
		t.Fatal("--check must not trigger a pull")
	}

	// 2. image update --prune-old pulls latest and prunes only unused superseded omarchy-cloud-* images.
	out, err = captureStdout(t, func() error {
		return run([]string{"--addr", ts.URL, "image", "update", "--prune-old"})
	})
	if err != nil {
		t.Fatalf("image update --prune-old: %v", err)
	}
	if !pulled.Load() || !strings.Contains(out, "omarchy-cloud-2026.12.28.559") {
		t.Fatalf("unexpected update output: %q", out)
	}
	if !reflect.DeepEqual(deleted, []string{"omarchy-cloud-2026.12.26.550"}) {
		t.Fatalf("expected only unused omarchy-cloud-2026.12.26.550 pruned (keeping in-use .558, latest .559, and custom-template), got %v", deleted)
	}
}
