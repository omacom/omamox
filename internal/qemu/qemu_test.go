package qemu

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"omamox/internal/config"
	"omamox/internal/model"
)

func startMockQMPServer(t *testing.T) (string, func() []string, func()) {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "qmp.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}

	var mu sync.Mutex
	var cmds []string
	state := "running"

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				_, _ = c.Write([]byte(`{"QMP":{"version":{"qemu":{"major":9,"minor":0,"micro":0}},"capabilities":[]}}` + "\n"))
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
					mu.Lock()
					cmds = append(cmds, req.Execute)
					curState := state
					switch req.Execute {
					case "stop":
						state = "paused"
					case "cont":
						state = "running"
					}
					mu.Unlock()

					switch req.Execute {
					case "qmp_capabilities":
						_, _ = c.Write([]byte(`{"return":{}}` + "\n"))
					case "query-status":
						// Send an async event first to ensure QMPClient skips events cleanly
						_, _ = c.Write([]byte(`{"event":"RTC_CHANGE","data":{"offset":0}}` + "\n"))
						resp := `{"return":{"running":true,"status":"` + curState + `"}}` + "\n"
						_, _ = c.Write([]byte(resp))
					case "human-monitor-command":
						hmp, _ := req.Arguments["command-line"].(string)
						if strings.Contains(hmp, "missing") {
							_, _ = c.Write([]byte(`{"return":"Could not find snapshot 'missing'\n"}` + "\n"))
						} else if strings.Contains(hmp, "rawpflash") {
							_, _ = c.Write([]byte(`{"return":"Device 'pflash1' is writable but does not support snapshots\n"}` + "\n"))
						} else {
							_, _ = c.Write([]byte(`{"return":""}` + "\n"))
						}
					default:
						_, _ = c.Write([]byte(`{"return":{}}` + "\n"))
					}
				}
			}(conn)
		}
	}()

	getCmds := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), cmds...)
	}
	return sock, getCmds, func() { _ = ln.Close() }
}

func TestQMPClientLifecycleAndSnapshots(t *testing.T) {
	sock, getCmds, cleanup := startMockQMPServer(t)
	defer cleanup()

	c, err := DialQMP(sock, 2*time.Second)
	if err != nil {
		t.Fatalf("DialQMP: %v", err)
	}
	defer c.Close()

	st, err := c.Status()
	if err != nil || st != "running" {
		t.Fatalf("Status: %q %v", st, err)
	}
	if err := c.Pause(); err != nil {
		t.Fatalf("Pause: %v", err)
	}
	if st, err := c.Status(); err != nil || st != "paused" {
		t.Fatalf("expected paused after Pause, got %q %v", st, err)
	}
	if err := c.Resume(); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if err := c.SaveVM("snap1"); err != nil {
		t.Fatalf("SaveVM: %v", err)
	}
	if err := c.SaveVM("rawpflash"); err == nil || !strings.Contains(err.Error(), "pflash1") {
		t.Fatalf("expected SaveVM to treat non-empty HMP warning as error, got %v", err)
	}
	if err := c.LoadVM("snap1"); err != nil {
		t.Fatalf("LoadVM: %v", err)
	}
	if err := c.LoadVM("missing"); err == nil {
		t.Fatalf("expected error loading missing snapshot")
	}
	if err := c.DelVM("snap1"); err != nil {
		t.Fatalf("DelVM: %v", err)
	}
	if err := c.SystemReset(); err != nil {
		t.Fatalf("SystemReset: %v", err)
	}
	if err := c.SystemPowerdown(); err != nil {
		t.Fatalf("SystemPowerdown: %v", err)
	}
	if err := c.Quit(); err != nil {
		t.Fatalf("Quit: %v", err)
	}

	cmds := getCmds()
	if len(cmds) < 9 {
		t.Fatalf("expected recorded QMP commands, got %v", cmds)
	}
}

func TestQMPMouseInputEvents(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "qmp-mouse.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	defer ln.Close()

	type recordedEvent struct {
		Type   string
		Axis   string
		Value  int
		Button string
		Down   bool
	}
	var (
		mu      sync.Mutex
		batches [][]recordedEvent
	)

	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = conn.Write([]byte(`{"QMP":{"version":{"qemu":{"major":9,"minor":0,"micro":0}},"capabilities":[]}}` + "\n"))
		rd := bufio.NewReader(conn)
		for {
			line, err := rd.ReadBytes('\n')
			if err != nil {
				return
			}
			var req struct {
				Execute   string          `json:"execute"`
				Arguments json.RawMessage `json:"arguments"`
			}
			if err := json.Unmarshal(line, &req); err != nil {
				return
			}
			if req.Execute == "input-send-event" {
				var args struct {
					Events []struct {
						Type string         `json:"type"`
						Data map[string]any `json:"data"`
					} `json:"events"`
				}
				_ = json.Unmarshal(req.Arguments, &args)
				var batch []recordedEvent
				for _, ev := range args.Events {
					rec := recordedEvent{Type: ev.Type}
					if axis, ok := ev.Data["axis"].(string); ok {
						rec.Axis = axis
					}
					if val, ok := ev.Data["value"].(float64); ok {
						rec.Value = int(val)
					}
					if btn, ok := ev.Data["button"].(string); ok {
						rec.Button = btn
					}
					if down, ok := ev.Data["down"].(bool); ok {
						rec.Down = down
					}
					batch = append(batch, rec)
				}
				mu.Lock()
				batches = append(batches, batch)
				mu.Unlock()
			}
			_, _ = conn.Write([]byte(`{"return":{}}` + "\n"))
		}
	}()

	c, err := DialQMP(sock, 2*time.Second)
	if err != nil {
		t.Fatalf("DialQMP: %v", err)
	}
	defer c.Close()

	// Empty events rejected
	if err := c.SendMouseEvent(nil); err == nil {
		t.Fatalf("expected error for empty SendMouseEvent")
	}
	// Invalid button rejected
	if err := c.MouseButton("bogus", true); err == nil {
		t.Fatalf("expected error for invalid mouse button")
	}

	// Move with out-of-range coordinates clamps cleanly to 0..32767
	if err := c.MouseMove(-10, 99999); err != nil {
		t.Fatalf("MouseMove clamp: %v", err)
	}
	if err := c.MouseMove(16384, 8192); err != nil {
		t.Fatalf("MouseMove mid: %v", err)
	}
	for _, btn := range []string{"left", "middle", "right", "wheel-up", "wheel-down"} {
		if err := c.MouseButton(btn, true); err != nil {
			t.Fatalf("MouseButton %s down: %v", btn, err)
		}
		if err := c.MouseButton(btn, false); err != nil {
			t.Fatalf("MouseButton %s up: %v", btn, err)
		}
	}

	mu.Lock()
	defer mu.Unlock()
	if len(batches) != 12 {
		t.Fatalf("expected 12 input-send-event calls, got %d", len(batches))
	}
	if len(batches[0]) != 2 || batches[0][0].Axis != "x" || batches[0][0].Value != 0 || batches[0][1].Axis != "y" || batches[0][1].Value != MouseAbsMax {
		t.Fatalf("expected clamped move (0, 32767), got %+v", batches[0])
	}
	if len(batches[1]) != 2 || batches[1][0].Value != 16384 || batches[1][1].Value != 8192 {
		t.Fatalf("unexpected move (16384, 8192): %+v", batches[1])
	}
	if batches[2][0].Type != "btn" || batches[2][0].Button != "left" || !batches[2][0].Down {
		t.Fatalf("unexpected left down event: %+v", batches[2])
	}
	if batches[11][0].Type != "btn" || batches[11][0].Button != "wheel-down" || batches[11][0].Down {
		t.Fatalf("unexpected wheel-down up event: %+v", batches[11])
	}
}

func TestGuestFileReadAndWrite(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "qga-file.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	var (
		mu          sync.Mutex
		files       = map[string][]byte{"/etc/test.txt": []byte("hello world from guest!")}
		openModes   []string
		closedCount int
		writeChunks int
	)

	go func() {
		type openHandle struct {
			path   string
			mode   string
			offset int
		}
		var nextHandle int64 = 100
		handles := map[int64]*openHandle{}

		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				rd := bufio.NewReader(c)
				for {
					line, err := rd.ReadBytes('\n')
					if err != nil {
						return
					}
					trimmed := strings.TrimLeft(string(line), "\xff")
					var req struct {
						Execute   string          `json:"execute"`
						Arguments json.RawMessage `json:"arguments"`
					}
					if err := json.Unmarshal([]byte(trimmed), &req); err != nil {
						return
					}
					switch req.Execute {
					case "guest-sync-delimited":
						var a struct {
							ID int64 `json:"id"`
						}
						_ = json.Unmarshal(req.Arguments, &a)
						reply, _ := json.Marshal(map[string]int64{"return": a.ID})
						_, _ = c.Write(append([]byte{0xff}, append(reply, '\n')...))
					case "guest-file-open":
						var a struct {
							Path string `json:"path"`
							Mode string `json:"mode"`
						}
						_ = json.Unmarshal(req.Arguments, &a)
						mu.Lock()
						openModes = append(openModes, a.Mode)
						if a.Mode == "r" {
							if _, ok := files[a.Path]; !ok {
								mu.Unlock()
								_, _ = c.Write([]byte(`{"error":{"class":"GenericError","desc":"file not found"}}` + "\n"))
								continue
							}
						} else if a.Mode == "w" {
							files[a.Path] = nil
						}
						nextHandle++
						h := nextHandle
						handles[h] = &openHandle{path: a.Path, mode: a.Mode}
						mu.Unlock()
						reply, _ := json.Marshal(map[string]int64{"return": h})
						_, _ = c.Write(append(reply, '\n'))
					case "guest-file-read":
						var a struct {
							Handle int64 `json:"handle"`
							Count  int   `json:"count"`
						}
						_ = json.Unmarshal(req.Arguments, &a)
						mu.Lock()
						oh := handles[a.Handle]
						data := files[oh.path]
						rem := data[oh.offset:]
						n := min(len(rem), a.Count)
						// Force short reads for the small fixture. The large file
						// already spans multiple requests at the normal chunk size.
						if len(data) <= a.Count {
							n = min(n, 10)
						}
						chunk := rem[:n]
						oh.offset += n
						eof := oh.offset >= len(data)
						mu.Unlock()
						reply, _ := json.Marshal(map[string]any{
							"return": map[string]any{
								"count":   n,
								"buf-b64": base64.StdEncoding.EncodeToString(chunk),
								"eof":     eof,
							},
						})
						_, _ = c.Write(append(reply, '\n'))
					case "guest-file-write":
						var a struct {
							Handle int64  `json:"handle"`
							BufB64 string `json:"buf-b64"`
						}
						_ = json.Unmarshal(req.Arguments, &a)
						decoded, _ := base64.StdEncoding.DecodeString(a.BufB64)
						mu.Lock()
						oh := handles[a.Handle]
						files[oh.path] = append(files[oh.path], decoded...)
						writeChunks++
						mu.Unlock()
						reply, _ := json.Marshal(map[string]any{
							"return": map[string]any{"count": len(decoded), "eof": false},
						})
						_, _ = c.Write(append(reply, '\n'))
					case "guest-file-close":
						var a struct {
							Handle int64 `json:"handle"`
						}
						_ = json.Unmarshal(req.Arguments, &a)
						mu.Lock()
						delete(handles, a.Handle)
						closedCount++
						mu.Unlock()
						_, _ = c.Write([]byte(`{"return":{}}` + "\n"))
					}
				}
			}(conn)
		}
	}()

	// 1. Multi-chunk read succeeds
	got, err := GuestFileRead(sock, "/etc/test.txt", MaxGuestFileBytes, 2*time.Second)
	if err != nil || string(got) != "hello world from guest!" {
		t.Fatalf("GuestFileRead = %q err=%v", string(got), err)
	}

	// 2. Size limit enforced (and handle still closed)
	if _, err := GuestFileRead(sock, "/etc/test.txt", 12, 2*time.Second); err == nil || !strings.Contains(err.Error(), "limit") {
		t.Fatalf("expected size limit error, got %v", err)
	}

	// 3. Multi-chunk write (> 48 KiB) + readback
	largePayload := []byte(strings.Repeat("omamox-file-chunk-", 4000)) // ~72 KiB -> 2 chunks
	n, err := GuestFileWrite(sock, "/tmp/big.txt", largePayload, false, 2*time.Second)
	if err != nil || n != len(largePayload) {
		t.Fatalf("GuestFileWrite large: n=%d err=%v", n, err)
	}
	gotLarge, err := GuestFileRead(sock, "/tmp/big.txt", MaxGuestFileBytes, 2*time.Second)
	if err != nil || string(gotLarge) != string(largePayload) {
		t.Fatalf("readback mismatch: len=%d err=%v", len(gotLarge), err)
	}

	// 4. Append mode
	if _, err := GuestFileWrite(sock, "/etc/test.txt", []byte(" +more"), true, 2*time.Second); err != nil {
		t.Fatalf("GuestFileWrite append: %v", err)
	}
	gotAppended, err := GuestFileRead(sock, "/etc/test.txt", MaxGuestFileBytes, 2*time.Second)
	if err != nil || string(gotAppended) != "hello world from guest! +more" {
		t.Fatalf("appended readback = %q err=%v", string(gotAppended), err)
	}

	// 5. Rejects payload over 2 MiB before dialing
	if _, err := GuestFileWrite(sock, "/tmp/too-big", make([]byte, MaxGuestFileBytes+1), false, time.Second); err == nil {
		t.Fatalf("expected error for >2 MiB write")
	}

	mu.Lock()
	defer mu.Unlock()
	if writeChunks < 3 {
		t.Fatalf("expected multi-chunk writes (>=3), got %d", writeChunks)
	}
	if closedCount != 6 {
		t.Fatalf("expected all 6 opened handles closed, got %d", closedCount)
	}
	if !slices.Contains(openModes, "a") {
		t.Fatalf("expected append open mode 'a' in %v", openModes)
	}
}

func TestQueryGuestIPs(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "qga.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		rd := bufio.NewReader(conn)

		// Read guest-sync-delimited (may start with 0xff)
		line, err := rd.ReadBytes('\n')
		if err != nil {
			return
		}
		trimmed := strings.TrimLeft(string(line), "\xff")
		var syncReq struct {
			Execute   string `json:"execute"`
			Arguments struct {
				ID int64 `json:"id"`
			} `json:"arguments"`
		}
		if err := json.Unmarshal([]byte(trimmed), &syncReq); err != nil || syncReq.Execute != "guest-sync-delimited" {
			return
		}
		// Simulate stale pre-sync garbage followed by 0xff + matching sync reply
		_, _ = conn.Write([]byte("{\"return\":\"stale-garbage\"}\n"))
		syncReply, _ := json.Marshal(map[string]int64{"return": syncReq.Arguments.ID})
		_, _ = conn.Write(append([]byte{0xff}, append(syncReply, '\n')...))

		// Now read guest-network-get-interfaces
		if _, err := rd.ReadBytes('\n'); err != nil {
			return
		}
		_, _ = conn.Write([]byte(`{"return":[{"name":"lo","ip-addresses":[{"ip-address":"127.0.0.1","ip-address-type":"ipv4"}]},{"name":"tailscale0","ip-addresses":[{"ip-address":"100.89.10.2","ip-address-type":"ipv4"}]},{"name":"enp0s3","ip-addresses":[{"ip-address":"10.0.2.15","ip-address-type":"ipv4"},{"ip-address":"169.254.10.1","ip-address-type":"ipv4"},{"ip-address":"0.0.0.0","ip-address-type":"ipv4"},{"ip-address":"224.0.0.1","ip-address-type":"ipv4"},{"ip-address":"10.0.2.15\nProxyCommand id","ip-address-type":"ipv4"},{"ip-address":"fe80::1","ip-address-type":"ipv6"}]}]}` + "\n"))
	}()

	ips := QueryGuestIPs(sock, time.Second)
	if len(ips) != 2 || ips[0] != "10.0.2.15" || ips[1] != "100.89.10.2" {
		t.Fatalf("unexpected guest IPs (expected LAN IP first, Tailscale IP second, invalid filtered): %v", ips)
	}
	if got := FindTailscaleIP(ips); got != "100.89.10.2" {
		t.Fatalf("FindTailscaleIP got %q, want 100.89.10.2", got)
	}
}

func TestGuestShutdownAndSetTime(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "qga-ctrl.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	var (
		mu             sync.Mutex
		shutdownModes  []string
		setTimeVal     int64
		failNextShutdn bool
	)

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				rd := bufio.NewReader(c)
				for {
					line, err := rd.ReadBytes('\n')
					if err != nil {
						return
					}
					trimmed := strings.TrimLeft(string(line), "\xff")
					var req struct {
						Execute   string          `json:"execute"`
						Arguments json.RawMessage `json:"arguments"`
					}
					if err := json.Unmarshal([]byte(trimmed), &req); err != nil {
						return
					}
					switch req.Execute {
					case "guest-sync-delimited":
						var a struct {
							ID int64 `json:"id"`
						}
						_ = json.Unmarshal(req.Arguments, &a)
						reply, _ := json.Marshal(map[string]int64{"return": a.ID})
						_, _ = c.Write(append([]byte{0xff}, append(reply, '\n')...))
					case "guest-shutdown":
						var a struct {
							Mode string `json:"mode"`
						}
						_ = json.Unmarshal(req.Arguments, &a)
						mu.Lock()
						shutdownModes = append(shutdownModes, a.Mode)
						shouldFail := failNextShutdn
						failNextShutdn = false
						mu.Unlock()
						if shouldFail {
							_, _ = c.Write([]byte(`{"error":{"class":"GenericError","desc":"shutdown disabled"}}` + "\n"))
						} else {
							// Simulate QGA success-response:false (close without JSON reply)
							return
						}
					case "guest-set-time":
						var a struct {
							Time int64 `json:"time"`
						}
						_ = json.Unmarshal(req.Arguments, &a)
						mu.Lock()
						setTimeVal = a.Time
						mu.Unlock()
						_, _ = c.Write([]byte(`{"return":{}}` + "\n"))
					}
				}
			}(conn)
		}
	}()

	if err := GuestShutdown(sock, "powerdown", time.Second); err != nil {
		t.Fatalf("GuestShutdown powerdown: %v", err)
	}
	if err := GuestShutdown(sock, "reboot", time.Second); err != nil {
		t.Fatalf("GuestShutdown reboot: %v", err)
	}
	if err := GuestShutdown(sock, "invalid-mode", time.Second); err == nil {
		t.Fatalf("expected error for invalid shutdown mode")
	}

	mu.Lock()
	failNextShutdn = true
	mu.Unlock()
	if err := GuestShutdown(sock, "powerdown", time.Second); err == nil || !strings.Contains(err.Error(), "shutdown disabled") {
		t.Fatalf("expected error from QGA error reply, got %v", err)
	}

	if err := GuestSetTime(sock, time.Second); err != nil {
		t.Fatalf("GuestSetTime: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(shutdownModes) != 3 || shutdownModes[0] != "powerdown" || shutdownModes[1] != "reboot" {
		t.Fatalf("unexpected shutdown modes: %v", shutdownModes)
	}
	if setTimeVal <= 0 {
		t.Fatalf("expected positive UTC nanoseconds in guest-set-time, got %d", setTimeVal)
	}
}

func TestGuestPingAndGuestExec(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "qga.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	var (
		mu          sync.Mutex
		gotPath     string
		gotArgs     []string
		gotStdin    string
		statusPolls int
	)

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				rd := bufio.NewReader(c)
				for {
					line, err := rd.ReadBytes('\n')
					if err != nil {
						return
					}
					trimmed := strings.TrimLeft(string(line), "\xff")
					var req struct {
						Execute   string          `json:"execute"`
						Arguments json.RawMessage `json:"arguments"`
					}
					if err := json.Unmarshal([]byte(trimmed), &req); err != nil {
						return
					}
					switch req.Execute {
					case "guest-sync-delimited":
						var a struct {
							ID int64 `json:"id"`
						}
						_ = json.Unmarshal(req.Arguments, &a)
						// Emit stale junk before 0xff sentinel to verify framing resync
						_, _ = c.Write([]byte("{\"return\":\"stale\"}\n"))
						reply, _ := json.Marshal(map[string]int64{"return": a.ID})
						_, _ = c.Write(append([]byte{0xff}, append(reply, '\n')...))
					case "guest-ping":
						_, _ = c.Write([]byte(`{"return":{}}` + "\n"))
					case "guest-exec":
						var a struct {
							Path          string   `json:"path"`
							Arg           []string `json:"arg"`
							InputData     string   `json:"input-data"`
							CaptureOutput bool     `json:"capture-output"`
						}
						_ = json.Unmarshal(req.Arguments, &a)
						decoded, _ := base64.StdEncoding.DecodeString(a.InputData)
						mu.Lock()
						gotPath = a.Path
						gotArgs = a.Arg
						gotStdin = string(decoded)
						mu.Unlock()
						_, _ = c.Write([]byte(`{"return":{"pid":4242}}` + "\n"))
					case "guest-exec-status":
						mu.Lock()
						statusPolls++
						n := statusPolls
						mu.Unlock()
						if n < 3 {
							_, _ = c.Write([]byte(`{"return":{"exited":false}}` + "\n"))
						} else {
							outB64 := base64.StdEncoding.EncodeToString([]byte("provisioned ok\n"))
							errB64 := base64.StdEncoding.EncodeToString([]byte("minor warn\n"))
							resp, _ := json.Marshal(map[string]any{
								"return": map[string]any{
									"exited":   true,
									"exitcode": 0,
									"out-data": outB64,
									"err-data": errB64,
								},
							})
							_, _ = c.Write(append(resp, '\n'))
						}
					}
				}
			}(conn)
		}
	}()

	if err := GuestPing(sock, time.Second); err != nil {
		t.Fatalf("GuestPing: %v", err)
	}

	code, stdout, stderr, err := GuestExec(sock, "/bin/bash", []string{"-c", "OMAMOX_FORCE_PROVISION=1 bash -s"}, []byte("echo hi\n"), 3*time.Second)
	if err != nil {
		t.Fatalf("GuestExec: %v", err)
	}
	if code != 0 || stdout != "provisioned ok\n" || stderr != "minor warn\n" {
		t.Fatalf("unexpected GuestExec result: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	mu.Lock()
	defer mu.Unlock()
	if gotPath != "/bin/bash" || len(gotArgs) != 2 || gotArgs[1] != "OMAMOX_FORCE_PROVISION=1 bash -s" || gotStdin != "echo hi\n" || statusPolls != 3 {
		t.Fatalf("unexpected guest-exec server observations: path=%q args=%v stdin=%q polls=%d", gotPath, gotArgs, gotStdin, statusPolls)
	}
}

func TestBuildArgsRuntimeNameForceProvisionAndGoldenFastbootPrep(t *testing.T) {
	dir := t.TempDir()
	paths := ResolveVMPaths(filepath.Join(dir, "data"), filepath.Join(dir, "run"))
	vm := &model.VM{
		Name:        "claimed-dev",
		RuntimeName: "_pool-1a2b3c",
		Mode:        model.ModeTiny,
		VCPUs:       2,
		MemoryMB:    2048,
	}
	joined := strings.Join(BuildArgsWithBoot(vm, paths, BootOptions{}, Capabilities{KVM: true}), " ")
	if !strings.Contains(joined, "-name omamox-_pool-1a2b3c") {
		t.Fatalf("expected BuildArgsWithBoot to use EffectiveRuntimeName, got:\n%s", joined)
	}

	script := BuildProvisionScript(ProvisionOptions{
		InstanceID:        "0123456789abcdef0123456789abcdef",
		Hostname:          "claimed-dev",
		Mode:              model.ModeTiny,
		PasswordlessLogin: true,
		Tailscale:         true,
		TailscaleAuthKey:  "tskey-auth-12345678",
	})
	for _, want := range []string{
		`flock -w 60 9`,
		`/run/lock/omamox-provision.lock`,
		`VM_INSTANCE_ID='0123456789abcdef0123456789abcdef'`,
		`FORCE_PROVISION="${OMAMOX_FORCE_PROVISION:-0}"`,
		`if [ "$IDENTITY_CHANGED" = "true" ]; then`,
		`ssh-keygen -A`,
		`rm -f /var/lib/tailscale/tailscaled.state`,
		`systemctl start --no-block sshd.service`,
		`systemctl start --no-block qemu-guest-agent.service`,
		`/usr/local/bin/omamox-tailscale-enroll`,
		`--timeout=30s`,
		`/var/lib/omamox-instance-id`,
		`touch /run/omamox-ready`,
		`if [ -f "$0" ]; then`,
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("BuildProvisionScript missing %q:\n%s", want, script)
		}
	}
	if strings.Contains(script, "systemctl enable --now sshd.service") || strings.Contains(script, "systemctl enable --now qemu-guest-agent.service") {
		t.Fatalf("BuildProvisionScript must never synchronously run systemctl enable --now inside omamox-firstboot.service:\n%s", script)
	}

	prep := GoldenImagePrepScript()
	for _, want := range []string{
		"TimeoutStartSec=90",
		"omamox-tailscale.service",
		"After=network-online.target omamox-firstboot.service",
		"Wants=network-online.target",
		"/usr/local/bin/omamox-tailscale-enroll",
		"sudo systemctl enable omamox-firstboot.service omamox-tailscale.service qemu-guest-agent.service sshd.service",
		"sudo systemctl stop tailscaled.service",
		"/var/lib/tailscale/tailscaled.state",
		"/var/lib/omamox-instance-id",
		"systemctl mask NetworkManager-wait-online.service systemd-networkd-wait-online.service",
		"/boot/limine.conf",
		"timeout: 0",
		"/boot/loader/loader.conf",
		"timeout 0",
		`COMPRESSION="lz4"`,
		"/etc/mkinitcpio.conf.d/99-omamox-fastboot.conf",
		"mkinitcpio -P",
		"truncate -s 0 /etc/machine-id",
	} {
		if !strings.Contains(prep, want) {
			t.Fatalf("GoldenImagePrepScript missing %q:\n%s", want, prep)
		}
	}
}

func TestBuildArgsUEFISharesNetworkingAndModes(t *testing.T) {
	dir := t.TempDir()
	paths := ResolveVMPaths(filepath.Join(dir, "data"), filepath.Join(dir, "run"))
	if err := os.MkdirAll(paths.DataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(paths.RunDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.OVMFVarsQCOW2, []byte("vars-qcow2"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.SeedISO, []byte("seed"), 0o600); err != nil {
		t.Fatal(err)
	}

	vm := &model.VM{
		Name:        "devbox",
		Mode:        model.ModeTiny,
		TinyMode:    true,
		VCPUs:       4,
		MemoryMB:    4096,
		UEFI:        true,
		MachineType: "pc-q35-11.2",
		MACAddress:  "52:54:00:aa:bb:cc",
		NetworkMode: "user",
		SSHPort:     22205,
		PortForwards: []model.PortForward{
			{Protocol: "tcp", HostIP: "127.0.0.1", HostPort: 8080, GuestPort: 80},
		},
		Shares: []model.ShareMount{
			{Tag: "code", HostPath: "/home/user/code", ReadOnly: false},
			{Tag: "rodata", HostPath: "/srv/data", ReadOnly: true},
		},
	}
	caps := Capabilities{
		Arch:         "amd64",
		KVM:          true,
		OVMFCodePath: "/usr/share/edk2/x64/OVMF_CODE.4m.fd",
		OVMFVarsPath: "/usr/share/edk2/x64/OVMF_VARS.4m.fd",
	}

	args := BuildArgs(vm, paths, "/tmp/omarchy.iso", caps)
	joined := strings.Join(args, " ")

	for _, want := range []string{
		"-name omamox-devbox",
		"-no-user-config",
		"-machine pc-q35-11.2",
		"-rtc base=utc,clock=host",
		"-device virtio-rng-pci",
		"-device virtio-balloon-pci",
		"-enable-kvm -cpu host",
		"if=pflash,format=raw,readonly=on,file=/usr/share/edk2/x64/OVMF_CODE.4m.fd",
		"if=pflash,format=qcow2,file=" + paths.OVMFVarsQCOW2,
		"format=qcow2,cache=writeback,discard=unmap,detect-zeroes=unmap",
		"-cdrom /tmp/omarchy.iso",
		"-boot order=dc,menu=on",
		"-device virtio-scsi-pci,id=omamox-seed-scsi",
		"-drive if=none,id=omamox-seed,media=cdrom,format=raw,readonly=on,file=" + paths.SeedISO,
		"-device scsi-cd,id=" + SeedCDROMDeviceID + ",bus=omamox-seed-scsi.0,drive=omamox-seed",
		"hostfwd=tcp:127.0.0.1:22205-:22,hostfwd=tcp:127.0.0.1:8080-:80",
		"-device virtio-net-pci,netdev=net0,mac=52:54:00:aa:bb:cc",
		"local,path=/home/user/code,mount_tag=code,security_model=mapped-xattr",
		"local,path=/srv/data,mount_tag=rodata,security_model=mapped-xattr,readonly=on",
		"-vnc unix:" + paths.VNCSock,
		"-qmp unix:" + paths.QMPSock,
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("BuildArgs missing %q in:\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "if=virtio,media=cdrom") {
		t.Fatalf("BuildArgs must not use unsupported if=virtio,media=cdrom:\n%s", joined)
	}

	// Test direct-kernel fast boot + disk-boot menu=off
	fastArgs := BuildArgsWithBoot(vm, paths, BootOptions{
		KernelPath: "/boot/vmlinuz-linux",
		InitrdPath: "/boot/initramfs-linux.img",
		KernelArgs: "root=/dev/vda2 rw",
	}, caps)
	fastJoined := strings.Join(fastArgs, " ")
	for _, want := range []string{
		"-boot menu=off,strict=on",
		"-kernel /boot/vmlinuz-linux",
		"-initrd /boot/initramfs-linux.img",
		"-append root=/dev/vda2 rw omarchy.tiny quiet",
	} {
		if !strings.Contains(fastJoined, want) {
			t.Fatalf("BuildArgsWithBoot missing %q in:\n%s", want, fastJoined)
		}
	}

	// Full mode direct-kernel must NOT append omarchy.tiny
	fullVM := *vm
	fullVM.Mode = model.ModeFull
	fullVM.TinyMode = false
	fullFast := strings.Join(BuildArgsWithBoot(&fullVM, paths, BootOptions{
		KernelPath: "/boot/vmlinuz-linux",
		KernelArgs: "root=/dev/vda2 rw",
	}, caps), " ")
	if strings.Contains(fullFast, "omarchy.tiny") || !strings.Contains(fullFast, "-append root=/dev/vda2 rw quiet") {
		t.Fatalf("full mode direct-kernel args unexpected:\n%s", fullFast)
	}

	// Test TCG fallback + bridge mode + non-UEFI
	vmBridge := &model.VM{
		Name:        "fullbox",
		Mode:        model.ModeFull,
		TinyMode:    false,
		VCPUs:       2,
		MemoryMB:    2048,
		UEFI:        false,
		NetworkMode: "bridge",
		BridgeName:  "omamox0",
	}
	args2 := BuildArgs(vmBridge, paths, "", Capabilities{KVM: false})
	joined2 := strings.Join(args2, " ")
	if !strings.Contains(joined2, "-accel tcg -cpu max") {
		t.Fatalf("expected TCG fallback in %s", joined2)
	}
	if !strings.Contains(joined2, "-netdev bridge,id=net0,br=omamox0") {
		t.Fatalf("expected bridge netdev in %s", joined2)
	}
	if strings.Contains(joined2, "if=pflash") {
		t.Fatalf("did not expect pflash when UEFI=false")
	}
}

func TestProvisionScriptTinyVsFullAndPasswordless(t *testing.T) {
	tinyScript := buildProvisionScript(ProvisionOptions{
		Hostname:          "tinyvm",
		Username:          "omarchy",
		Password:          "p@ss'$word!",
		SSHPublicKeys:     []string{"ssh-ed25519 AAAAmanaged omamox", "ssh-ed25519 AAAAuser me"},
		Mode:              model.ModeTiny,
		PasswordlessLogin: true,
		Shares:            []model.ShareMount{{Tag: "work", HostPath: "/tmp/work"}},
	})
	for _, want := range []string{
		"VM_TINY=true",
		"VM_AUTOLOGIN=true",
		`VM_PASS='p@ss'\''$word!'`,
		`if [ "$FIRST_BOOT" = "true" ] && [ -n "$VM_PASS" ]; then`,
		"/var/lib/omamox-seed.sha256",
		"ssh-ed25519 AAAAmanaged omamox",
		"ssh-ed25519 AAAAuser me",
		`: > "$USER_HOME/.local/state/omarchy/tiny"`,
		`chown -R "$VM_USER:$VM_USER" "$USER_HOME/.local"`,
		`systemctl is-active -q sshd.service 2>/dev/null || systemctl start --no-block sshd.service`,
		`omarchy-system-login "$VM_USER" --autologin`,
		`user = "greeter"`,
		`SERIAL_DROPIN=/etc/systemd/system/serial-getty@ttyS0.service.d/autologin.conf`,
		`mkdir -p '/mnt/work'`,
	} {
		if !strings.Contains(tinyScript, want) {
			t.Fatalf("tiny provision script missing %q:\n%s", want, tinyScript)
		}
	}

	fullScript := buildProvisionScript(ProvisionOptions{
		Hostname:          "fullvm",
		Username:          "dhh",
		Mode:              model.ModeFull,
		PasswordlessLogin: false,
	})
	for _, want := range []string{
		"VM_TINY=false",
		"VM_AUTOLOGIN=false",
		`rm -f "$USER_HOME/.local/state/omarchy/tiny"`,
	} {
		if !strings.Contains(fullScript, want) {
			t.Fatalf("full provision script missing %q:\n%s", want, fullScript)
		}
	}

	// Verify WriteSeedISO includes both keys in user-data & omamox-provision.sh
	isoPath := filepath.Join(t.TempDir(), "seed.iso")
	if err := WriteSeedISO(isoPath, ProvisionOptions{
		Hostname:          "seedcheck",
		Username:          "omarchy",
		Password:          "secret123",
		SSHPublicKeys:     []string{"ssh-ed25519 AAAAmanaged omamox"},
		Mode:              model.ModeFull,
		PasswordlessLogin: true,
	}); err != nil {
		t.Fatalf("WriteSeedISO: %v", err)
	}
	raw, err := os.ReadFile(isoPath)
	if err != nil {
		t.Fatal(err)
	}
	content := string(raw)
	for _, want := range []string{
		"CIDATA",
		"instance-id: omamox-seedcheck",
		"ssh-ed25519 AAAAmanaged omamox",
		"VM_TINY=false",
		"VM_AUTOLOGIN=true",
	} {
		if !strings.Contains(content, want) {
			t.Fatalf("seed.iso missing %q", want)
		}
	}
}

func TestVMProcessAliveRejectsNonQEMUAndTailFileBounded(t *testing.T) {
	// Current Go test PID is alive, but is NOT a QEMU process for "demo"
	if VMProcessAlive(os.Getpid(), "demo") {
		t.Fatalf("VMProcessAlive must reject non-QEMU PID (PID reuse defense)")
	}

	// Verify TailFile reads bounded tail of a >300 KiB log file cleanly
	logPath := filepath.Join(t.TempDir(), "big.log")
	var b strings.Builder
	for i := 0; i < 6000; i++ {
		b.WriteString("log line padding 0123456789abcdef0123456789abcdef\n")
	}
	b.WriteString("FINAL-LINE-1\nFINAL-LINE-2\n")
	if err := os.WriteFile(logPath, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	got := TailFile(logPath, 2)
	if got != "FINAL-LINE-1\nFINAL-LINE-2" {
		t.Fatalf("unexpected TailFile output: %q", got)
	}
}

func TestCopyFileReflinkOrFallbackAndOVMFCache(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src.bin")
	dst := filepath.Join(dir, "dst.bin")
	payload := []byte(strings.Repeat("omamox-fast-copy-", 1024))
	if err := os.WriteFile(src, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := CopyFile(src, dst); err != nil {
		t.Fatalf("CopyFile: %v", err)
	}
	if st, err := os.Stat(dst); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("expected CopyFile destination mode 0600, got %v err=%v", st, err)
	}
	got, err := os.ReadFile(dst)
	if err != nil || string(got) != string(payload) {
		t.Fatalf("CopyFile content mismatch: err=%v len=%d", err, len(got))
	}

	// LaunchWithBoot must fail clearly when UEFI=true and OVMF is missing (no silent BIOS fallback)
	uefiPaths := ResolveVMPaths(filepath.Join(dir, "uefi-data"), filepath.Join(dir, "uefi-run"))
	if _, err := LaunchWithBoot(&model.VM{Name: "uefi-fail", UEFI: true}, uefiPaths, BootOptions{}, Capabilities{
		Arch:       "amd64",
		QEMUBinary: "/usr/bin/qemu-system-x86_64",
	}); err == nil || !strings.Contains(err.Error(), "OVMF") {
		t.Fatalf("expected clear OVMF error when UEFI=true without OVMF firmware, got %v", err)
	}

	// parseDefaultQ35Machine extracts concrete versioned pc-q35-X.Y machine type
	helpOut := "Supported machines are:\npc-q35-11.2          Standard PC (Q35 + ICH9, 2009)\nq35                  Standard PC (Q35 + ICH9, 2009) (alias of pc-q35-11.2)\n"
	if got := parseDefaultQ35Machine(helpOut); got != "pc-q35-11.2" {
		t.Fatalf("parseDefaultQ35Machine = %q, want pc-q35-11.2", got)
	}
	if got := parseDefaultQ35Machine("no q35 here"); got != "q35" {
		t.Fatalf("parseDefaultQ35Machine fallback = %q, want q35", got)
	}

	// EnsureOVMFVars copies raw fallback cleanly when qemu-img is absent
	paths := ResolveVMPaths(filepath.Join(dir, "vmdata"), filepath.Join(dir, "vmrun"))
	if err := os.MkdirAll(paths.DataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	caps := Capabilities{OVMFVarsPath: src}
	if err := EnsureOVMFVars(paths, caps, filepath.Join(dir, "cache")); err != nil {
		t.Fatalf("EnsureOVMFVars: %v", err)
	}
	if !fileExists(paths.OVMFVars) {
		t.Fatalf("expected OVMF_VARS fallback file at %s", paths.OVMFVars)
	}
}

func TestTailscaleDetectionIPsTagsAndProvisioning(t *testing.T) {
	// 1. parseTailscaleStatusJSON
	st := parseTailscaleStatusJSON([]byte(`{
		"BackendState": "Running",
		"TailscaleIPs": ["100.89.97.110", "fd7a:115c:a1e0::1"],
		"MagicDNSSuffix": "tail32f559.ts.net.",
		"Self": {"DNSName": "host.tail32f559.ts.net.", "Online": true}
	}`))
	if !st.Connected || st.IP != "100.89.97.110" || st.Tailnet != "tail32f559.ts.net" {
		t.Fatalf("unexpected parsed HostTailscaleStatus: %+v", st)
	}

	// Fallback to Self.DNSName when MagicDNSSuffix omitted
	stFallback := parseTailscaleStatusJSON([]byte(`{
		"BackendState": "Running",
		"Self": {"DNSName": "box.tailabc123.ts.net.", "TailscaleIPs": ["100.64.1.2"], "Online": true}
	}`))
	if !stFallback.Connected || stFallback.IP != "100.64.1.2" || stFallback.Tailnet != "tailabc123.ts.net" {
		t.Fatalf("unexpected fallback HostTailscaleStatus: %+v", stFallback)
	}

	stStopped := parseTailscaleStatusJSON([]byte(`{"BackendState":"Stopped"}`))
	if stStopped.Connected {
		t.Fatalf("expected Connected=false when BackendState=Stopped")
	}

	// 2. IsTailscaleIP / FindTailscaleIP (100.64.0.0/10)
	for _, yes := range []string{"100.64.0.1", "100.89.97.110", "100.127.255.254"} {
		if !IsTailscaleIP(yes) {
			t.Errorf("expected IsTailscaleIP(%q)=true", yes)
		}
	}
	for _, no := range []string{"100.63.255.255", "100.128.0.1", "10.0.2.15", "192.168.1.1", "fd7a::1", "not-an-ip"} {
		if IsTailscaleIP(no) {
			t.Errorf("expected IsTailscaleIP(%q)=false", no)
		}
	}
	if got := FindTailscaleIP([]string{"10.0.2.15", "100.100.5.6", "100.64.0.2"}); got != "100.100.5.6" {
		t.Fatalf("FindTailscaleIP got %q, want 100.100.5.6", got)
	}

	// 3. Tag validation
	for _, valid := range []string{"", "tag:omarchy", "tag:omarchy,tag:dev-1.prod"} {
		if _, err := ValidateTailscaleTags(valid); err != nil {
			t.Errorf("ValidateTailscaleTags(%q) unexpected error: %v", valid, err)
		}
	}
	for _, invalid := range []string{"omarchy", "tag:", "tag:-bad", "tag:a;id", "tag:ok,bad", "tag:a tag:b", "tag:a,$(whoami)"} {
		if _, err := ValidateTailscaleTags(invalid); err == nil {
			t.Errorf("ValidateTailscaleTags(%q) expected error, got nil", invalid)
		}
	}

	// 4. Provision script & seed.iso generation
	script := buildProvisionScript(ProvisionOptions{
		Hostname:         "ts-dev",
		Username:         "omarchy",
		Mode:             model.ModeTiny,
		Tailscale:        true,
		TailscaleAuthKey: "tskey-auth-k123456'quote-9999",
		TailscaleSSH:     true,
		TailscaleTags:    "tag:omarchy,tag:dev",
	})
	for _, want := range []string{
		"VM_TS_ENABLE=true",
		`VM_TS_AUTHKEY='tskey-auth-k123456'\''quote-9999'`,
		"VM_TS_SSH=true",
		"VM_TS_ACCEPT_ROUTES=true",
		"VM_TS_TAGS='tag:omarchy,tag:dev'",
		"/var/lib/omamox-tailscale-joined",
		"pacman -S --needed --noconfirm tailscale",
		"tailscaled.service",
		`--timeout=30s --auth-key=file:/etc/omamox/ts.key --hostname="$VM_TS_HOST" --operator="$VM_USER"`,
		`TS_ARGS+=(--accept-routes)`,
		`TS_ARGS+=(--ssh)`,
		`TS_ARGS+=(--advertise-tags="$VM_TS_TAGS")`,
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("tailscale provision script missing %q:\n%s", want, script)
		}
	}

	// Disabled Tailscale must NOT embed auth key
	disabledScript := buildProvisionScript(ProvisionOptions{
		Hostname:         "no-ts",
		Username:         "omarchy",
		Mode:             model.ModeTiny,
		Tailscale:        false,
		TailscaleAuthKey: "tskey-auth-should-not-appear",
	})
	if strings.Contains(disabledScript, "tskey-auth-should-not-appear") || !strings.Contains(disabledScript, "VM_TS_ENABLE=false") {
		t.Fatalf("disabled tailscale script leaked key or had wrong flag:\n%s", disabledScript)
	}

	// WriteSeedISO rejects invalid tags
	isoPath := filepath.Join(t.TempDir(), "bad-tags.iso")
	if err := WriteSeedISO(isoPath, ProvisionOptions{
		Hostname:         "bad",
		Tailscale:        true,
		TailscaleAuthKey: "tskey-auth-validkey1234",
		TailscaleTags:    "tag:ok;rm -rf /",
	}); err == nil {
		t.Fatalf("expected WriteSeedISO to reject invalid TailscaleTags")
	}

	// GoldenImagePrepScript includes tailscale and clears marker
	prep := GoldenImagePrepScript()
	if !strings.Contains(prep, "pacman -S --needed --noconfirm qemu-guest-agent openssh tailscale") {
		t.Fatalf("GoldenImagePrepScript missing tailscale package:\n%s", prep)
	}
	if !strings.Contains(prep, "/var/lib/omamox-tailscale-joined") {
		t.Fatalf("GoldenImagePrepScript missing /var/lib/omamox-tailscale-joined cleanup:\n%s", prep)
	}
}

func TestOmarchyCloudSeedAndProvisioning(t *testing.T) {
	// Key-only default keeps ssh_pwauth disabled and lock_passwd enabled, matching Omarchy Cloud security.
	udKeyOnly := buildCloudInitUserData(ProvisionOptions{
		Hostname:     "cloud-1",
		Username:     "omarchy",
		SSHPublicKey: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAITestKey user@host",
	})
	for _, want := range []string{
		"ssh_pwauth: false",
		"lock_passwd: true",
		"groups: [wheel, video, render]",
		"ssh_authorized_keys:",
	} {
		if !strings.Contains(udKeyOnly, want) {
			t.Fatalf("key-only cloud-init user-data missing %q:\n%s", want, udKeyOnly)
		}
	}
	if strings.Contains(udKeyOnly, "input") || strings.Contains(udKeyOnly, "chpasswd:") {
		t.Fatalf("key-only cloud-init user-data should omit input group and chpasswd:\n%s", udKeyOnly)
	}

	// Explicit password unlocks account and enables ssh_pwauth + chpasswd.
	udPass := buildCloudInitUserData(ProvisionOptions{
		Hostname: "cloud-2",
		Username: "dev",
		Password: "secret",
	})
	for _, want := range []string{
		"ssh_pwauth: true",
		"lock_passwd: false",
		"chpasswd:",
	} {
		if !strings.Contains(udPass, want) {
			t.Fatalf("password cloud-init user-data missing %q:\n%s", want, udPass)
		}
	}

	// Provisioning script detects Omarchy Cloud, preserves first-boot cloud-init SSH host keys,
	// delegates user/vkms setup to omarchy-cloud-setup, and adds seat/docker groups when present.
	script := BuildProvisionScript(ProvisionOptions{
		InstanceID:        "iid-cloud-1",
		Hostname:          "cloud-1",
		Username:          "omarchy",
		Mode:              model.ModeTiny,
		PasswordlessLogin: true,
	})
	for _, want := range []string{
		"IS_OMARCHY_CLOUD=true",
		`[ -n "$CURRENT_INSTANCE_ID" ] || [ ! -f /etc/ssh/ssh_host_ed25519_key ]`,
		"ssh-keygen -q -t ed25519",
		"for grp in wheel video render seat docker; do",
		"99-omarchy-permanent-nopasswd-$VM_UID",
		"cloud-full",
		"/usr/local/bin/omarchy-cloud-setup || true",
		`[ "$IS_OMARCHY_CLOUD" != "true" ]`,
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("BuildProvisionScript missing Omarchy Cloud logic %q:\n%s", want, script)
		}
	}

	// Full mode on Cloud sets VM_TINY=false so the script arms ~/.local/state/omarchy/cloud-full.
	fullScript := BuildProvisionScript(ProvisionOptions{
		InstanceID:        "iid-cloud-full",
		Hostname:          "cloud-full",
		Username:          "omarchy",
		Mode:              model.ModeFull,
		PasswordlessLogin: true,
	})
	if !strings.Contains(fullScript, "VM_TINY=false") {
		t.Fatalf("expected VM_TINY=false in full mode script")
	}
}

func TestMergeSnapshotMetadata(t *testing.T) {
	ts := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	diskSnaps := []model.Snapshot{
		{Name: "offline-disk", ID: "1", VMSize: "0 B", HasRAM: false, CreatedAt: ts},
		{Name: "live-uefi", ID: "2", VMSize: "0 B", HasRAM: false, CreatedAt: ts},
		{Name: "live-on-disk", ID: "3", VMSize: "1.5 GiB", HasRAM: true, CreatedAt: ts},
	}
	varsSnaps := []model.Snapshot{
		{Name: "offline-disk", ID: "1", VMSize: "0 B", HasRAM: false, CreatedAt: ts},
		{Name: "live-uefi", ID: "2", VMSize: "512.0 MiB", HasRAM: true, CreatedAt: ts},
		{Name: "live-on-disk", ID: "3", VMSize: "64.0 MiB", HasRAM: true, CreatedAt: ts},
		{Name: "vars-only-orphan", ID: "4", VMSize: "256.0 MiB", HasRAM: true, CreatedAt: ts},
	}

	merged := MergeSnapshotMetadata(diskSnaps, varsSnaps)
	if len(merged) != 3 {
		t.Fatalf("expected 3 snapshots (orphans ignored), got %d: %+v", len(merged), merged)
	}
	if merged[0].HasRAM || merged[0].VMSize != "0 B" {
		t.Fatalf("offline-disk should remain disk-only, got %+v", merged[0])
	}
	if !merged[1].HasRAM || merged[1].VMSize != "512.0 MiB" {
		t.Fatalf("live-uefi should merge RAM state from OVMF_VARS.qcow2, got %+v", merged[1])
	}
	if !merged[2].HasRAM || merged[2].VMSize != "1.5 GiB" {
		t.Fatalf("live-on-disk should keep primary disk RAM size, got %+v", merged[2])
	}
	// Verify original primary slice was not mutated in place
	if diskSnaps[1].HasRAM || diskSnaps[1].VMSize != "0 B" {
		t.Fatalf("MergeSnapshotMetadata mutated input primary slice: %+v", diskSnaps[1])
	}
}

func TestProcSampleAndComputeCPUPercent(t *testing.T) {
	// Test parser with spaces and nested parentheses inside process comm
	statLine := "12345 (qemu (x86_64) worker) S 1 12345 12345 0 -1 4194304 100 0 0 0 250 150 0 0 20 0 4 0 9999"
	ticks, err := parseProcStat(statLine)
	if err != nil {
		t.Fatalf("parseProcStat: %v", err)
	}
	if ticks != 400 {
		t.Fatalf("parseProcStat ticks = %d, want 400 (250+150)", ticks)
	}
	if _, err := parseProcStat("bad stat line"); err == nil {
		t.Fatalf("expected parseProcStat error on malformed line")
	}

	statusDoc := "Name:\tqemu-system-x86\nState:\tS (sleeping)\nVmPeak:\t2097152 kB\nVmRSS:\t 391168 kB\nThreads:\t4\n"
	if rss := parseProcStatusRSS(statusDoc); rss != 391168*1024 {
		t.Fatalf("parseProcStatusRSS = %d, want %d", rss, 391168*1024)
	}

	t0 := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	prev := ProcSample{CPUTicks: 1000, SampledAt: t0, RSSBytes: 1024}
	cur := ProcSample{CPUTicks: 1125, SampledAt: t0.Add(2 * time.Second), RSSBytes: 2048}
	// 125 ticks / 100 Hz = 1.25s over 2s elapsed = 62.5%
	if pct := ComputeCPUPercent(prev, cur); pct != 62.5 {
		t.Fatalf("ComputeCPUPercent = %.1f, want 62.5", pct)
	}
	// Zero/backwards time or decreasing ticks -> 0
	if pct := ComputeCPUPercent(ProcSample{}, cur); pct != 0 {
		t.Fatalf("expected 0 for zero prev sample, got %v", pct)
	}
	if pct := ComputeCPUPercent(cur, prev); pct != 0 {
		t.Fatalf("expected 0 for backwards sample, got %v", pct)
	}

	// Live /proc/<self> read
	live, err := ReadProcSample(os.Getpid())
	if err != nil {
		t.Fatalf("ReadProcSample(self): %v", err)
	}
	if live.RSSBytes == 0 || live.SampledAt.IsZero() {
		t.Fatalf("expected non-zero live RSS and timestamp, got %+v", live)
	}
	if _, err := ReadProcSample(0); err == nil {
		t.Fatalf("expected error for invalid pid 0")
	}
}

func TestLaunchMissingFirmwareHints(t *testing.T) {
	for _, tc := range []struct {
		arch, binary, firmware string
	}{
		{"arm64", "qemu-system-aarch64", "edk2-aarch64"},
		{"aarch64", "qemu-system-aarch64", "edk2-aarch64"},
		{"amd64", "qemu-system-x86_64", "edk2-ovmf"},
	} {
		t.Run(tc.arch, func(t *testing.T) {
			dir := t.TempDir()
			paths := ResolveVMPaths(filepath.Join(dir, "data"), filepath.Join(dir, "run"))
			vm := &model.VM{Name: "installer", Headless: true, UEFI: true}
			caps := Capabilities{Arch: tc.arch}

			_, err := LaunchWithBoot(vm, paths, BootOptions{}, caps)
			if err == nil || !strings.Contains(err.Error(), tc.binary) || !strings.Contains(err.Error(), tc.firmware) {
				t.Errorf("missing QEMU: want %s and %s, got %v", tc.binary, tc.firmware, err)
			}

			// A missing firmware image must stop the launch before invoking QEMU.
			caps.QEMUBinary = filepath.Join(dir, tc.binary)
			_, err = LaunchWithBoot(vm, paths, BootOptions{}, caps)
			if err == nil || !strings.Contains(err.Error(), tc.firmware) {
				t.Errorf("missing UEFI firmware: want %s, got %v", tc.firmware, err)
			}
		})
	}
}

func TestARM64AndGPUAccelArgsAndDetection(t *testing.T) {
	if got := qemuBinaryNameForArch("arm64"); got != "qemu-system-aarch64" {
		t.Fatalf("qemuBinaryNameForArch(arm64) = %q", got)
	}
	if got := qemuBinaryNameForArch("amd64"); got != "qemu-system-x86_64" {
		t.Fatalf("qemuBinaryNameForArch(amd64) = %q", got)
	}
	if !parseGPUAccelSupport(`name "virtio-gpu-gl-pci", bus PCI`) {
		t.Fatalf("expected parseGPUAccelSupport=true for virtio-gpu-gl-pci")
	}
	if parseGPUAccelSupport(`name "virtio-vga", bus PCI`) {
		t.Fatalf("expected parseGPUAccelSupport=false without GL device")
	}

	dir := t.TempDir()
	paths := ResolveVMPaths(filepath.Join(dir, "data"), filepath.Join(dir, "run"))
	if err := os.MkdirAll(paths.DataDir, 0o700); err != nil {
		t.Fatal(err)
	}

	// ARM64 KVM + single-file EFI + ISO + GPUAccel=false
	armVM := &model.VM{
		Name:     "arm-dev",
		Arch:     "arm64",
		VCPUs:    4,
		MemoryMB: 4096,
		UEFI:     true,
		Mode:     model.ModeTiny,
	}
	armCaps := Capabilities{
		Arch:         "arm64",
		QEMUBinary:   "/usr/bin/qemu-system-aarch64",
		KVM:          true,
		OVMFCodePath: "/usr/share/edk2/aarch64/QEMU_EFI.fd",
	}
	armArgs := strings.Join(BuildArgsWithBoot(armVM, paths, BootOptions{ISOPath: "/tmp/arch-arm64.iso"}, armCaps), " ")
	for _, want := range []string{
		"-machine virt",
		"-enable-kvm -cpu host",
		"if=pflash,format=raw,readonly=on,file=/usr/share/edk2/aarch64/QEMU_EFI.fd",
		"-device virtio-scsi-pci,id=scsi0",
		"-device scsi-cd,bus=scsi0.0,drive=cdrom0",
		"-device bochs-display",
		"-display none",
		"-vnc unix:" + paths.VNCSock,
		"-device qemu-xhci -device usb-tablet -device usb-kbd",
	} {
		if !strings.Contains(armArgs, want) {
			t.Fatalf("ARM64 BuildArgsWithBoot missing %q:\n%s", want, armArgs)
		}
	}
	if strings.Contains(armArgs, "-boot order=dc") || strings.Contains(armArgs, "-vga std") || strings.Contains(armArgs, "virtio-vga") {
		t.Fatalf("ARM64 BuildArgsWithBoot must not include x86-only flags:\n%s", armArgs)
	}

	// 3D GPU Accel enabled on x86_64 keeps VNC socket + egl-headless + virtio-gpu-gl-pci
	gpuVM := &model.VM{
		Name:     "gpu-dev",
		Arch:     "amd64",
		VCPUs:    4,
		MemoryMB: 4096,
		GPUAccel: true,
	}
	gpuArgs := strings.Join(BuildArgsWithBoot(gpuVM, paths, BootOptions{}, Capabilities{Arch: "amd64", KVM: true}), " ")
	for _, want := range []string{
		"-vga none",
		"-device virtio-gpu-gl-pci",
		"-display egl-headless",
		"-vnc unix:" + paths.VNCSock,
	} {
		if !strings.Contains(gpuArgs, want) {
			t.Fatalf("GPUAccel BuildArgsWithBoot missing %q:\n%s", want, gpuArgs)
		}
	}
	if strings.Contains(gpuArgs, "-display none") || strings.Contains(gpuArgs, "-vga std") || strings.Contains(gpuArgs, "virtio-vga") {
		t.Fatalf("GPUAccel BuildArgsWithBoot should replace -vga std / -display none:\n%s", gpuArgs)
	}
}

func TestTailscaleHostnamePrefixAndLogout(t *testing.T) {
	// Custom TailscaleHostname overrides Hostname for Tailscale enrollment
	prefixed := BuildProvisionScript(ProvisionOptions{
		Hostname:          "dev1",
		TailscaleHostname: "mbu-a2-dev1",
		Tailscale:         true,
		TailscaleAuthKey:  "tskey-auth-abc",
	})
	if !strings.Contains(prefixed, `VM_HOST='dev1'`) || !strings.Contains(prefixed, `VM_TS_HOST='mbu-a2-dev1'`) {
		t.Fatalf("expected VM_TS_HOST='mbu-a2-dev1' in provision script:\n%s", prefixed)
	}
	if !strings.Contains(prefixed, `--hostname="$VM_TS_HOST"`) {
		t.Fatalf("expected --hostname=\"$VM_TS_HOST\" in provision script:\n%s", prefixed)
	}

	// Empty TailscaleHostname falls back to Hostname
	fallback := BuildProvisionScript(ProvisionOptions{
		Hostname:         "plain-vm",
		Tailscale:        true,
		TailscaleAuthKey: "tskey-auth-abc",
	})
	if !strings.Contains(fallback, `VM_TS_HOST='plain-vm'`) {
		t.Fatalf("expected VM_TS_HOST fallback to VM hostname:\n%s", fallback)
	}

	// GuestTailscaleLogout calls GuestExec with tailscale logout
	sock := filepath.Join(t.TempDir(), "qga-ts.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	var (
		mu       sync.Mutex
		gotPath  string
		gotArgs  []string
		exitCode int
	)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				rd := bufio.NewReader(c)
				for {
					line, err := rd.ReadBytes('\n')
					if err != nil {
						return
					}
					trimmed := strings.TrimLeft(string(line), "\xff")
					var req struct {
						Execute   string          `json:"execute"`
						Arguments json.RawMessage `json:"arguments"`
					}
					if err := json.Unmarshal([]byte(trimmed), &req); err != nil {
						return
					}
					switch req.Execute {
					case "guest-sync-delimited":
						var a struct {
							ID int64 `json:"id"`
						}
						_ = json.Unmarshal(req.Arguments, &a)
						reply, _ := json.Marshal(map[string]int64{"return": a.ID})
						_, _ = c.Write(append([]byte{0xff}, append(reply, '\n')...))
					case "guest-exec":
						var a struct {
							Path string   `json:"path"`
							Arg  []string `json:"arg"`
						}
						_ = json.Unmarshal(req.Arguments, &a)
						mu.Lock()
						gotPath = a.Path
						gotArgs = a.Arg
						mu.Unlock()
						_, _ = c.Write([]byte(`{"return":{"pid":77}}` + "\n"))
					case "guest-exec-status":
						mu.Lock()
						code := exitCode
						mu.Unlock()
						resp, _ := json.Marshal(map[string]any{
							"return": map[string]any{
								"exited":   true,
								"exitcode": code,
							},
						})
						_, _ = c.Write(append(resp, '\n'))
					}
				}
			}(conn)
		}
	}()

	if err := GuestTailscaleLogout(sock, time.Second); err != nil {
		t.Fatalf("GuestTailscaleLogout: %v", err)
	}
	mu.Lock()
	if gotPath != "tailscale" || len(gotArgs) != 1 || gotArgs[0] != "logout" {
		mu.Unlock()
		t.Fatalf("unexpected GuestTailscaleLogout command: path=%q args=%v", gotPath, gotArgs)
	}
	exitCode = 1
	mu.Unlock()

	if err := GuestTailscaleLogout(sock, time.Second); err == nil {
		t.Fatalf("expected error when guest tailscale logout exits non-zero")
	}
}

func TestMintTailscaleOAuthKeyAndServeStatus(t *testing.T) {
	var (
		mu           sync.Mutex
		gotGrantType string
		gotClientID  string
		gotSecret    string
		gotBearer    string
		gotReusable  bool
		gotEphemeral bool
		gotPreauth   bool
		gotTags      []string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/oauth/token":
			if err := r.ParseForm(); err != nil {
				http.Error(w, "bad form", http.StatusBadRequest)
				return
			}
			mu.Lock()
			gotGrantType = r.FormValue("grant_type")
			gotClientID = r.FormValue("client_id")
			gotSecret = r.FormValue("client_secret")
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"ts-access-xyz"}`))
		case "/api/v2/tailnet/-/keys":
			mu.Lock()
			gotBearer = r.Header.Get("Authorization")
			mu.Unlock()
			var body struct {
				Capabilities struct {
					Devices struct {
						Create struct {
							Reusable      bool     `json:"reusable"`
							Ephemeral     bool     `json:"ephemeral"`
							Preauthorized bool     `json:"preauthorized"`
							Tags          []string `json:"tags"`
						} `json:"create"`
					} `json:"devices"`
				} `json:"capabilities"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				http.Error(w, "bad json", http.StatusBadRequest)
				return
			}
			mu.Lock()
			gotReusable = body.Capabilities.Devices.Create.Reusable
			gotEphemeral = body.Capabilities.Devices.Create.Ephemeral
			gotPreauth = body.Capabilities.Devices.Create.Preauthorized
			gotTags = body.Capabilities.Devices.Create.Tags
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"key":"tskey-auth-minted-999"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	origBase := tailscaleAPIBase
	tailscaleAPIBase = srv.URL
	defer func() { tailscaleAPIBase = origBase }()

	key, err := MintTailscaleOAuthKey("cid-123", "csec-456", "tag:omamox,tag:dev", true)
	if err != nil {
		t.Fatalf("MintTailscaleOAuthKey: %v", err)
	}
	if key != "tskey-auth-minted-999" {
		t.Fatalf("MintTailscaleOAuthKey = %q, want tskey-auth-minted-999", key)
	}

	mu.Lock()
	defer mu.Unlock()
	if gotGrantType != "client_credentials" || gotClientID != "cid-123" || gotSecret != "csec-456" {
		t.Fatalf("unexpected oauth token form: grant=%q cid=%q sec=%q", gotGrantType, gotClientID, gotSecret)
	}
	if gotBearer != "Bearer ts-access-xyz" {
		t.Fatalf("unexpected Authorization header: %q", gotBearer)
	}
	if gotReusable || !gotEphemeral || !gotPreauth {
		t.Fatalf("unexpected key flags: reusable=%v ephemeral=%v preauth=%v", gotReusable, gotEphemeral, gotPreauth)
	}
	if len(gotTags) != 2 || gotTags[0] != "tag:omamox" || gotTags[1] != "tag:dev" {
		t.Fatalf("unexpected key tags: %v", gotTags)
	}

	// Reject invalid tags, empty tags (required by Tailscale OAuth), or empty credentials
	if _, err := MintTailscaleOAuthKey("", "sec", "tag:ok", true); err == nil {
		t.Fatalf("expected error for missing client_id")
	}
	if _, err := MintTailscaleOAuthKey("cid", "sec", "invalid-tag", true); err == nil {
		t.Fatalf("expected error for invalid tags")
	}
	if _, err := MintTailscaleOAuthKey("cid", "sec", "", true); err == nil || !strings.Contains(err.Error(), "ACL tag") {
		t.Fatalf("expected clear ACL tag error when OAuth tags are empty, got: %v", err)
	}

	// 403 from key creation surfaces actionable scope/tag hint
	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v2/oauth/token" {
			_, _ = w.Write([]byte(`{"access_token":"tok"}`))
			return
		}
		http.Error(w, `{"message":"tag:unowned is not permitted"}`, http.StatusForbidden)
	}))
	defer errSrv.Close()
	tailscaleAPIBase = errSrv.URL
	if _, err := MintTailscaleOAuthKey("cid", "sec", "tag:unowned", true); err == nil || !strings.Contains(err.Error(), "Auth Keys write scope") {
		t.Fatalf("expected scope/tag guidance on HTTP 403, got: %v", err)
	}
	tailscaleAPIBase = srv.URL

	// parseTailscaleServeStatusJSON & target port matching
	serveJSON := []byte(`{
		"TCP": {"443": {"HTTPS": true}},
		"Web": {
			"mbu-a2.tail32f559.ts.net:443": {
				"Handlers": {"/": {"Proxy": "http://127.0.0.1:8090"}}
			}
		}
	}`)
	enabled, u := parseTailscaleServeStatusJSON(serveJSON)
	if !enabled || u != "https://mbu-a2.tail32f559.ts.net/" {
		t.Fatalf("parseTailscaleServeStatusJSON = (%v, %q), want (true, https://mbu-a2.tail32f559.ts.net/)", enabled, u)
	}
	for _, matchAddr := range []string{"127.0.0.1:8090", "0.0.0.0:8090", ":8090", "localhost:8090", "[::]:8090", "http://127.0.0.1:8090"} {
		if en, got := parseTailscaleServeStatusJSONForTarget(serveJSON, matchAddr); !en || got != "https://mbu-a2.tail32f559.ts.net/" {
			t.Fatalf("parseTailscaleServeStatusJSONForTarget(%q) = (%v, %q), want match", matchAddr, en, got)
		}
	}
	for _, mismatchAddr := range []string{"127.0.0.1:18090", ":9090", "0.0.0.0:8091", "localhost:8080", "10.0.0.5:8090"} {
		if en, got := parseTailscaleServeStatusJSONForTarget(serveJSON, mismatchAddr); en || got != "" {
			t.Fatalf("parseTailscaleServeStatusJSONForTarget(%q) = (%v, %q), want no match", mismatchAddr, en, got)
		}
	}
	// Static/non-proxy Serve handler must not match a target daemon listenAddr
	staticJSON := []byte(`{
		"Web": {
			"mbu-a2.tail32f559.ts.net:443": {
				"Handlers": {"/": {"Path": "/srv/www"}}
			}
		}
	}`)
	if en, got := parseTailscaleServeStatusJSONForTarget(staticJSON, "127.0.0.1:8090"); en || got != "" {
		t.Fatalf("expected non-proxy Serve handler not to match target, got (%v, %q)", en, got)
	}
	// Empty target passed to TailscaleServeStatusForTarget fails closed
	if en, got := TailscaleServeStatusForTarget(""); en || got != "" {
		t.Fatalf("TailscaleServeStatusForTarget(\"\") = (%v, %q), want (false, \"\")", en, got)
	}
	if en, u := parseTailscaleServeStatusJSON([]byte(`{}`)); en || u != "" {
		t.Fatalf("expected disabled serve status for {}, got (%v, %q)", en, u)
	}
}

func TestConvertSnapshot(t *testing.T) {
	// Reject empty/invalid snapshot names even without qemu-img
	if err := ConvertSnapshot("/tmp/a.qcow2", "", "/tmp/b.qcow2"); err == nil {
		t.Fatalf("expected error for empty snapshot name")
	}
	if err := ConvertSnapshot("/tmp/a.qcow2", "bad,name", "/tmp/b.qcow2"); err == nil {
		t.Fatalf("expected error for comma in snapshot name")
	}

	if _, err := exec.LookPath("qemu-img"); err != nil {
		t.Skip("qemu-img not available")
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "src.qcow2")
	dst := filepath.Join(dir, "branch.qcow2")
	if err := CreateBlankDisk(src, 1); err != nil {
		t.Fatalf("CreateBlankDisk: %v", err)
	}
	if err := CreateOfflineSnapshot(src, "snap-clean"); err != nil {
		t.Fatalf("CreateOfflineSnapshot: %v", err)
	}
	if err := ConvertSnapshot(src, "snap-clean", dst); err != nil {
		t.Fatalf("ConvertSnapshot: %v", err)
	}
	st, err := os.Stat(dst)
	if err != nil {
		t.Fatalf("stat branched qcow2: %v", err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("expected branched qcow2 mode 0600, got %o", st.Mode().Perm())
	}
	info, err := InspectDisk(dst)
	if err != nil || info.Format != "qcow2" {
		t.Fatalf("InspectDisk branched qcow2 failed: info=%+v err=%v", info, err)
	}
}

func TestQMPClientEjectScreendumpAndSendKey(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "qmp-devbox.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	defer ln.Close()

	type recorded struct {
		Execute   string
		Arguments map[string]any
	}
	var (
		mu   sync.Mutex
		reqs []recorded
	)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				_, _ = c.Write([]byte(`{"QMP":{"version":{"qemu":{"major":9,"minor":2,"micro":0}},"capabilities":[]}}` + "\n"))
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
					mu.Lock()
					reqs = append(reqs, recorded{Execute: req.Execute, Arguments: req.Arguments})
					mu.Unlock()
					if req.Execute == "blockdev-open-tray" && req.Arguments["id"] == "missing-dev" {
						_, _ = c.Write([]byte(`{"error":{"class":"DeviceNotFound","desc":"Device 'missing-dev' not found"}}` + "\n"))
						continue
					}
					_, _ = c.Write([]byte(`{"return":{}}` + "\n"))
				}
			}(conn)
		}
	}()

	c, err := DialQMP(sock, 2*time.Second)
	if err != nil {
		t.Fatalf("DialQMP: %v", err)
	}
	defer c.Close()

	if err := c.EjectCDROM(""); err == nil {
		t.Fatalf("expected error for empty device ID")
	}
	if err := c.EjectCDROM("missing-dev"); err == nil || !strings.Contains(err.Error(), "DeviceNotFound") {
		t.Fatalf("expected DeviceNotFound error, got %v", err)
	}
	if err := c.EjectCDROM(SeedCDROMDeviceID); err != nil {
		t.Fatalf("EjectCDROM: %v", err)
	}
	if err := c.Screendump(""); err == nil {
		t.Fatalf("expected error for empty screendump path")
	}
	if err := c.Screendump("/tmp/vm-screen.ppm"); err != nil {
		t.Fatalf("Screendump: %v", err)
	}
	if err := c.SendKey(nil); err == nil {
		t.Fatalf("expected error for empty key slice")
	}
	if err := c.SendKey([]string{"ctrl", " "}); err == nil {
		t.Fatalf("expected error for blank key entry")
	}
	if err := c.SendKey([]string{"ctrl", "alt", "del"}); err != nil {
		t.Fatalf("SendKey: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	// Filter out qmp_capabilities and failed missing-dev open-tray
	var got []recorded
	for _, r := range reqs {
		if r.Execute == "qmp_capabilities" || (r.Execute == "blockdev-open-tray" && r.Arguments["id"] == "missing-dev") {
			continue
		}
		got = append(got, r)
	}
	if len(got) != 4 {
		t.Fatalf("expected 4 QMP calls (open-tray, remove-medium, screendump, send-key), got %d: %+v", len(got), got)
	}
	if got[0].Execute != "blockdev-open-tray" || got[0].Arguments["id"] != SeedCDROMDeviceID || got[0].Arguments["force"] != true {
		t.Fatalf("unexpected blockdev-open-tray call: %+v", got[0])
	}
	if got[1].Execute != "blockdev-remove-medium" || got[1].Arguments["id"] != SeedCDROMDeviceID {
		t.Fatalf("unexpected blockdev-remove-medium call: %+v", got[1])
	}
	if got[2].Execute != "screendump" || got[2].Arguments["filename"] != "/tmp/vm-screen.ppm" {
		t.Fatalf("unexpected screendump call: %+v", got[2])
	}
	if got[3].Execute != "send-key" {
		t.Fatalf("unexpected send-key call: %+v", got[3])
	}
	rawKeys, ok := got[3].Arguments["keys"].([]any)
	if !ok || len(rawKeys) != 3 {
		t.Fatalf("unexpected send-key payload: %+v", got[3].Arguments)
	}
	for i, wantKey := range []string{"ctrl", "alt", "del"} {
		entry, _ := rawKeys[i].(map[string]any)
		if entry["type"] != "qcode" || entry["data"] != wantKey {
			t.Fatalf("send-key[%d] = %+v, want qcode/%s", i, entry, wantKey)
		}
	}
}

func TestResolveVMPathsTmpfsSecrets(t *testing.T) {
	// Verify ResolveVMPaths puts SeedISO and BootstrapFile under RunDir (tmpfs)
	paths := ResolveVMPaths("/var/lib/omamox/vms/vm1", "/run/user/1000/omamox/vms/vm1")
	if paths.SeedISO != "/run/user/1000/omamox/vms/vm1/seed.iso" {
		t.Fatalf("SeedISO = %q, want under RunDir", paths.SeedISO)
	}
	if paths.BootstrapFile != "/run/user/1000/omamox/vms/vm1/bootstrap.json" {
		t.Fatalf("BootstrapFile = %q, want under RunDir", paths.BootstrapFile)
	}
}

func TestValidateCustomCloudInitAndSeedMerging(t *testing.T) {
	// Empty / whitespace
	if kind, norm, err := ValidateCustomCloudInit("  \r\n\t "); err != nil || kind != "" || norm != "" {
		t.Fatalf("empty cloud-init = (%q, %q, %v)", kind, norm, err)
	}

	// Valid #cloud-config with CRLF
	kind, norm, err := ValidateCustomCloudInit("#cloud-config\r\npackages:\r\n  - ripgrep")
	if err != nil || kind != "cloud-config" || norm != "#cloud-config\npackages:\n  - ripgrep\n" {
		t.Fatalf("cloud-config = (%q, %q, %v)", kind, norm, err)
	}

	// Valid #! script with CRLF
	kind, norm, err = ValidateCustomCloudInit("#!/bin/bash\r\necho hello")
	if err != nil || kind != "script" || norm != "#!/bin/bash\necho hello\n" {
		t.Fatalf("script = (%q, %q, %v)", kind, norm, err)
	}

	// Invalid payloads
	for _, bad := range []string{
		"packages:\n  - vim\n",
		"#cloud-config-extra\nfoo: bar\n",
		"#!\necho no interpreter\n",
		"#!/bin/bash\nnull\x00byte\n",
		"#cloud-config\n" + strings.Repeat("a", maxCustomCloudInitBytes),
	} {
		if _, _, err := ValidateCustomCloudInit(bad); err == nil {
			t.Errorf("expected ValidateCustomCloudInit error for %q", bad[:min(len(bad), 32)])
		}
	}

	// #cloud-config renders RFC 2046 multipart/mixed parseable by stdlib mime/multipart
	customYAML := "#cloud-config\n# ==OMAMOX-decoy==\npackages:\n  - ripgrep\n  - jq\n"
	ud := buildCloudInitUserData(ProvisionOptions{
		Hostname:        "devbox-1",
		Username:        "omarchy",
		CustomCloudInit: customYAML,
	})
	msg, err := mail.ReadMessage(strings.NewReader(ud))
	if err != nil {
		t.Fatalf("mail.ReadMessage on multipart user-data: %v\n%s", err, ud)
	}
	mediaType, params, err := mime.ParseMediaType(msg.Header.Get("Content-Type"))
	if err != nil || mediaType != "multipart/mixed" || params["boundary"] == "" {
		t.Fatalf("unexpected multipart Content-Type: %q err=%v", msg.Header.Get("Content-Type"), err)
	}
	mr := multipart.NewReader(msg.Body, params["boundary"])
	var bodies []string
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("NextPart: %v", err)
		}
		if ct := part.Header.Get("Content-Type"); ct != `text/cloud-config; charset="utf-8"` {
			t.Fatalf("unexpected part Content-Type: %q", ct)
		}
		b, err := io.ReadAll(part)
		if err != nil {
			t.Fatal(err)
		}
		bodies = append(bodies, string(b))
	}
	if len(bodies) != 2 {
		t.Fatalf("expected 2 multipart cloud-config parts, got %d", len(bodies))
	}
	if !strings.HasPrefix(bodies[0], "#cloud-config\n") || !strings.Contains(bodies[0], `hostname: "devbox-1"`) {
		t.Fatalf("unexpected base cloud-config part:\n%s", bodies[0])
	}
	if strings.TrimSpace(bodies[1]) != strings.TrimSpace(customYAML) {
		t.Fatalf("unexpected user cloud-config part:\n%s", bodies[1])
	}

	// #! script places omamox-user-init.sh in seed.iso and invokes it from omamox-provision.sh
	isoPath := filepath.Join(t.TempDir(), "script-seed.iso")
	userScript := "#!/bin/bash\necho custom-init-ran\n"
	if err := WriteSeedISO(isoPath, ProvisionOptions{
		Hostname:        "script-vm",
		Username:        "omarchy",
		CustomCloudInit: userScript,
	}); err != nil {
		t.Fatalf("WriteSeedISO(script): %v", err)
	}
	isoRaw, err := os.ReadFile(isoPath)
	if err != nil {
		t.Fatal(err)
	}
	isoText := string(isoRaw)
	for _, want := range []string{
		"omamox-user-init.sh",
		"echo custom-init-ran",
		"/var/log/omamox-user-init.log",
		`if [ "$FIRST_BOOT" = "true" ] || [ "$FORCE_PROVISION" = "1" ]; then`,
	} {
		if !strings.Contains(isoText, want) {
			t.Fatalf("script seed.iso missing %q", want)
		}
	}

	// BuildProvisionScript embeds base64 fallback for warm-pool QGA claims without CIDATA
	warmScript := BuildProvisionScript(ProvisionOptions{
		Hostname:        "warm-script",
		CustomCloudInit: userScript,
	})
	if !strings.Contains(warmScript, base64.StdEncoding.EncodeToString([]byte(userScript))) {
		t.Fatalf("BuildProvisionScript missing embedded base64 user-init script")
	}

	// WriteSeedISO rejects invalid CustomCloudInit
	if err := WriteSeedISO(filepath.Join(t.TempDir(), "bad.iso"), ProvisionOptions{
		Hostname:        "bad-ci",
		CustomCloudInit: "not-valid-cloud-init",
	}); err == nil {
		t.Fatalf("expected WriteSeedISO to reject invalid CustomCloudInit")
	}
}

func TestPureTailscaleSSHNoForwardAndAcceptRoutes(t *testing.T) {
	noRoutes := false
	opts := ProvisionOptions{
		Hostname:              "dev-pure",
		Username:              "omarchy",
		Password:              "console-pass",
		SSHPublicKeys:         []string{"ssh-ed25519 AAAAshouldnotappear dev@host"},
		Tailscale:             true,
		TailscaleAuthKey:      "tskey-auth-pure123",
		TailscaleSSH:          false, // PureTailscaleSSH must force VM_TS_SSH=true
		PureTailscaleSSH:      true,
		TailscaleAcceptRoutes: &noRoutes,
	}

	ud := buildCloudInitUserData(opts)
	if !strings.Contains(ud, "ssh_pwauth: false") {
		t.Fatalf("PureTailscaleSSH user-data must force ssh_pwauth: false:\n%s", ud)
	}
	if strings.Contains(ud, "ssh_authorized_keys") || strings.Contains(ud, "AAAAshouldnotappear") {
		t.Fatalf("PureTailscaleSSH user-data must omit ssh_authorized_keys:\n%s", ud)
	}

	script := buildProvisionScript(opts)
	for _, want := range []string{
		"VM_PURE_TS_SSH=true",
		"VM_TS_SSH=true",
		"VM_TS_ACCEPT_ROUTES=false",
		"systemctl disable sshd.service sshd.socket",
		"systemctl mask sshd.service sshd.socket",
		"systemctl stop --no-block sshd.service sshd.socket",
		`printf 'VM_TS_ACCEPT_ROUTES=%q\n' "$VM_TS_ACCEPT_ROUTES"`,
		`if [ "${VM_TS_ACCEPT_ROUTES:-true}" = "true" ]; then`,
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("PureTailscaleSSH provision script missing %q:\n%s", want, script)
		}
	}
	// Verify tailscale enroll helper uses --auth-key=file:/etc/omamox/ts.key (never exposes key on cmdline)
	if !strings.Contains(script, "--auth-key=file:/etc/omamox/ts.key") || strings.Contains(script, `--auth-key="$VM_TS_AUTHKEY"`) {
		t.Fatalf("tailscale enroll helper must pass auth key via file:/etc/omamox/ts.key:\n%s", script)
	}
	if strings.Contains(script, "AAAAshouldnotappear") || strings.Contains(script, "systemctl enable sshd.service") {
		t.Fatalf("PureTailscaleSSH provision script must not inject SSH keys or enable sshd:\n%s", script)
	}
	if bashBin, err := exec.LookPath("bash"); err == nil {
		for _, candidate := range []string{
			script,
			BuildProvisionScript(ProvisionOptions{
				Hostname:         "bash-check",
				Tailscale:        true,
				TailscaleAuthKey: "tskey-auth-abc",
				CustomCloudInit:  "#!/bin/bash\necho ok\n",
			}),
		} {
			cmd := exec.Command(bashBin, "-n")
			cmd.Stdin = strings.NewReader(candidate)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("generated provision script failed bash -n: %v\n%s", err, out)
			}
		}
	}

	// BuildArgsWithBoot omits hostfwd -:22 when PureTailscaleSSH or NoSSHForward is true
	dir := t.TempDir()
	paths := ResolveVMPaths(filepath.Join(dir, "data"), filepath.Join(dir, "run"))
	caps := Capabilities{KVM: true}

	pureVM := &model.VM{
		Name:             "pure-box",
		NetworkMode:      "user",
		SSHPort:          22210,
		PureTailscaleSSH: true,
		PortForwards:     []model.PortForward{{Protocol: "tcp", HostIP: "127.0.0.1", HostPort: 3000, GuestPort: 3000}},
	}
	pureArgs := strings.Join(BuildArgsWithBoot(pureVM, paths, BootOptions{}, caps), " ")
	if strings.Contains(pureArgs, ":22210-:22") {
		t.Fatalf("PureTailscaleSSH must omit SSH hostfwd:\n%s", pureArgs)
	}
	if !strings.Contains(pureArgs, "hostfwd=tcp:127.0.0.1:3000-:3000") {
		t.Fatalf("explicit custom port forward should be preserved:\n%s", pureArgs)
	}

	noFwdVM := &model.VM{
		Name:         "nofwd-box",
		NetworkMode:  "user",
		SSHPort:      22211,
		NoSSHForward: true,
	}
	noFwdArgs := strings.Join(BuildArgsWithBoot(noFwdVM, paths, BootOptions{}, caps), " ")
	if strings.Contains(noFwdArgs, ":22211-:22") {
		t.Fatalf("NoSSHForward must omit SSH hostfwd:\n%s", noFwdArgs)
	}

	// Verify HostDefaults JSON & Config.DefaultsPath
	cfg := config.Config{DataDir: "/var/lib/omamox"}
	if cfg.DefaultsPath() != "/var/lib/omamox/defaults.json" {
		t.Fatalf("DefaultsPath() = %q", cfg.DefaultsPath())
	}
	defaults := model.HostDefaults{
		IsolateNetwork:        true,
		PureTailscaleSSH:      true,
		TailscaleAcceptRoutes: false,
		DefaultCloudInit:      "#cloud-config\n",
	}
	raw, err := json.Marshal(defaults)
	if err != nil {
		t.Fatal(err)
	}
	var roundTrip model.HostDefaults
	if err := json.Unmarshal(raw, &roundTrip); err != nil || roundTrip != defaults {
		t.Fatalf("HostDefaults round-trip mismatch: %+v vs %+v (err=%v)", roundTrip, defaults, err)
	}
}

func TestBuildIsolatedLaunchCommandAndFailClosed(t *testing.T) {
	vm := &model.VM{
		Name:           "dev-iso",
		IsolateNetwork: true,
	}
	qemuArgs := []string{"-name", "omamox-dev-iso", "-m", "2048M"}
	hostIPs := []string{"203.0.113.10/29", "203.0.113.11/29", "2001:db8:abcd::5/64", "127.0.0.1", "not-an-ip"}

	// Non-root mode MUST fail closed (systemd user managers ignore IPAddressDeny)
	if _, _, err := BuildHardenedIsolatedLaunchCommand(vm, "/usr/bin/qemu-system-x86_64", qemuArgs, hostIPs, IsolatedLaunchOptions{IsRoot: false, User: "omx-dev-iso"}); err == nil || !strings.Contains(err.Error(), "root") {
		t.Fatalf("expected non-root BuildHardenedIsolatedLaunchCommand to fail closed, got %v", err)
	}

	// Root mode emits hardened system systemd-run service without --user, denying base CIDRs + on-link subnets
	bin, rootArgs, err := BuildHardenedIsolatedLaunchCommand(vm, "/usr/bin/qemu-system-x86_64", qemuArgs, hostIPs, IsolatedLaunchOptions{
		IsRoot:   true,
		UnitName: "omamox-vm-dev-iso.service",
		User:     "omx-dev-iso",
	})
	if err != nil {
		t.Fatalf("BuildHardenedIsolatedLaunchCommand(root): %v", err)
	}
	if bin != "systemd-run" {
		t.Fatalf("bin = %q, want systemd-run", bin)
	}
	if slices.Contains(rootArgs, "--user") {
		t.Fatalf("root isolated launch must omit --user: %v", rootArgs)
	}
	if !slices.Contains(rootArgs, "--collect") {
		t.Fatalf("expected --collect in %v", rootArgs)
	}
	joined := strings.Join(rootArgs, " ")
	for _, want := range []string{
		"--description=Omamox isolated VM dev-iso",
		"0.0.0.0/8",
		"10.0.0.0/8",
		"100.64.0.0/10",
		"127.0.0.0/8",
		"169.254.0.0/16",
		"172.16.0.0/12",
		"192.168.0.0/16",
		"224.0.0.0/4",
		"fc00::/7",
		"fe80::/10",
		"::1/128",
		"203.0.113.8/29",
		"2001:db8:abcd::/64",
		"IPAddressAllow=127.0.0.53/32",
		"-- /usr/bin/qemu-system-x86_64 -name omamox-dev-iso -m 2048M",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("BuildHardenedIsolatedLaunchCommand missing %q in:\n%s", want, joined)
		}
	}
	if strings.Count(joined, "203.0.113.8/29") != 1 {
		t.Fatalf("expected deduplicated subnet CIDR in:\n%s", joined)
	}

	// BuildArgsWithBoot omits SSH hostfwd and port forwards when IsolateNetwork=true
	isoPaths := ResolveVMPaths(filepath.Join(t.TempDir(), "data"), filepath.Join(t.TempDir(), "run"))
	isoArgs := strings.Join(BuildArgsWithBoot(&model.VM{
		Name:           "iso-nofwd",
		NetworkMode:    "user",
		SSHPort:        22215,
		IsolateNetwork: true,
		PortForwards:   []model.PortForward{{Protocol: "tcp", HostIP: "127.0.0.1", HostPort: 8080, GuestPort: 80}},
	}, isoPaths, BootOptions{}, Capabilities{KVM: true}), " ")
	if strings.Contains(isoArgs, "hostfwd=") {
		t.Fatalf("IsolateNetwork VM must not emit hostfwd args:\n%s", isoArgs)
	}

	// LaunchWithBoot fails closed if systemd-run is absent from PATH
	t.Setenv("PATH", t.TempDir())
	dir := t.TempDir()
	paths := ResolveVMPaths(filepath.Join(dir, "data"), filepath.Join(dir, "run"))
	if _, err := LaunchWithBoot(vm, paths, BootOptions{}, Capabilities{QEMUBinary: "/usr/bin/qemu-system-x86_64"}); err == nil || !strings.Contains(err.Error(), "systemd-run") {
		t.Fatalf("expected clear systemd-run error when IsolateNetwork=true and systemd-run missing, got %v", err)
	}

	// Doctor includes systemd BPF network isolation check
	checks := Doctor(t.TempDir())
	foundBPF := false
	for _, c := range checks {
		if strings.Contains(c.Name, "systemd BPF") {
			foundBPF = true
			if os.Geteuid() != 0 && c.OK {
				t.Fatalf("expected systemd BPF doctor check to be !OK when non-root: %+v", c)
			}
		}
	}
	if !foundBPF {
		t.Fatalf("expected systemd BPF isolation check in Doctor(): %+v", checks)
	}
}

func TestHeadlessBuildArgsHardenedIsolationAndDNSDoctor(t *testing.T) {
	dir := t.TempDir()
	paths := ResolveVMPaths(filepath.Join(dir, "vms", "box1"), filepath.Join(dir, "run", "box1"))
	vm := &model.VM{
		Name:           "box1",
		Mode:           model.ModeTiny,
		VCPUs:          8,
		MemoryMB:       16384,
		Headless:       true,
		IsolateNetwork: true,
	}
	args := strings.Join(BuildArgsWithBoot(vm, paths, BootOptions{}, Capabilities{KVM: true}), " ")
	for _, want := range []string{
		"-vga none -display none",
		"-sandbox on,obsolete=deny,elevateprivileges=deny,spawn=deny,resourcecontrol=deny",
		"id=drive0,node-name=disk0",
		"-device virtio-blk-pci,drive=drive0",
	} {
		if !strings.Contains(args, want) {
			t.Fatalf("headless isolated BuildArgsWithBoot missing %q:\n%s", want, args)
		}
	}
	for _, forbid := range []string{"virtio-vga", "-vnc", "qemu-xhci", "usb-tablet", "usb-kbd"} {
		if strings.Contains(args, forbid) {
			t.Fatalf("headless BuildArgsWithBoot must omit %q:\n%s", forbid, args)
		}
	}

	// Non-headless launch fails fast when display device probe reported an error
	_, err := LaunchWithBoot(&model.VM{Name: "gui1"}, paths, BootOptions{}, Capabilities{
		QEMUBinary:     "/usr/bin/qemu-system-x86_64",
		VirtioVGAError: "VGA failed to load (signal: segmentation fault)",
	})
	if err == nil || !strings.Contains(err.Error(), "qemu-full") || !strings.Contains(err.Error(), "--headless") {
		t.Fatalf("expected actionable display preflight error, got: %v", err)
	}

	// Hardened transient service launch command
	opts := IsolatedLaunchOptions{
		IsRoot:        true,
		UnitName:      IsolatedVMUnitName("box1"),
		User:          IsolatedVMUserName("box1"),
		Group:         IsolatedVMUserName("box1"),
		DataDir:       paths.DataDir,
		RunDir:        paths.RunDir,
		ImagesDir:     filepath.Join(dir, "images"),
		KeysDir:       filepath.Join(dir, "keys"),
		DaemonSock:    filepath.Join(dir, "run", "omamoxd.sock"),
		LogFile:       paths.LogFile,
		ReadOnlyPaths: []string{filepath.Join(dir, "extra.iso")},
	}
	bin, hArgs, err := BuildHardenedIsolatedLaunchCommand(vm, "/usr/bin/qemu-system-x86_64", []string{"-name", "omamox-box1"}, []string{"91.99.43.175/32"}, opts)
	if err != nil || bin != "systemd-run" {
		t.Fatalf("BuildHardenedIsolatedLaunchCommand: bin=%q err=%v", bin, err)
	}
	hJoined := strings.Join(hArgs, " ")
	for _, want := range []string{
		"--unit=omamox-vm-box1.service",
		"Type=exec",
		"User=omx-box1",
		"Group=omx-box1",
		"SupplementaryGroups=kvm",
		"Slice=omamox-vms.slice",
		"MemoryMax=18432M",
		"MemorySwapMax=0",
		"TasksMax=512",
		"NoNewPrivileges=yes",
		"ProtectSystem=strict",
		"DevicePolicy=closed",
		"DeviceAllow=/dev/kvm rw",
		"SocketBindDeny=ipv4:tcp",
		"SocketBindDeny=ipv6:tcp",
		"InaccessiblePaths=" + opts.KeysDir,
		"InaccessiblePaths=" + opts.DaemonSock,
		"BindReadOnlyPaths=" + opts.ImagesDir,
		"198.18.0.0/15",
		"240.0.0.0/4",
		"::ffff:0:0/96",
		"64:ff9b::/96",
		"91.99.43.175/32",
		"IPAddressAllow=127.0.0.53/32",
	} {
		if !strings.Contains(hJoined, want) {
			t.Fatalf("hardened isolated launch missing %q:\n%s", want, hJoined)
		}
	}

	// Username truncation stays valid <= 32 chars
	longUser := IsolatedVMUserName("very-long-developer-workstation-name-that-exceeds-limit")
	if len(longUser) > 32 || !strings.HasPrefix(longUser, "omx-") {
		t.Fatalf("unexpected truncated IsolatedVMUserName: %q (len=%d)", longUser, len(longUser))
	}

	// Isolated DNS doctor check
	goodResolv := filepath.Join(dir, "resolv-good.conf")
	_ = os.WriteFile(goodResolv, []byte("nameserver 185.12.64.1\n"), 0o644)
	if c := CheckIsolatedDNS(goodResolv); !c.OK {
		t.Fatalf("expected public DNS to pass CheckIsolatedDNS: %+v", c)
	}
	stubResolv := filepath.Join(dir, "resolv-stub.conf")
	_ = os.WriteFile(stubResolv, []byte("nameserver 127.0.0.53\n"), 0o644)
	if c := CheckIsolatedDNS(stubResolv); !c.OK {
		t.Fatalf("expected 127.0.0.53 stub DNS to pass CheckIsolatedDNS: %+v", c)
	}
	badResolv := filepath.Join(dir, "resolv-bad.conf")
	_ = os.WriteFile(badResolv, []byte("nameserver 100.100.100.100\nnameserver 192.168.1.1\n"), 0o644)
	if c := CheckIsolatedDNS(badResolv); c.OK || !strings.Contains(c.Detail, "100.100.100.100") {
		t.Fatalf("expected MagicDNS-only resolv.conf to warn in CheckIsolatedDNS: %+v", c)
	}
}

func BenchmarkBuildArgs(b *testing.B) {
	dir := b.TempDir()
	paths := ResolveVMPaths(filepath.Join(dir, "data"), filepath.Join(dir, "run"))
	_ = os.MkdirAll(paths.DataDir, 0o700)
	_ = os.MkdirAll(paths.RunDir, 0o700)
	_ = os.WriteFile(paths.OVMFVarsQCOW2, []byte("vars"), 0o644)
	_ = os.WriteFile(paths.SeedISO, []byte("seed"), 0o600)
	vm := &model.VM{
		Name:        "bench",
		Mode:        model.ModeTiny,
		TinyMode:    true,
		VCPUs:       2,
		MemoryMB:    2048,
		UEFI:        true,
		NetworkMode: "user",
		SSHPort:     22200,
	}
	caps := Capabilities{KVM: true, OVMFCodePath: "/usr/share/edk2/x64/OVMF_CODE.4m.fd"}
	boot := BootOptions{KernelPath: "/boot/vmlinuz-linux", InitrdPath: "/boot/initramfs.img", KernelArgs: "root=/dev/vda2 rw"}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = BuildArgsWithBoot(vm, paths, boot, caps)
	}
}

func BenchmarkDetectCached(b *testing.B) {
	_ = Detect() // warm cache
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = Detect()
	}
}

func BenchmarkCopyFile(b *testing.B) {
	dir := b.TempDir()
	src := filepath.Join(dir, "template.bin")
	// 1 MiB template (representative of OVMF_VARS / small qcow2 overlay)
	if err := os.WriteFile(src, make([]byte, 1<<20), 0o644); err != nil {
		b.Fatal(err)
	}
	dst := filepath.Join(dir, "copy.bin")
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := CopyFile(src, dst); err != nil {
			b.Fatal(err)
		}
	}
}
