package manager

import (
	"bufio"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"omamox/internal/config"
	"omamox/internal/model"
	"omamox/internal/qemu"
	"omamox/internal/sshkeys"
)

type mockGuestExecCall struct {
	SockPath string
	Path     string
	Args     []string
	Stdin    string
}

type mockMouseEvent struct {
	Type   string
	Axis   string
	Value  int
	Button string
	Down   bool
}

type mockEnv struct {
	mu                 sync.Mutex
	snapshots          map[string][]model.Snapshot
	liveQMP            map[string]net.Listener
	qmpStates          map[string]string
	qmpIgnorePowerdown map[string]bool
	qmpFailEject       bool
	qmpEjectedDevs     []string
	qmpSentKeys        [][]string
	qmpMouseEvents     [][]mockMouseEvent
	qmpScreendumpCalls int
	qmpScreendumpPPM   []byte
	qmpScreendumpErr   string
	alivePIDs          map[int]bool
	guestIPs           []string
	guestPingErr       error
	guestPingFn        func(sockPath string) error
	guestExecErr       error
	guestExecFn        func(sockPath, path string, args []string, stdin []byte) (int, string, string, error)
	guestExecCalls     []mockGuestExecCall
	guestFiles         map[string][]byte
	guestFileAppend    map[string]bool
	probeSSHFn         func(addr string, timeout time.Duration) bool
	guestShutdownFn        func(sockPath, mode string) error
	guestShutdownCalls     []string
	guestSetTimeCalls      int
	guestTSLogoutCalls     []string
	mintTailscaleKeyFn     func(clientID, clientSecret, tags string, ephemeral bool) (string, error)
	serveEnabled           bool
	serveURL               string
	serveStatusFn          func(listenAddr string) (bool, string)
	lastServeStatusAddr    string
	setServeCalls          []string
	availableDiskBytesFn   func(dir string) (uint64, error)
	convertSnapshotCalls   [][3]string
	readProcSampleFn       func(pid int) (qemu.ProcSample, error)
	hostTailscale          qemu.HostTailscaleStatus
	lastBoot           qemu.BootOptions
	nextPID            int
	gliffBin           string
	gliffInvoked       [][]string
	sshIncludeCalls    int
	gpuAccelAvailable  bool
}

func newTestManagerTB(tb testing.TB) (*Manager, *mockEnv) {
	tb.Helper()
	// Use a short temp prefix so Unix socket paths under run/vms/_pool-<16hex>/qmp.sock
	// stay well below Linux's 108-byte sun_path limit regardless of test function name length.
	root, err := os.MkdirTemp("", "omx-")
	if err != nil {
		tb.Fatalf("MkdirTemp: %v", err)
	}
	tb.Cleanup(func() { _ = os.RemoveAll(root) })
	cfg := config.Config{
		DataDir:    filepath.Join(root, "data"),
		RuntimeDir: filepath.Join(root, "run"),
		ListenAddr: "127.0.0.1:0",
		SocketPath: filepath.Join(root, "run", "omamoxd.sock"),
	}

	env := &mockEnv{
		snapshots:          make(map[string][]model.Snapshot),
		liveQMP:            make(map[string]net.Listener),
		qmpStates:          make(map[string]string),
		qmpIgnorePowerdown: make(map[string]bool),
		alivePIDs:          make(map[int]bool),
		guestFiles:         make(map[string][]byte),
		guestFileAppend:    make(map[string]bool),
		nextPID:            50000,
		gliffBin:           "/usr/bin/gliff",
	}

	ops := backendOps{
		detect: func() qemu.Capabilities {
			env.mu.Lock()
			gpuAvail := env.gpuAccelAvailable
			gliffBin := env.gliffBin
			env.mu.Unlock()
			return qemu.Capabilities{
				QEMUBinary:        "/usr/bin/qemu-system-x86_64",
				QEMUVersion:       "QEMU emulator version 9.1.0",
				DefaultMachine:    "pc-q35-9.1",
				QEMUImgBinary:     "/usr/bin/qemu-img",
				GliffBinary:       gliffBin,
				KVM:               true,
				GPUAccelAvailable: gpuAvail,
			}
		},
		detectHostTailscale: func() qemu.HostTailscaleStatus {
			env.mu.Lock()
			defer env.mu.Unlock()
			return env.hostTailscale
		},
		createBlankDisk: func(destPath string, sizeGB int) error {
			return os.WriteFile(destPath, []byte("mock-qcow2-blank"), 0o644)
		},
		createOverlayDisk: func(destPath, basePath, baseFormat string, sizeGB int) error {
			return os.WriteFile(destPath, []byte("mock-qcow2-overlay:"+basePath), 0o644)
		},
		resizeDisk: func(diskPath string, sizeGB int) error {
			return nil
		},
		convertToBase: func(srcPath, destPath string) error {
			return qemu.CopyFile(srcPath, destPath)
		},
		convertSnapshot: func(srcPath, snapName, destPath string) error {
			env.mu.Lock()
			env.convertSnapshotCalls = append(env.convertSnapshotCalls, [3]string{srcPath, snapName, destPath})
			env.mu.Unlock()
			return os.WriteFile(destPath, []byte("mock-qcow2-snap:"+snapName), 0o600)
		},
		inspectDisk: func(path string) (*qemu.DiskInfo, error) {
			st, err := os.Stat(path)
			if err != nil {
				return nil, err
			}
			return &qemu.DiskInfo{
				Format:      "qcow2",
				ActualSize:  st.Size(),
				VirtualSize: 30 * 1024 * 1024 * 1024,
			}, nil
		},
		listDiskSnapshots: func(diskPath string) ([]model.Snapshot, error) {
			env.mu.Lock()
			defer env.mu.Unlock()
			return append([]model.Snapshot(nil), env.snapshots[diskPath]...), nil
		},
		createOfflineSnapshot: func(diskPath, name string) error {
			env.mu.Lock()
			defer env.mu.Unlock()
			env.snapshots[diskPath] = append(env.snapshots[diskPath], model.Snapshot{
				Name:      name,
				ID:        "1",
				VMSize:    "0 B",
				HasRAM:    false,
				CreatedAt: time.Now().UTC(),
			})
			return nil
		},
		restoreOfflineSnapshot: func(diskPath, name string) error {
			env.mu.Lock()
			defer env.mu.Unlock()
			for _, s := range env.snapshots[diskPath] {
				if s.Name == name {
					return nil
				}
			}
			return errors.New("snapshot not found")
		},
		deleteOfflineSnapshot: func(diskPath, name string) error {
			env.mu.Lock()
			defer env.mu.Unlock()
			list := env.snapshots[diskPath]
			for i, s := range list {
				if s.Name == name {
					env.snapshots[diskPath] = append(list[:i], list[i+1:]...)
					return nil
				}
			}
			return errors.New("snapshot not found")
		},
		ensureOVMFVars: func(paths qemu.VMPaths, caps qemu.Capabilities, cacheDir string) error {
			return os.WriteFile(paths.OVMFVarsQCOW2, []byte("mock-ovmf-qcow2"), 0o644)
		},
		launchVM: func(vm *model.VM, paths qemu.VMPaths, boot qemu.BootOptions, caps qemu.Capabilities) (int, error) {
			env.mu.Lock()
			env.nextPID++
			pid := env.nextPID
			env.alivePIDs[pid] = true
			env.lastBoot = boot
			env.mu.Unlock()

			if err := os.MkdirAll(paths.RunDir, 0o700); err != nil {
				return 0, err
			}
			_ = os.Remove(paths.QMPSock)
			ln, err := net.Listen("unix", paths.QMPSock)
			if err != nil {
				return 0, err
			}
			env.mu.Lock()
			env.liveQMP[paths.QMPSock] = ln
			env.qmpStates[paths.QMPSock] = "running"
			env.mu.Unlock()

			go serveMockVMQMP(ln, env, pid, paths.Disk, paths.QMPSock)
			return pid, nil
		},
		processAlive: func(pid int, vmName string) bool {
			env.mu.Lock()
			defer env.mu.Unlock()
			return env.alivePIDs[pid]
		},
		readProcSample: func(pid int) (qemu.ProcSample, error) {
			env.mu.Lock()
			fn := env.readProcSampleFn
			env.mu.Unlock()
			if fn != nil {
				return fn(pid)
			}
			return qemu.ProcSample{}, errors.New("proc sample disabled in default mock")
		},
		killProcess: func(pid int, sig syscall.Signal) error {
			return nil
		},
		queryGuestIPs: func(sockPath string, timeout time.Duration) []string {
			env.mu.Lock()
			defer env.mu.Unlock()
			return append([]string(nil), env.guestIPs...)
		},
		guestPing: func(sockPath string, timeout time.Duration) error {
			env.mu.Lock()
			fn := env.guestPingFn
			err := env.guestPingErr
			env.mu.Unlock()
			if fn != nil {
				return fn(sockPath)
			}
			return err
		},
		guestFileRead: func(sockPath, path string, maxBytes int, timeout time.Duration) ([]byte, error) {
			env.mu.Lock()
			defer env.mu.Unlock()
			data, ok := env.guestFiles[path]
			if !ok {
				return nil, fmt.Errorf("qga guest-file-open (GenericError): file %q not found", path)
			}
			if maxBytes > 0 && len(data) > maxBytes {
				return nil, fmt.Errorf("guest file %q exceeds %d byte limit", path, maxBytes)
			}
			return append([]byte(nil), data...), nil
		},
		guestFileWrite: func(sockPath, path string, data []byte, appendMode bool, timeout time.Duration) (int, error) {
			env.mu.Lock()
			defer env.mu.Unlock()
			if appendMode {
				env.guestFiles[path] = append(env.guestFiles[path], data...)
			} else {
				env.guestFiles[path] = append([]byte(nil), data...)
			}
			env.guestFileAppend[path] = appendMode
			return len(data), nil
		},
		probeSSH: func(addr string, timeout time.Duration) bool {
			env.mu.Lock()
			fn := env.probeSSHFn
			env.mu.Unlock()
			if fn != nil {
				return fn(addr, timeout)
			}
			return probeSSHReady(addr, timeout)
		},
		guestExec: func(sockPath, path string, args []string, stdin []byte, timeout time.Duration) (int, string, string, error) {
			env.mu.Lock()
			env.guestExecCalls = append(env.guestExecCalls, mockGuestExecCall{
				SockPath: sockPath,
				Path:     path,
				Args:     append([]string(nil), args...),
				Stdin:    string(stdin),
			})
			fn := env.guestExecFn
			execErr := env.guestExecErr
			env.mu.Unlock()
			if fn != nil {
				return fn(sockPath, path, args, stdin)
			}
			if execErr != nil {
				return -1, "", "", execErr
			}
			return 0, "ok\n", "", nil
		},
		guestShutdown: func(sockPath, mode string, timeout time.Duration) error {
			env.mu.Lock()
			env.guestShutdownCalls = append(env.guestShutdownCalls, mode)
			fn := env.guestShutdownFn
			env.mu.Unlock()
			if fn != nil {
				return fn(sockPath, mode)
			}
			// Default in tests: fall back to mock QMP (which handles powerdown/reset)
			return errors.New("qga unavailable in default mock")
		},
		guestSetTime: func(sockPath string, timeout time.Duration) error {
			env.mu.Lock()
			env.guestSetTimeCalls++
			env.mu.Unlock()
			return nil
		},
		guestTailscaleLogout: func(sockPath string, timeout time.Duration) error {
			env.mu.Lock()
			env.guestTSLogoutCalls = append(env.guestTSLogoutCalls, sockPath)
			env.mu.Unlock()
			return nil
		},
		mintTailscaleKey: func(clientID, clientSecret, tags string, ephemeral bool) (string, error) {
			env.mu.Lock()
			fn := env.mintTailscaleKeyFn
			env.mu.Unlock()
			if fn != nil {
				return fn(clientID, clientSecret, tags, ephemeral)
			}
			return "tskey-auth-minted-ephemeral-1234", nil
		},
		tailscaleServeStatus: func(listenAddr string) (bool, string) {
			env.mu.Lock()
			env.lastServeStatusAddr = listenAddr
			fn := env.serveStatusFn
			en, u := env.serveEnabled, env.serveURL
			env.mu.Unlock()
			if fn != nil {
				return fn(listenAddr)
			}
			return en, u
		},
		setTailscaleServe: func(enable bool, targetURL string) (string, error) {
			env.mu.Lock()
			env.setServeCalls = append(env.setServeCalls, fmt.Sprintf("%v:%s", enable, targetURL))
			env.serveEnabled = enable
			if enable {
				env.serveURL = "https://host.tail32f559.ts.net/"
			} else {
				env.serveURL = ""
			}
			u := env.serveURL
			env.mu.Unlock()
			return u, nil
		},
		availableDiskBytes: func(dir string) (uint64, error) {
			env.mu.Lock()
			fn := env.availableDiskBytesFn
			env.mu.Unlock()
			if fn != nil {
				return fn(dir)
			}
			return statfsAvailableBytes(dir)
		},
		lookPathGliff: func() (string, error) {
			if env.gliffBin == "" {
				return "", errors.New("not found")
			}
			return env.gliffBin, nil
		},
		spawnGliff: func(bin string, args []string) error {
			env.mu.Lock()
			defer env.mu.Unlock()
			env.gliffInvoked = append(env.gliffInvoked, append([]string{bin}, args...))
			return nil
		},
		ensureSSHInclude: func(sshConfigPath string) error {
			env.mu.Lock()
			defer env.mu.Unlock()
			env.sshIncludeCalls++
			return nil
		},
		hostSSHKey: func() string { return "" },
	}

	m, err := newWithOps(cfg, ops)
	if err != nil {
		tb.Fatalf("newWithOps: %v", err)
	}
	tb.Cleanup(func() {
		_ = m.Close()
		env.mu.Lock()
		for _, ln := range env.liveQMP {
			_ = ln.Close()
		}
		env.mu.Unlock()
	})
	return m, env
}

func newTestManager(t *testing.T) (*Manager, *mockEnv) {
	return newTestManagerTB(t)
}

func serveMockVMQMP(ln net.Listener, env *mockEnv, pid int, diskPath, qmpSock string) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		// One client at a time, like QEMU
		func(c net.Conn) {
			defer c.Close()
			_, _ = c.Write([]byte(`{"QMP":{"version":{"qemu":{"major":9,"minor":1,"micro":0}},"capabilities":[]}}` + "\n"))
			rd := bufio.NewReader(c)
			for {
				line, err := rd.ReadBytes('\n')
				if err != nil {
					return
				}
				var req struct {
					Execute   string         `json:"execute"`
					Arguments map[string]any `json:"arguments"`
				}
				if err := json.Unmarshal(line, &req); err != nil {
					return
				}

				switch req.Execute {
				case "qmp_capabilities":
					_, _ = c.Write([]byte(`{"return":{}}` + "\n"))
				case "query-status":
					env.mu.Lock()
					st := env.qmpStates[qmpSock]
					if st == "" {
						st = "running"
					}
					env.mu.Unlock()
					_, _ = c.Write([]byte(`{"return":{"running":` + boolJSON(st == "running") + `,"status":"` + st + `"}}` + "\n"))
				case "stop":
					env.mu.Lock()
					env.qmpStates[qmpSock] = "paused"
					env.mu.Unlock()
					_, _ = c.Write([]byte(`{"return":{}}` + "\n"))
				case "cont":
					env.mu.Lock()
					env.qmpStates[qmpSock] = "running"
					env.mu.Unlock()
					_, _ = c.Write([]byte(`{"return":{}}` + "\n"))
				case "blockdev-open-tray":
					env.mu.Lock()
					fail := env.qmpFailEject
					env.mu.Unlock()
					if fail {
						_, _ = c.Write([]byte(`{"error":{"class":"DeviceNotFound","desc":"device not found"}}` + "\n"))
					} else {
						_, _ = c.Write([]byte(`{"return":{}}` + "\n"))
					}
				case "blockdev-remove-medium":
					env.mu.Lock()
					fail := env.qmpFailEject
					if !fail {
						if id, ok := req.Arguments["id"].(string); ok {
							env.qmpEjectedDevs = append(env.qmpEjectedDevs, id)
						}
					}
					env.mu.Unlock()
					if fail {
						_, _ = c.Write([]byte(`{"error":{"class":"DeviceNotFound","desc":"device not found"}}` + "\n"))
					} else {
						_, _ = c.Write([]byte(`{"return":{}}` + "\n"))
					}
				case "screendump":
					filename, _ := req.Arguments["filename"].(string)
					env.mu.Lock()
					env.qmpScreendumpCalls++
					ppm := env.qmpScreendumpPPM
					dumpErr := env.qmpScreendumpErr
					env.mu.Unlock()
					if dumpErr != "" {
						_, _ = c.Write([]byte(`{"error":{"class":"GenericError","desc":"` + dumpErr + `"}}` + "\n"))
					} else {
						if len(ppm) == 0 {
							ppm = defaultMockPPM()
						}
						if err := os.WriteFile(filename, ppm, 0o600); err != nil {
							_, _ = c.Write([]byte(`{"error":{"class":"GenericError","desc":"write failed"}}` + "\n"))
						} else {
							_, _ = c.Write([]byte(`{"return":{}}` + "\n"))
						}
					}
				case "send-key":
					var chord []string
					if rawKeys, ok := req.Arguments["keys"].([]any); ok {
						for _, item := range rawKeys {
							if m, ok := item.(map[string]any); ok {
								if data, ok := m["data"].(string); ok {
									chord = append(chord, data)
								}
							}
						}
					}
					env.mu.Lock()
					env.qmpSentKeys = append(env.qmpSentKeys, chord)
					env.mu.Unlock()
					_, _ = c.Write([]byte(`{"return":{}}` + "\n"))
				case "input-send-event":
					var batch []mockMouseEvent
					if rawEvs, ok := req.Arguments["events"].([]any); ok {
						for _, item := range rawEvs {
							m, ok := item.(map[string]any)
							if !ok {
								continue
							}
							ev := mockMouseEvent{Type: fmt.Sprint(m["type"])}
							if data, ok := m["data"].(map[string]any); ok {
								if axis, ok := data["axis"].(string); ok {
									ev.Axis = axis
								}
								if val, ok := data["value"].(float64); ok {
									ev.Value = int(val)
								}
								if btn, ok := data["button"].(string); ok {
									ev.Button = btn
								}
								if down, ok := data["down"].(bool); ok {
									ev.Down = down
								}
							}
							batch = append(batch, ev)
						}
					}
					env.mu.Lock()
					env.qmpMouseEvents = append(env.qmpMouseEvents, batch)
					env.mu.Unlock()
					_, _ = c.Write([]byte(`{"return":{}}` + "\n"))
				case "system_powerdown":
					env.mu.Lock()
					ignore := env.qmpIgnorePowerdown[qmpSock]
					if !ignore {
						env.alivePIDs[pid] = false
					}
					env.mu.Unlock()
					_, _ = c.Write([]byte(`{"return":{}}` + "\n"))
					if !ignore {
						_ = ln.Close()
						return
					}
				case "quit":
					env.mu.Lock()
					env.alivePIDs[pid] = false
					env.mu.Unlock()
					_, _ = c.Write([]byte(`{"return":{}}` + "\n"))
					_ = ln.Close()
					return
				case "human-monitor-command":
					hmp, _ := req.Arguments["command-line"].(string)
					parts := strings.Fields(hmp)
					if len(parts) == 2 {
						op, snap := parts[0], parts[1]
						env.mu.Lock()
						switch op {
						case "savevm":
							env.snapshots[diskPath] = append(env.snapshots[diskPath], model.Snapshot{
								Name:      snap,
								ID:        "live-1",
								VMSize:    "128.0 MiB",
								HasRAM:    true,
								CreatedAt: time.Now().UTC(),
							})
						case "delvm":
							list := env.snapshots[diskPath]
							for i, s := range list {
								if s.Name == snap {
									env.snapshots[diskPath] = append(list[:i], list[i+1:]...)
									break
								}
							}
						}
						env.mu.Unlock()
					}
					_, _ = c.Write([]byte(`{"return":""}` + "\n"))
				default:
					_, _ = c.Write([]byte(`{"return":{}}` + "\n"))
				}
			}
		}(conn)
	}
}

func boolJSON(v bool) string {
	if v {
		return "true"
	}
	return "false"
}

func TestManagerDefaultsTinyVsFullPasswordlessAndSSHKeyInjection(t *testing.T) {
	m, _ := newTestManager(t)

	// Managed SSH key auto-generated on startup
	keyInfo := m.SSHKeyInfo()
	if !strings.HasPrefix(keyInfo.PublicKey, "ssh-ed25519 ") || !strings.HasPrefix(keyInfo.Fingerprint, "SHA256:") {
		t.Fatalf("unexpected SSHKeyInfo: %+v", keyInfo)
	}
	if len(m.Presets()) != 4 {
		t.Fatalf("expected 4 presets, got %d", len(m.Presets()))
	}
	if !strings.Contains(m.PrepScript(), "omamox-firstboot") {
		t.Fatalf("unexpected PrepScript")
	}

	// Subscribe to events
	evCh, unsub := m.Subscribe()
	defer unsub()

	// 1. Default CreateVM -> Tiny mode, username "omarchy", passwordless login ON, password not persisted
	vmTiny, err := m.CreateVM(model.CreateVMRequest{
		Name:         "tiny-dev",
		Password:     "super-secret-pass",
		SSHPublicKey: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIextra user@laptop",
	})
	if err != nil {
		t.Fatalf("CreateVM tiny: %v", err)
	}
	if vmTiny.Mode != model.ModeTiny || !vmTiny.TinyMode {
		t.Fatalf("expected default tiny mode, got mode=%q tiny=%v", vmTiny.Mode, vmTiny.TinyMode)
	}
	if vmTiny.Username != "omarchy" {
		t.Fatalf("expected default username omarchy, got %q", vmTiny.Username)
	}
	if !vmTiny.PasswordlessLogin {
		t.Fatalf("expected PasswordlessLogin=true by default")
	}
	if !vmTiny.PasswordSet {
		t.Fatalf("expected PasswordSet=true")
	}
	if vmTiny.SSHPort < config.SSHPortRangeStart || vmTiny.SSHPort > config.SSHPortRangeEnd {
		t.Fatalf("unexpected allocated SSHPort: %d", vmTiny.SSHPort)
	}

	// Confirm plaintext password is NEVER persisted in state.json
	stateBytes, err := os.ReadFile(m.Config().StatePath())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(stateBytes), "super-secret-pass") {
		t.Fatalf("plaintext password leaked into state.json!")
	}

	// Confirm seed.iso contains managed SSH key, extra SSH key, Tiny mode, and autologin
	seedBytes, err := os.ReadFile(m.VMPaths("tiny-dev").SeedISO)
	if err != nil {
		t.Fatalf("read seed.iso: %v", err)
	}
	seedText := string(seedBytes)
	for _, want := range []string{
		keyInfo.PublicKey,
		"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIextra user@laptop",
		"VM_TINY=true",
		"VM_AUTOLOGIN=true",
		"super-secret-pass",
	} {
		if !strings.Contains(seedText, want) {
			t.Fatalf("tiny-dev seed.iso missing %q", want)
		}
	}

	// Confirm ssh_config has Host omamox-tiny-dev
	sshCfgBytes, err := os.ReadFile(keyInfo.SSHConfigPath)
	if err != nil {
		t.Fatalf("read ssh_config: %v", err)
	}
	if !strings.Contains(string(sshCfgBytes), "Host omamox-tiny-dev") {
		t.Fatalf("ssh_config missing omamox-tiny-dev:\n%s", string(sshCfgBytes))
	}

	// Verify event delivered
	select {
	case ev := <-evCh:
		if ev.Type != "vm.updated" || ev.VM != "tiny-dev" {
			t.Fatalf("unexpected event: %+v", ev)
		}
	case <-time.After(time.Second):
		t.Fatalf("timed out waiting for vm.updated event")
	}

	// 2. Full Omarchy VM with PasswordlessLogin explicitly disabled
	pwlessFalse := false
	vmFull, err := m.CreateVM(model.CreateVMRequest{
		Name:              "full-desktop",
		Mode:              model.ModeFull,
		Preset:            "medium",
		Username:          "dhh",
		PasswordlessLogin: &pwlessFalse,
	})
	if err != nil {
		t.Fatalf("CreateVM full: %v", err)
	}
	if vmFull.Mode != model.ModeFull || vmFull.TinyMode {
		t.Fatalf("expected full mode, got mode=%q tiny=%v", vmFull.Mode, vmFull.TinyMode)
	}
	if vmFull.VCPUs != 4 || vmFull.MemoryMB != 4096 || vmFull.PasswordlessLogin {
		t.Fatalf("unexpected full VM fields: %+v", vmFull)
	}
	fullSeed, err := os.ReadFile(m.VMPaths("full-desktop").SeedISO)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(fullSeed), "VM_TINY=false") ||
		!strings.Contains(string(fullSeed), `rm -f "$USER_HOME/.local/state/omarchy/tiny"`) ||
		!strings.Contains(string(fullSeed), "VM_AUTOLOGIN=false") ||
		!strings.Contains(string(fullSeed), keyInfo.PublicKey) {
		t.Fatalf("full-desktop seed.iso missing expected full-mode/key settings")
	}

	// 3. UpdateVM switching full -> tiny regenerates seed.iso
	modeTiny := model.ModeTiny
	updated, err := m.UpdateVM("full-desktop", model.UpdateVMRequest{Mode: &modeTiny})
	if err != nil {
		t.Fatalf("UpdateVM mode: %v", err)
	}
	if updated.Mode != model.ModeTiny || !updated.TinyMode {
		t.Fatalf("expected updated tiny mode, got %+v", updated)
	}
	fullSeedAfter, _ := os.ReadFile(m.VMPaths("full-desktop").SeedISO)
	if !strings.Contains(string(fullSeedAfter), "VM_TINY=true") {
		t.Fatalf("expected regenerated seed.iso to have VM_TINY=true")
	}
}

func TestManagerLifecycleSnapshotsGliffCloneSealImages(t *testing.T) {
	m, env := newTestManager(t)

	// Import a local base image
	srcImg := filepath.Join(t.TempDir(), "omarchy-base.qcow2")
	if err := os.WriteFile(srcImg, []byte("fake-base-qcow2"), 0o644); err != nil {
		t.Fatal(err)
	}
	img, err := m.ImportImage(model.ImportImageRequest{
		Name:        "base",
		SourcePath:  srcImg,
		Description: "Omarchy golden image",
		TinyReady:   true,
		Copy:        true,
	})
	if err != nil {
		t.Fatalf("ImportImage: %v", err)
	}
	if img.Kind != model.ImageKindBase || img.Format != "qcow2" || len(m.ListImages()) != 1 {
		t.Fatalf("unexpected imported image: %+v", img)
	}

	// Create VM backed by base image
	vm, err := m.CreateVM(model.CreateVMRequest{
		Name:  "workstation",
		Image: "base",
	})
	if err != nil {
		t.Fatalf("CreateVM: %v", err)
	}

	// Offline snapshot while stopped
	snapOff, err := m.CreateSnapshot(vm.Name, "clean-install")
	if err != nil {
		t.Fatalf("CreateSnapshot offline: %v", err)
	}
	if snapOff.HasRAM {
		t.Fatalf("expected offline snapshot HasRAM=false")
	}
	if err := m.RestoreSnapshot(vm.Name, "clean-install"); err != nil {
		t.Fatalf("RestoreSnapshot offline: %v", err)
	}

	// Gliff launch rejected while stopped
	if _, err := m.LaunchGliff(vm.Name, false); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict launching Gliff on stopped VM, got %v", err)
	}

	// Start VM
	vm, err = m.StartVM(vm.Name)
	if err != nil {
		t.Fatalf("StartVM: %v", err)
	}
	if vm.State != model.StateRunning || vm.PID == 0 {
		t.Fatalf("expected running VM, got %+v", vm)
	}

	// Live QMP snapshot while running
	snapLive, err := m.CreateSnapshot(vm.Name, "live-state")
	if err != nil {
		t.Fatalf("CreateSnapshot live: %v", err)
	}
	if !snapLive.HasRAM {
		t.Fatalf("expected live snapshot HasRAM=true")
	}
	snaps, err := m.ListSnapshots(vm.Name)
	if err != nil || len(snaps) != 2 {
		t.Fatalf("expected 2 snapshots, got %+v %v", snaps, err)
	}
	if err := m.RestoreSnapshot(vm.Name, "live-state"); err != nil {
		t.Fatalf("RestoreSnapshot live: %v", err)
	}
	if err := m.DeleteSnapshot(vm.Name, "live-state"); err != nil {
		t.Fatalf("DeleteSnapshot live: %v", err)
	}

	// GliffInfo + LaunchGliff (standard and headless)
	gInfo, err := m.GliffInfo(vm.Name)
	if err != nil {
		t.Fatalf("GliffInfo: %v", err)
	}
	if !gInfo.GliffAvailable || gInfo.SSHAlias != "omamox-workstation" || gInfo.Command != "gliff omamox-workstation" || gInfo.HeadlessCommand != "gliff --headless omamox-workstation" {
		t.Fatalf("unexpected GliffInfo: %+v", gInfo)
	}

	launched, err := m.LaunchGliff(vm.Name, true)
	if err != nil {
		t.Fatalf("LaunchGliff headless: %v", err)
	}
	if !launched.Launched {
		t.Fatalf("expected Launched=true")
	}
	env.mu.Lock()
	gotInvoked := append([][]string(nil), env.gliffInvoked...)
	gotInclude := env.sshIncludeCalls
	env.mu.Unlock()
	if len(gotInvoked) != 1 || strings.Join(gotInvoked[0], " ") != "/usr/bin/gliff --headless omamox-workstation" {
		t.Fatalf("unexpected gliff invocation: %v", gotInvoked)
	}
	// DataDir is under os.TempDir(), so maybeEnsureUserSSHInclude must NOT mutate ~/.ssh/config
	if gotInclude != 0 {
		t.Fatalf("expected LaunchGliff under TempDir to skip ~/.ssh/config include, got %d calls", gotInclude)
	}

	// Pause -> Resume -> Restart -> Stop
	if vm, err = m.PauseVM(vm.Name); err != nil || vm.State != model.StatePaused {
		t.Fatalf("PauseVM failed: %+v %v", vm, err)
	}
	if vm, err = m.ResumeVM(vm.Name); err != nil || vm.State != model.StateRunning {
		t.Fatalf("ResumeVM failed: %+v %v", vm, err)
	}
	if vm, err = m.RestartVM(vm.Name); err != nil || vm.State != model.StateRunning {
		t.Fatalf("RestartVM failed: %+v %v", vm, err)
	}
	if vm, err = m.StopVM(vm.Name, false); err != nil || vm.State != model.StateStopped {
		t.Fatalf("StopVM failed: %+v %v", vm, err)
	}

	// CloneVM
	cloned, err := m.CloneVM(vm.Name, model.CloneVMRequest{TargetName: "workstation-copy"})
	if err != nil {
		t.Fatalf("CloneVM: %v", err)
	}
	if cloned.Name != "workstation-copy" || cloned.SSHPort == vm.SSHPort {
		t.Fatalf("unexpected cloned VM: %+v", cloned)
	}

	// SealVM
	sealed, err := m.SealVM(vm.Name, model.SealVMRequest{
		ImageName:   "sealed-base",
		Description: "Sealed from workstation",
		TinyReady:   true,
	})
	if err != nil {
		t.Fatalf("SealVM: %v", err)
	}
	if sealed.Name != "sealed-base" || sealed.Kind != model.ImageKindBase {
		t.Fatalf("unexpected sealed image: %+v", sealed)
	}

	// Base image cannot be deleted while VMs reference it
	if err := m.DeleteImage("base"); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict deleting in-use base image, got %v", err)
	}

	// Delete both VMs, then DeleteImage succeeds
	if err := m.DeleteVM("workstation"); err != nil {
		t.Fatalf("DeleteVM workstation: %v", err)
	}
	if err := m.DeleteVM("workstation-copy"); err != nil {
		t.Fatalf("DeleteVM workstation-copy: %v", err)
	}
	if err := m.DeleteImage("base"); err != nil {
		t.Fatalf("DeleteImage base after VMs deleted: %v", err)
	}

	// HostInfo & Doctor smoke check
	hi := m.HostInfo()
	if hi.TotalVMs != 0 || hi.TotalImages != 1 {
		t.Fatalf("unexpected HostInfo counts: %+v", hi)
	}
	doc := m.Doctor()
	if len(doc) < 5 {
		t.Fatalf("expected doctor checks, got %+v", doc)
	}
}

func TestManagerSecurityHardeningBridgeAutoStartAndValidation(t *testing.T) {
	m, _ := newTestManager(t)

	// 1. Validation rejects injection payloads in CreateVM
	badReqs := []model.CreateVMRequest{
		{Name: "bad-user", Username: "-root"},
		{Name: "bad-bridge", NetworkMode: "bridge", BridgeName: "br0,id=evil"},
		{Name: "bad-share-tag", Shares: []model.ShareMount{{Tag: "a;id", HostPath: "/tmp"}}},
		{Name: "bad-share-rel", Shares: []model.ShareMount{{Tag: "work", HostPath: "relative/path"}}},
		{Name: "bad-share-comma", Shares: []model.ShareMount{{Tag: "work", HostPath: "/tmp/a,b"}}},
		{Name: "bad-pf-proto", PortForwards: []model.PortForward{{Protocol: "icmp", HostPort: 8080, GuestPort: 80}}},
		{Name: "bad-pf-ip", PortForwards: []model.PortForward{{Protocol: "tcp", HostIP: "127.0.0.1,foo", HostPort: 8080, GuestPort: 80}}},
		{Name: "bad-pf-port", PortForwards: []model.PortForward{{Protocol: "tcp", HostPort: 70000, GuestPort: 80}}},
	}
	for _, req := range badReqs {
		if _, err := m.CreateVM(req); !errors.Is(err, ErrInvalid) {
			t.Fatalf("CreateVM(%q) expected ErrInvalid, got %v", req.Name, err)
		}
	}

	// 2. Bridge VM without GuestIPs must NOT appear in ssh_config and must error in GliffInfo
	bridgeVM, err := m.CreateVM(model.CreateVMRequest{
		Name:        "bridge-box",
		NetworkMode: "bridge",
		BridgeName:  "omamox0",
		PortForwards: []model.PortForward{
			{Protocol: "tcp", HostIP: "127.0.0.1", HostPort: 8080, GuestPort: 80},
		},
	})
	if err != nil {
		t.Fatalf("CreateVM bridge: %v", err)
	}
	sshCfg, err := os.ReadFile(m.SSHKeyInfo().SSHConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(sshCfg), "Host omamox-bridge-box") {
		t.Fatalf("bridge VM without GuestIPs must be omitted from ssh_config:\n%s", string(sshCfg))
	}
	if _, err := m.GliffInfo(bridgeVM.Name); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict from GliffInfo for bridge VM without GuestIPs, got %v", err)
	}

	// Check strict permissions on VM dir (0700) and seed.iso (0600)
	paths := m.VMPaths(bridgeVM.Name)
	if st, err := os.Stat(paths.DataDir); err != nil || st.Mode().Perm() != 0o700 {
		t.Fatalf("expected VM DataDir mode 0700, got %v %v", st, err)
	}
	if st, err := os.Stat(paths.SeedISO); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("expected seed.iso mode 0600, got %v %v", st, err)
	}

	// 3. UpdateVM also rejects unsafe Shares and PortForwards
	if _, err := m.UpdateVM(bridgeVM.Name, model.UpdateVMRequest{
		Shares: []model.ShareMount{{Tag: "ok", HostPath: "/tmp/a,b"}},
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("UpdateVM expected ErrInvalid on comma host_path, got %v", err)
	}

	// 4. CloneVM clears PortForwards to avoid host port bind conflicts
	cloned, err := m.CloneVM(bridgeVM.Name, model.CloneVMRequest{TargetName: "bridge-clone"})
	if err != nil {
		t.Fatalf("CloneVM: %v", err)
	}
	if len(cloned.PortForwards) != 0 {
		t.Fatalf("expected CloneVM to clear PortForwards, got %+v", cloned.PortForwards)
	}

	// 5. Base image virtual size check: reject explicit DiskGB smaller than base virtual size (30G)
	srcBase := filepath.Join(t.TempDir(), "bigbase.qcow2")
	if err := os.WriteFile(srcBase, []byte("fake"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := m.ImportImage(model.ImportImageRequest{Name: "bigbase", SourcePath: srcBase, Copy: true}); err != nil {
		t.Fatalf("ImportImage: %v", err)
	}
	if _, err := m.CreateVM(model.CreateVMRequest{Name: "too-small", Image: "bigbase", DiskGB: 10}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid when DiskGB < base VirtualSize, got %v", err)
	}
	// Preset nano (20G) without explicit DiskGB clamps cleanly up to base VirtualSize (30G)
	clampedVM, err := m.CreateVM(model.CreateVMRequest{Name: "clamped", Image: "bigbase", Preset: "nano"})
	if err != nil {
		t.Fatalf("CreateVM clamped: %v", err)
	}
	if clampedVM.DiskGB != 30 {
		t.Fatalf("expected DiskGB clamped to 30, got %d", clampedVM.DiskGB)
	}

	// 6. DeleteImage protects attached ISO
	srcISO := filepath.Join(t.TempDir(), "omarchy.iso")
	if err := os.WriteFile(srcISO, []byte("fake-iso"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := m.ImportImage(model.ImportImageRequest{Name: "installer", SourcePath: srcISO, Copy: true}); err != nil {
		t.Fatalf("ImportImage iso: %v", err)
	}
	if _, err := m.CreateVM(model.CreateVMRequest{Name: "iso-vm", ISO: "installer"}); err != nil {
		t.Fatalf("CreateVM iso-vm: %v", err)
	}
	if err := m.DeleteImage("installer"); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict deleting ISO attached to VM, got %v", err)
	}

	// 7. StartAutoStartVMs starts AutoStart=true VMs asynchronously
	autoVM, err := m.CreateVM(model.CreateVMRequest{Name: "auto-vm", AutoStart: true})
	if err != nil {
		t.Fatalf("CreateVM auto-vm: %v", err)
	}
	if autoVM.State != model.StateStopped {
		t.Fatalf("expected stopped initially")
	}
	m.StartAutoStartVMs()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		v, err := m.GetVM("auto-vm")
		if err == nil && v.State == model.StateRunning {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	vAuto, _ := m.GetVM("auto-vm")
	vNonAuto, _ := m.GetVM("iso-vm")
	if vAuto.State != model.StateRunning {
		t.Fatalf("expected auto-vm to be running after StartAutoStartVMs, got %s", vAuto.State)
	}
	if vNonAuto.State != model.StateStopped {
		t.Fatalf("expected non-autostart iso-vm to stay stopped, got %s", vNonAuto.State)
	}

	// Stopping an auto-start VM and restarting the daemon within the same boot must not re-boot it.
	if _, err := m.StopVM("auto-vm", true); err != nil {
		t.Fatalf("StopVM auto-vm: %v", err)
	}
	m.StartAutoStartVMs()
	time.Sleep(100 * time.Millisecond)
	vAutoAfterRestart, _ := m.GetVM("auto-vm")
	if vAutoAfterRestart.State != model.StateStopped {
		t.Fatalf("expected stopped auto-vm to remain stopped across daemon restart, got %s", vAutoAfterRestart.State)
	}
}

func TestManagerFastBootDirectKernelWarmSnapshotAndFastReconcile(t *testing.T) {
	m, env := newTestManager(t)

	tmp := t.TempDir()
	baseFile := filepath.Join(tmp, "fast.qcow2")
	kernelFile := filepath.Join(tmp, "vmlinuz")
	initrdFile := filepath.Join(tmp, "initramfs.img")
	for _, f := range []string{baseFile, kernelFile, initrdFile} {
		if err := os.WriteFile(f, []byte("data"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	img, err := m.ImportImage(model.ImportImageRequest{
		Name:       "fast-base",
		SourcePath: baseFile,
		KernelPath: kernelFile,
		InitrdPath: initrdFile,
		KernelArgs: "root=/dev/vda2 rw",
		TinyReady:  true,
		Copy:       true,
	})
	if err != nil {
		t.Fatalf("ImportImage fast-base: %v", err)
	}
	if img.KernelPath != kernelFile || img.InitrdPath != initrdFile {
		t.Fatalf("expected direct-kernel fields persisted: %+v", img)
	}

	// Create bridge VM with direct-kernel base image; pre-copies OVMF_VARS in parallel
	vm, err := m.CreateVM(model.CreateVMRequest{
		Name:        "fast-tiny",
		Image:       "fast-base",
		NetworkMode: "bridge",
		BridgeName:  "omamox0",
	})
	if err != nil {
		t.Fatalf("CreateVM fast-tiny: %v", err)
	}
	if _, err := os.Stat(m.VMPaths(vm.Name).OVMFVarsQCOW2); err != nil {
		t.Fatalf("expected OVMF_VARS.qcow2 pre-copied during CreateVM: %v", err)
	}

	// Simulate QGA reporting a bridge IP right after launch
	env.mu.Lock()
	env.guestIPs = []string{"192.168.122.77"}
	env.mu.Unlock()

	if _, err := m.StartVM(vm.Name); err != nil {
		t.Fatalf("StartVM fast-tiny: %v", err)
	}

	env.mu.Lock()
	boot := env.lastBoot
	env.mu.Unlock()
	if boot.KernelPath != kernelFile || boot.InitrdPath != initrdFile || boot.CacheDir != m.Config().CacheDir() {
		t.Fatalf("unexpected BootOptions passed to launchVM: %+v", boot)
	}

	// Fast post-start reconciliation should pick up bridge IP within < 1s (faster than 3s background tick)
	deadline := time.Now().Add(1200 * time.Millisecond)
	var discovered bool
	for time.Now().Before(deadline) {
		sshCfg, _ := os.ReadFile(m.SSHKeyInfo().SSHConfigPath)
		if strings.Contains(string(sshCfg), "HostName 192.168.122.77") {
			discovered = true
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !discovered {
		t.Fatalf("expected fast post-start reconciliation to discover bridge IP and sync ssh_config within 1.2s")
	}
}

func TestManagerTailscaleConfigKeySecurityProvisioningAndReconcile(t *testing.T) {
	t.Setenv("OMAMOX_TAILSCALE_AUTHKEY", "")
	m, env := newTestManager(t)
	env.mu.Lock()
	env.hostTailscale = qemu.HostTailscaleStatus{
		Binary:    "/usr/bin/tailscale",
		Connected: true,
		Tailnet:   "tail32f559.ts.net",
		IP:        "100.89.97.110",
	}
	env.mu.Unlock()

	// 1. Initial status: unconfigured, host connected, TailscaleSSH default true
	st := m.TailscaleStatus()
	if st.Configured || st.EnvOverride || !st.TailscaleSSH || !st.HostConnected || st.HostTailnet != "tail32f559.ts.net" {
		t.Fatalf("unexpected initial TailscaleStatus: %+v", st)
	}

	// Explicit Tailscale=true without any auth key must fail fast with ErrInvalid
	tsTrue := true
	if _, err := m.CreateVM(model.CreateVMRequest{Name: "no-key-vm", Tailscale: &tsTrue}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid when Tailscale=true without auth key, got %v", err)
	}

	// Reject invalid tags and whitespace in auth key
	if _, err := m.SetTailscaleConfig(model.UpdateTailscaleRequest{AuthKey: "tskey-auth-k1234567890", DefaultTags: "badtag"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for invalid tags, got %v", err)
	}
	if _, err := m.SetTailscaleConfig(model.UpdateTailscaleRequest{AuthKey: "tskey-auth-bad key\n"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for auth key with whitespace, got %v", err)
	}

	// 2. Save reusable auth key -> 0600 file, masked hint, never full key
	secretKey := "tskey-auth-k987654CNTRL-supersecret9999"
	st, err := m.SetTailscaleConfig(model.UpdateTailscaleRequest{
		AuthKey:     secretKey,
		DefaultTags: "tag:omarchy,tag:dev",
	})
	if err != nil {
		t.Fatalf("SetTailscaleConfig: %v", err)
	}
	if !st.Configured || st.KeyHint != "tskey-auth-...9999" || st.DefaultTags != "tag:omarchy,tag:dev" || !st.TailscaleSSH {
		t.Fatalf("unexpected saved TailscaleStatus: %+v", st)
	}
	if strings.Contains(st.KeyHint, "supersecret") {
		t.Fatalf("secret leaked in KeyHint: %q", st.KeyHint)
	}
	if fi, err := os.Stat(m.Config().TailscaleKeyPath()); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("expected tailscale.key mode 0600, got %v %v", fi, err)
	}

	// 3. CreateVM with req.Tailscale == nil auto-enables Tailscale, injects key into 0600 seed.iso, NEVER into state.json
	vmAuto, err := m.CreateVM(model.CreateVMRequest{Name: "ts-auto"})
	if err != nil {
		t.Fatalf("CreateVM ts-auto: %v", err)
	}
	if !vmAuto.Tailscale || !vmAuto.TailscaleSSH || vmAuto.TailscaleTags != "tag:omarchy,tag:dev" {
		t.Fatalf("expected auto-enabled tailscale on VM, got %+v", vmAuto)
	}
	stateRaw, err := os.ReadFile(m.Config().StatePath())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(stateRaw), secretKey) {
		t.Fatalf("Tailscale auth key leaked into state.json!")
	}
	seedRaw, err := os.ReadFile(m.VMPaths("ts-auto").SeedISO)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"VM_TS_ENABLE=true",
		"VM_TS_AUTHKEY='" + secretKey + "'",
		"VM_TS_SSH=true",
		"VM_TS_TAGS='tag:omarchy,tag:dev'",
	} {
		if !strings.Contains(string(seedRaw), want) {
			t.Fatalf("ts-auto seed.iso missing %q", want)
		}
	}

	// 4. Explicit Tailscale=false opts out and does NOT embed auth key
	tsFalse := false
	vmOptOut, err := m.CreateVM(model.CreateVMRequest{Name: "ts-off", Tailscale: &tsFalse})
	if err != nil {
		t.Fatalf("CreateVM ts-off: %v", err)
	}
	if vmOptOut.Tailscale {
		t.Fatalf("expected Tailscale=false when opted out")
	}
	seedOff, err := os.ReadFile(m.VMPaths("ts-off").SeedISO)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(seedOff), secretKey) || !strings.Contains(string(seedOff), "VM_TS_ENABLE=false") {
		t.Fatalf("ts-off seed.iso should not contain auth key")
	}

	// 5. Start VM & reconcile QGA guest IPs including 100.64.0.0/10 -> populates TailscaleIP, TailscaleDNS, GliffInfo.TailscaleCommand
	env.mu.Lock()
	env.guestIPs = []string{"10.0.2.15", "100.100.42.7"}
	env.mu.Unlock()

	if _, err := m.StartVM("ts-auto"); err != nil {
		t.Fatalf("StartVM ts-auto: %v", err)
	}
	vmLive, err := m.GetVM("ts-auto")
	if err != nil {
		t.Fatal(err)
	}
	if vmLive.TailscaleIP != "100.100.42.7" || vmLive.TailscaleDNS != "ts-auto.tail32f559.ts.net" {
		t.Fatalf("expected reconciled Tailscale IP & DNS, got ip=%q dns=%q", vmLive.TailscaleIP, vmLive.TailscaleDNS)
	}
	gInfo, err := m.GliffInfo("ts-auto")
	if err != nil {
		t.Fatalf("GliffInfo ts-auto: %v", err)
	}
	if gInfo.TailscaleCommand != "gliff omarchy@ts-auto.tail32f559.ts.net" {
		t.Fatalf("unexpected GliffInfo.TailscaleCommand: %q", gInfo.TailscaleCommand)
	}

	// Stopping VM clears runtime TailscaleIP / TailscaleDNS
	stopped, err := m.StopVM("ts-auto", true)
	if err != nil {
		t.Fatalf("StopVM ts-auto: %v", err)
	}
	if stopped.TailscaleIP != "" || stopped.TailscaleDNS != "" {
		t.Fatalf("expected stopped VM to clear TailscaleIP/DNS, got ip=%q dns=%q", stopped.TailscaleIP, stopped.TailscaleDNS)
	}

	// 6. Env override takes precedence, and ClearTailscaleKey removes saved key file
	t.Setenv("OMAMOX_TAILSCALE_AUTHKEY", "tskey-auth-envoverride-1234")
	stEnv := m.TailscaleStatus()
	if !stEnv.Configured || !stEnv.EnvOverride || stEnv.KeyHint != "tskey-auth-...1234" {
		t.Fatalf("unexpected env override TailscaleStatus: %+v", stEnv)
	}
	t.Setenv("OMAMOX_TAILSCALE_AUTHKEY", "")

	if err := m.ClearTailscaleKey(); err != nil {
		t.Fatalf("ClearTailscaleKey: %v", err)
	}
	stCleared := m.TailscaleStatus()
	if stCleared.Configured || stCleared.KeyHint != "" {
		t.Fatalf("expected cleared key status, got %+v", stCleared)
	}
}

func TestManagerStandbyPoolWarmClaimFallbackAndDrain(t *testing.T) {
	t.Setenv("OMAMOX_TAILSCALE_AUTHKEY", "")
	m, env := newTestManager(t)
	// Exercise pool wakeups without a periodic reconciliation competing for the standby lock.
	m.poolSyncInterval = time.Hour

	// Import a base image
	baseSrc := filepath.Join(t.TempDir(), "omarchy-base.qcow2")
	if err := os.WriteFile(baseSrc, []byte("mock-base-disk"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := m.ImportImage(model.ImportImageRequest{
		Name:       "base",
		SourcePath: baseSrc,
		TinyReady:  true,
		Copy:       true,
	}); err != nil {
		t.Fatalf("ImportImage: %v", err)
	}

	// Validation checks on SetPoolConfig
	badTarget := 6
	if _, err := m.SetPoolConfig(model.UpdatePoolRequest{Target: &badTarget}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for target=6, got %v", err)
	}
	badMode := "invalid"
	if _, err := m.SetPoolConfig(model.UpdatePoolRequest{Mode: &badMode}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for invalid mode, got %v", err)
	}
	badImg := "no-such-img"
	if _, err := m.SetPoolConfig(model.UpdatePoolRequest{Image: &badImg}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for missing image, got %v", err)
	}

	// Start pool manager and set target=1 (tiny, small, base)
	m.StartPoolManager()
	target1 := 1
	imgName := "base"
	modeTiny := model.ModeTiny
	presetSmall := "small"
	if _, err := m.SetPoolConfig(model.UpdatePoolRequest{
		Target: &target1,
		Image:  &imgName,
		Mode:   &modeTiny,
		Preset: &presetSmall,
	}); err != nil {
		t.Fatalf("SetPoolConfig: %v", err)
	}

	// Verify pool.json persisted
	if _, err := os.Stat(m.Config().PoolConfigPath()); err != nil {
		t.Fatalf("expected pool.json to be persisted: %v", err)
	}

	// Wait deterministically for 1 ready paused standby
	waitPoolReady := func(wantReady int, avoidName string) model.PoolStatus {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			st := m.PoolStatus()
			if st.Ready == wantReady && len(st.Standbys) == wantReady {
				if avoidName == "" || st.Standbys[0].Name != avoidName {
					return st
				}
			}
			time.Sleep(15 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for pool ready=%d (avoid=%q), got %+v", wantReady, avoidName, m.PoolStatus())
		return model.PoolStatus{}
	}

	st := waitPoolReady(1, "")
	standbyName := st.Standbys[0].Name
	if !strings.HasPrefix(standbyName, "_pool-") || len(standbyName) != len("_pool-")+16 || st.Standbys[0].State != model.StatePaused || !st.Standbys[0].Ready {
		t.Fatalf("unexpected standby info (expected _pool-<16hex>): %+v", st.Standbys[0])
	}

	// Standbys must be hidden from ListVMs, HostInfo, and ssh_config
	if vms := m.ListVMs(); len(vms) != 0 {
		t.Fatalf("expected ListVMs to hide standbys, got %+v", vms)
	}
	if hi := m.HostInfo(); hi.TotalVMs != 0 || hi.RunningVMs != 0 {
		t.Fatalf("expected HostInfo to exclude standbys, got total=%d running=%d", hi.TotalVMs, hi.RunningVMs)
	}
	sshCfg, _ := os.ReadFile(m.SSHKeyInfo().SSHConfigPath)
	if strings.Contains(string(sshCfg), "_pool-") {
		t.Fatalf("ssh_config must never contain _pool-* entries:\n%s", string(sshCfg))
	}

	// Requesting a custom username different from standby's "omarchy" must fall back to cold boot
	customUserVM, err := m.CreateVM(model.CreateVMRequest{
		Name:     "custom-user-cold",
		Image:    "base",
		Mode:     model.ModeTiny,
		Preset:   "small",
		Username: "alice",
		StartNow: true,
	})
	if err != nil {
		t.Fatalf("CreateVM custom username cold fallback: %v", err)
	}
	if customUserVM.ClaimedFromPool {
		t.Fatalf("expected custom username request to fall back to cold boot, not claim standby")
	}
	_ = m.DeleteVM("custom-user-cold")

	// Clear readiness guest-exec calls before measuring warm claim calls
	env.mu.Lock()
	env.guestExecCalls = nil
	env.guestSetTimeCalls = 0
	env.mu.Unlock()

	// Claim warm standby via CreateVM(StartNow: true) with matching username
	claimed, err := m.CreateVM(model.CreateVMRequest{
		Name:     "fast-dev",
		Image:    "base",
		Mode:     model.ModeTiny,
		Preset:   "small",
		Password: "claim-password",
		StartNow: true,
		Notes:    "warm claim test",
	})
	if err != nil {
		t.Fatalf("CreateVM warm claim: %v", err)
	}
	if !claimed.ClaimedFromPool || claimed.PoolStandby || claimed.PoolReady {
		t.Fatalf("unexpected claim flags: %+v", claimed)
	}
	if claimed.State != model.StateRunning || claimed.RuntimeName != standbyName || claimed.EffectiveRuntimeName() != standbyName {
		t.Fatalf("expected running claimed VM preserving RuntimeName=%q, got state=%s runtime=%q", standbyName, claimed.State, claimed.RuntimeName)
	}

	// VMPaths("fast-dev") must resolve to RuntimeName (_pool-*)
	claimedPaths := m.VMPaths("fast-dev")
	if !strings.HasSuffix(claimedPaths.DataDir, standbyName) || !strings.HasSuffix(claimedPaths.RunDir, standbyName) {
		t.Fatalf("VMPaths(fast-dev) did not resolve to RuntimeName %q: %+v", standbyName, claimedPaths)
	}

	// Verify 0600 seed.iso regenerated with new hostname and secrets scrubbed after live claim
	if fi, err := os.Stat(claimedPaths.SeedISO); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("expected regenerated seed.iso mode 0600, got %v %v", fi, err)
	}
	seedRaw, _ := os.ReadFile(claimedPaths.SeedISO)
	if !strings.Contains(string(seedRaw), "VM_HOST='fast-dev'") || !strings.Contains(string(seedRaw), "VM_USER='omarchy'") {
		t.Fatalf("regenerated seed.iso missing claimed identity")
	}
	if strings.Contains(string(seedRaw), "claim-password") {
		t.Fatalf("expected secrets scrubbed from seed.iso after successful warm claim")
	}

	// Wait for the replacement standby so its readiness probe is in the shared call log.
	refilled := waitPoolReady(1, standbyName)
	replacementName := refilled.Standbys[0].Name

	// Verify guest-set-time and guest-exec ran with OMAMOX_FORCE_PROVISION=1 and full script
	env.mu.Lock()
	var calls []mockGuestExecCall
	for _, call := range env.guestExecCalls {
		if call.SockPath == claimedPaths.QGASock {
			calls = append(calls, call)
		}
	}
	setTimeCalls := env.guestSetTimeCalls
	env.mu.Unlock()
	if setTimeCalls < 1 {
		t.Fatalf("expected GuestSetTime to be called on warm claim, got %d", setTimeCalls)
	}
	if len(calls) != 1 {
		t.Fatalf("expected 1 guest-exec call on the claimed VM, got %d", len(calls))
	}
	if calls[0].Path != "/bin/bash" ||
		len(calls[0].Args) != 2 || calls[0].Args[1] != "OMAMOX_FORCE_PROVISION=1 bash -s" ||
		!strings.Contains(calls[0].Stdin, "VM_HOST='fast-dev'") ||
		!strings.Contains(calls[0].Stdin, "VM_USER='omarchy'") ||
		!strings.Contains(calls[0].Stdin, "VM_PASS='claim-password'") {
		t.Fatalf("unexpected guest-exec call: %+v", calls[0])
	}

	// Verify ssh_config now exposes omamox-fast-dev (and still no _pool-)
	sshCfg, _ = os.ReadFile(m.SSHKeyInfo().SSHConfigPath)
	if !strings.Contains(string(sshCfg), "Host omamox-fast-dev") || strings.Contains(string(sshCfg), "_pool-") {
		t.Fatalf("unexpected ssh_config after claim:\n%s", string(sshCfg))
	}

	// Non-matching CreateVM (e.g. ModeFull or Shares or StartNow=false) must fall back to cold creation
	coldFull, err := m.CreateVM(model.CreateVMRequest{
		Name:     "cold-full",
		Image:    "base",
		Mode:     model.ModeFull,
		Preset:   "small",
		StartNow: true,
	})
	if err != nil {
		t.Fatalf("CreateVM cold fallback: %v", err)
	}
	if coldFull.ClaimedFromPool || coldFull.RuntimeName != "" {
		t.Fatalf("expected non-matching request to fall back to cold boot, got %+v", coldFull)
	}
	// Standby replacement should remain untouched
	if cur := m.PoolStatus(); cur.Ready != 1 || cur.Standbys[0].Name != replacementName {
		t.Fatalf("non-matching CreateVM should not consume standby: %+v", cur)
	}

	// DeleteVM on claimed VM must clean up its RuntimeName (_pool-*) directories
	if err := m.DeleteVM("fast-dev"); err != nil {
		t.Fatalf("DeleteVM fast-dev: %v", err)
	}
	if _, err := os.Stat(claimedPaths.DataDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected DeleteVM to remove claimed VM DataDir %s, got err=%v", claimedPaths.DataDir, err)
	}
	if _, err := os.Stat(claimedPaths.RunDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected DeleteVM to remove claimed VM RunDir %s, got err=%v", claimedPaths.RunDir, err)
	}

	// DrainPool stops & deletes replacement standby and sets target=0
	replPaths := qemu.ResolveVMPaths(m.Config().VMDir(replacementName), m.Config().VMRunDir(replacementName))
	drained, err := m.DrainPool()
	if err != nil {
		t.Fatalf("DrainPool: %v", err)
	}
	if drained.Target != 0 || drained.Ready != 0 || drained.Warming != 0 || len(drained.Standbys) != 0 {
		t.Fatalf("unexpected drained pool status: %+v", drained)
	}
	if _, err := os.Stat(replPaths.DataDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected DrainPool to remove standby dir %s, got err=%v", replPaths.DataDir, err)
	}
}

func TestManagerListSnapshotsMergesUEFIOVMFVarsRAMState(t *testing.T) {
	m, env := newTestManager(t)

	vm, err := m.CreateVM(model.CreateVMRequest{Name: "uefi-box"})
	if err != nil {
		t.Fatalf("CreateVM: %v", err)
	}
	paths := m.VMPaths(vm.Name)
	now := time.Now().UTC()

	// Simulate QEMU UEFI savevm storing RAM state in OVMF_VARS.qcow2 while disk.qcow2 reports 0 B
	env.mu.Lock()
	env.snapshots[paths.Disk] = []model.Snapshot{
		{Name: "cold-disk", ID: "1", VMSize: "0 B", HasRAM: false, CreatedAt: now},
		{Name: "warm-uefi", ID: "2", VMSize: "0 B", HasRAM: false, CreatedAt: now},
	}
	env.snapshots[paths.OVMFVarsQCOW2] = []model.Snapshot{
		{Name: "warm-uefi", ID: "2", VMSize: "768.0 MiB", HasRAM: true, CreatedAt: now},
	}
	env.mu.Unlock()

	snaps, err := m.ListSnapshots(vm.Name)
	if err != nil {
		t.Fatalf("ListSnapshots: %v", err)
	}
	if len(snaps) != 2 {
		t.Fatalf("expected 2 snapshots, got %+v", snaps)
	}
	if snaps[0].Name != "cold-disk" || snaps[0].HasRAM || snaps[0].VMSize != "0 B" {
		t.Fatalf("expected cold-disk to stay disk-only, got %+v", snaps[0])
	}
	if snaps[1].Name != "warm-uefi" || !snaps[1].HasRAM || snaps[1].VMSize != "768.0 MiB" {
		t.Fatalf("expected warm-uefi to report merged RAM state from OVMF_VARS.qcow2, got %+v", snaps[1])
	}
}

func TestManagerAuthorizedSSHKeysPersistenceDedupAndInjection(t *testing.T) {
	t.Setenv("OMAMOX_TAILSCALE_AUTHKEY", "")
	m, env := newTestManager(t)

	// Generate deterministic test Ed25519 keys
	genKey := func(comment string) (string, string) {
		t.Helper()
		pub, _, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		return sshkeys.MarshalAuthorizedKey(pub, comment), sshkeys.FingerprintFromPublicKey(pub)
	}
	hostKeyLine, _ := genKey("host@omarchy")
	key1Line, key1FP := genKey("alice@macbook")
	key2Line, key2FP := genKey("bob@workstation")
	key3Line, _ := genKey("")
	perVMKeyLine, _ := genKey("oneoff@ci")

	m.ops.hostSSHKey = func() string { return hostKeyLine + "\n" }

	// 1. Initial SSHKeyInfo includes empty authorized_keys slice and HostSSHKey
	info := m.SSHKeyInfo()
	if info.AuthorizedKeys == nil || len(info.AuthorizedKeys) != 0 {
		t.Fatalf("expected non-nil empty AuthorizedKeys, got %#v", info.AuthorizedKeys)
	}
	if info.HostSSHKey != hostKeyLine {
		t.Fatalf("expected HostSSHKey=%q, got %q", hostKeyLine, info.HostSSHKey)
	}

	// 2. Reject invalid inputs cleanly
	for _, bad := range []model.AddSSHKeyRequest{
		{PublicKey: ""},
		{PublicKey: "# only a comment\n   \n"},
		{PublicKey: `command="id" ` + key1Line},
		{PublicKey: "ssh-ed25519 not-valid-base64!!!"},
		{Label: "bad\nlabel", PublicKey: key1Line},
	} {
		if _, err := m.AddAuthorizedSSHKeys(bad); !errors.Is(err, ErrInvalid) {
			t.Fatalf("AddAuthorizedSSHKeys(%+v) expected ErrInvalid, got %v", bad, err)
		}
	}

	// 3. Add single key with explicit label -> persisted 0600
	added1, err := m.AddAuthorizedSSHKeys(model.AddSSHKeyRequest{
		Label:     "MacBook Pro",
		PublicKey: key1Line,
	})
	if err != nil || len(added1) != 1 || added1[0].Label != "MacBook Pro" || added1[0].Fingerprint != key1FP || added1[0].KeyType != "ssh-ed25519" {
		t.Fatalf("unexpected added1: %+v err=%v", added1, err)
	}
	if fi, err := os.Stat(m.Config().AuthorizedKeysPath()); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("expected authorized_keys.json mode 0600, got %v %v", fi, err)
	}

	// 4. Add multi-line batch with comments, blanks, duplicate of key1, key2 (comment fallback), key3 (no comment fallback)
	batch := "# Header comment\n\n" + key1Line + "\n" + key2Line + "\n" + key2Line + "\n" + key3Line + "\n"
	addedBatch, err := m.AddAuthorizedSSHKeys(model.AddSSHKeyRequest{PublicKey: batch})
	if err != nil {
		t.Fatalf("AddAuthorizedSSHKeys batch: %v", err)
	}
	if len(addedBatch) != 2 {
		t.Fatalf("expected 2 new keys after dedup, got %+v", addedBatch)
	}
	if addedBatch[0].Label != "bob@workstation" || addedBatch[0].Fingerprint != key2FP {
		t.Fatalf("expected comment fallback label bob@workstation, got %+v", addedBatch[0])
	}
	if addedBatch[1].Label == "" || !strings.HasPrefix(addedBatch[1].Label, "ed25519-") {
		t.Fatalf("expected generated fallback label for commentless key, got %+v", addedBatch[1])
	}

	// Re-adding existing key returns empty slice without error
	addedDup, err := m.AddAuthorizedSSHKeys(model.AddSSHKeyRequest{PublicKey: key1Line})
	if err != nil || len(addedDup) != 0 {
		t.Fatalf("expected 0 added on duplicate, got %+v err=%v", addedDup, err)
	}

	// 5. Verify persistence reloads cleanly in a new Manager instance
	reloaded, err := newWithOps(m.Config(), m.ops)
	if err != nil {
		t.Fatalf("reload manager: %v", err)
	}
	defer reloaded.Close()
	if got := reloaded.ListAuthorizedSSHKeys(); len(got) != 3 {
		t.Fatalf("expected 3 reloaded keys, got %+v", got)
	}

	// 6. CreateVM injects managed key + all saved authorized keys + host key + per-VM extra key into seed.iso
	vm, err := m.CreateVM(model.CreateVMRequest{
		Name:         "keys-vm",
		SSHPublicKey: perVMKeyLine,
	})
	if err != nil {
		t.Fatalf("CreateVM keys-vm: %v", err)
	}
	seedRaw, err := os.ReadFile(m.VMPaths(vm.Name).SeedISO)
	if err != nil {
		t.Fatalf("read seed.iso: %v", err)
	}
	seedText := string(seedRaw)
	for _, want := range []string{info.PublicKey, key1Line, key2Line, key3Line, hostKeyLine, perVMKeyLine} {
		if !strings.Contains(seedText, want) {
			t.Fatalf("keys-vm seed.iso missing key %q", want)
		}
	}

	// 7. Warm standby pool claim injects saved authorized keys added even AFTER standby warmed
	baseSrc := filepath.Join(t.TempDir(), "base.qcow2")
	if err := os.WriteFile(baseSrc, []byte("mock-base"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := m.ImportImage(model.ImportImageRequest{Name: "base", SourcePath: baseSrc, TinyReady: true, Copy: true}); err != nil {
		t.Fatalf("ImportImage: %v", err)
	}
	// Let SetPoolConfig wake the manager without a timer racing the warm claim.
	m.poolSyncInterval = time.Hour
	m.StartPoolManager()
	t1 := 1
	imgBase := "base"
	modeTiny := model.ModeTiny
	presetSmall := "small"
	if _, err := m.SetPoolConfig(model.UpdatePoolRequest{Target: &t1, Image: &imgBase, Mode: &modeTiny, Preset: &presetSmall}); err != nil {
		t.Fatalf("SetPoolConfig: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if st := m.PoolStatus(); st.Ready == 1 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if m.PoolStatus().Ready != 1 {
		t.Fatalf("standby did not become ready: %+v", m.PoolStatus())
	}

	lateKeyLine, _ := genKey("late@ipad")
	if _, err := m.AddAuthorizedSSHKeys(model.AddSSHKeyRequest{Label: "iPad", PublicKey: lateKeyLine}); err != nil {
		t.Fatalf("AddAuthorizedSSHKeys late: %v", err)
	}

	// Clear readiness probe calls before claiming
	env.mu.Lock()
	env.guestExecCalls = nil
	env.mu.Unlock()

	claimed, err := m.CreateVM(model.CreateVMRequest{
		Name:     "warm-keys-vm",
		Image:    "base",
		Mode:     model.ModeTiny,
		Preset:   "small",
		StartNow: true,
	})
	if err != nil || !claimed.ClaimedFromPool {
		t.Fatalf("expected warm standby claim, got vm=%+v err=%v", claimed, err)
	}
	claimedSeed, _ := os.ReadFile(m.VMPaths(claimed.Name).SeedISO)
	if !strings.Contains(string(claimedSeed), lateKeyLine) || !strings.Contains(string(claimedSeed), key1Line) {
		t.Fatalf("claimed VM regenerated seed.iso missing saved authorized keys")
	}
	env.mu.Lock()
	calls := append([]mockGuestExecCall(nil), env.guestExecCalls...)
	env.mu.Unlock()
	if len(calls) == 0 || !strings.Contains(calls[0].Stdin, lateKeyLine) || !strings.Contains(calls[0].Stdin, key1Line) {
		t.Fatalf("warm claim guest-exec script missing saved authorized keys")
	}
	_, _ = m.DrainPool()

	// 8. Delete by label and by ID, plus ErrNotFound on missing key
	if err := m.DeleteAuthorizedSSHKey("MacBook Pro"); err != nil {
		t.Fatalf("DeleteAuthorizedSSHKey by label: %v", err)
	}
	if err := m.DeleteAuthorizedSSHKey(addedBatch[0].ID); err != nil {
		t.Fatalf("DeleteAuthorizedSSHKey by ID: %v", err)
	}
	if err := m.DeleteAuthorizedSSHKey("does-not-exist"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound deleting missing key, got %v", err)
	}
	if remaining := m.ListAuthorizedSSHKeys(); len(remaining) != 2 {
		t.Fatalf("expected 2 remaining keys, got %+v", remaining)
	}
}

func BenchmarkCreateVM(b *testing.B) {
	m, _ := newTestManagerTB(b)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		name := fmt.Sprintf("bench-%d", i)
		if _, err := m.CreateVM(model.CreateVMRequest{
			Name:     name,
			Mode:     model.ModeTiny,
			Preset:   "small",
			Password: "bench-password",
		}); err != nil {
			b.Fatal(err)
		}
		if err := m.DeleteVM(name); err != nil {
			b.Fatal(err)
		}
	}
}
