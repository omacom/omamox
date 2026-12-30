package qemu

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"syscall"
	"time"
)

// QMPClient talks QEMU Machine Protocol over a Unix domain socket.
type QMPClient struct {
	conn net.Conn
	rd   *bufio.Reader
}

type qmpCommand struct {
	Execute   string `json:"execute"`
	Arguments any    `json:"arguments,omitempty"`
}

type qmpResponse struct {
	QMP    json.RawMessage `json:"QMP,omitempty"`
	Return json.RawMessage `json:"return,omitempty"`
	Error  *struct {
		Class string `json:"class"`
		Desc  string `json:"desc"`
	} `json:"error,omitempty"`
	Event string `json:"event,omitempty"`
}

// DialQMP connects to a QEMU QMP Unix socket and completes capability negotiation.
func DialQMP(sockPath string, timeout time.Duration) (*QMPClient, error) {
	if timeout <= 0 {
		timeout = 3 * time.Second
	}
	deadline := time.Now().Add(timeout)
	conn, err := net.DialTimeout("unix", sockPath, timeout)
	// QEMU serves one client at a time and lets few wait: more are refused with EAGAIN
	for errors.Is(err, syscall.EAGAIN) {
		if !time.Now().Before(deadline) {
			return nil, fmt.Errorf("%w: %w", os.ErrDeadlineExceeded, err)
		}
		time.Sleep(10 * time.Millisecond)
		conn, err = net.DialTimeout("unix", sockPath, timeout)
	}
	if err != nil {
		return nil, err
	}
	_ = conn.SetDeadline(deadline)

	c := &QMPClient{
		conn: conn,
		rd:   bufio.NewReader(conn),
	}

	// Read QMP greeting banner
	if _, err := c.readMessage(); err != nil {
		conn.Close()
		return nil, fmt.Errorf("qmp greeting: %w", err)
	}

	// Complete capability negotiation
	if _, err := c.Execute("qmp_capabilities", nil); err != nil {
		conn.Close()
		return nil, fmt.Errorf("qmp_capabilities: %w", err)
	}
	return c, nil
}

func (c *QMPClient) Close() error {
	return c.conn.Close()
}

// SetDeadline updates the read/write deadline on the underlying QMP socket connection.
func (c *QMPClient) SetDeadline(t time.Time) error {
	return c.conn.SetDeadline(t)
}

func (c *QMPClient) readMessage() (*qmpResponse, error) {
	line, err := c.rd.ReadBytes('\n')
	if err != nil {
		return nil, err
	}
	var msg qmpResponse
	if err := json.Unmarshal(line, &msg); err != nil {
		return nil, err
	}
	return &msg, nil
}

// Execute runs a QMP command and skips any asynchronous events until a reply arrives.
func (c *QMPClient) Execute(cmd string, args any) (json.RawMessage, error) {
	payload, err := json.Marshal(qmpCommand{Execute: cmd, Arguments: args})
	if err != nil {
		return nil, err
	}
	payload = append(payload, '\n')
	if _, err := c.conn.Write(payload); err != nil {
		return nil, err
	}
	for {
		msg, err := c.readMessage()
		if err != nil {
			return nil, err
		}
		if msg.Event != "" {
			continue
		}
		if msg.Error != nil {
			return nil, fmt.Errorf("qmp %s (%s): %s", cmd, msg.Error.Class, msg.Error.Desc)
		}
		return msg.Return, nil
	}
}

// Status returns the QEMU runstate string (e.g. "running", "paused", "shutdown").
func (c *QMPClient) Status() (string, error) {
	raw, err := c.Execute("query-status", nil)
	if err != nil {
		return "", err
	}
	var res struct {
		Running bool   `json:"running"`
		Status  string `json:"status"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return "", err
	}
	return res.Status, nil
}

// SystemPowerdown sends an ACPI power button event for graceful shutdown.
func (c *QMPClient) SystemPowerdown() error {
	_, err := c.Execute("system_powerdown", nil)
	return err
}

// SystemReset performs a hard reset inside QEMU.
func (c *QMPClient) SystemReset() error {
	_, err := c.Execute("system_reset", nil)
	return err
}

// Quit immediately exits the QEMU process cleanly.
func (c *QMPClient) Quit() error {
	_, err := c.Execute("quit", nil)
	return err
}

// Pause pauses vCPU execution.
func (c *QMPClient) Pause() error {
	_, err := c.Execute("stop", nil)
	return err
}

// Resume resumes a paused VM.
func (c *QMPClient) Resume() error {
	_, err := c.Execute("cont", nil)
	return err
}

// EjectCDROM opens the tray and removes the backing medium from a removable CD-ROM device live.
func (c *QMPClient) EjectCDROM(deviceID string) error {
	deviceID = strings.TrimSpace(deviceID)
	if deviceID == "" {
		return errors.New("cdrom device ID is required")
	}
	if _, err := c.Execute("blockdev-open-tray", map[string]any{
		"id":    deviceID,
		"force": true,
	}); err != nil {
		return err
	}
	_, err := c.Execute("blockdev-remove-medium", map[string]any{
		"id": deviceID,
	})
	return err
}

// Screendump captures the VM's primary display framebuffer to path.
func (c *QMPClient) Screendump(path string) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return errors.New("screendump path is required")
	}
	_, err := c.Execute("screendump", map[string]any{
		"filename": path,
	})
	return err
}

// SendKey injects a simultaneous key combination into the guest using QKeyCode names.
func (c *QMPClient) SendKey(keys []string) error {
	return c.SendKeyHold(keys, 0)
}

// SendKeyHold is SendKey with a hold time per key, or QEMU's default (100 ms) when hold is 0.
// QEMU waits that long after each press and each release, and queues what comes in meanwhile.
func (c *QMPClient) SendKeyHold(keys []string, hold time.Duration) error {
	if len(keys) == 0 {
		return errors.New("at least one key is required")
	}
	entries := make([]map[string]string, 0, len(keys))
	for _, k := range keys {
		k = strings.TrimSpace(k)
		if k == "" {
			return errors.New("key name must not be empty")
		}
		entries = append(entries, map[string]string{
			"type": "qcode",
			"data": k,
		})
	}
	args := map[string]any{"keys": entries}
	if hold > 0 {
		args["hold-time"] = hold.Milliseconds()
	}
	_, err := c.Execute("send-key", args)
	return err
}

// MouseAbsMax is the maximum absolute coordinate value for QEMU usb-tablet input events (0..32767).
const MouseAbsMax = 32767

// InputEvent represents a single QMP input-send-event entry.
type InputEvent struct {
	Type string `json:"type"`
	Data any    `json:"data"`
}

// MouseMoveEvent builds an absolute pointer axis event ("x" or "y") clamped to 0..32767.
func MouseMoveEvent(axis string, value int) InputEvent {
	return InputEvent{
		Type: "abs",
		Data: map[string]any{
			"axis":  axis,
			"value": max(0, min(MouseAbsMax, value)),
		},
	}
}

// MouseButtonEvent builds a pointer button event ("left", "middle", "right", "wheel-up", "wheel-down").
func MouseButtonEvent(button string, down bool) InputEvent {
	return InputEvent{
		Type: "btn",
		Data: map[string]any{
			"button": button,
			"down":   down,
		},
	}
}

// SendMouseEvent injects one or more input events via QMP input-send-event.
func (c *QMPClient) SendMouseEvent(events []InputEvent) error {
	if len(events) == 0 {
		return errors.New("at least one input event is required")
	}
	_, err := c.Execute("input-send-event", map[string]any{
		"events": events,
	})
	return err
}

// MouseMove moves the usb-tablet absolute pointer to (x, y) in 0..32767.
func (c *QMPClient) MouseMove(x, y int) error {
	return c.SendMouseEvent([]InputEvent{
		MouseMoveEvent("x", x),
		MouseMoveEvent("y", y),
	})
}

// MouseButton presses or releases a mouse button via QMP input-send-event.
func (c *QMPClient) MouseButton(button string, down bool) error {
	btn := strings.ToLower(strings.TrimSpace(button))
	switch btn {
	case "left", "middle", "right", "wheel-up", "wheel-down":
	default:
		return fmt.Errorf("unsupported mouse button %q", button)
	}
	return c.SendMouseEvent([]InputEvent{MouseButtonEvent(btn, down)})
}

// HMP executes a Human Monitor Protocol command through QMP (useful for live savevm/loadvm/delvm).
func (c *QMPClient) HMP(commandLine string) (string, error) {
	// Live snapshots can take longer than 3s while flushing RAM to qcow2.
	_ = c.conn.SetDeadline(time.Now().Add(60 * time.Second))
	raw, err := c.Execute("human-monitor-command", map[string]string{
		"command-line": commandLine,
	})
	if err != nil {
		return "", err
	}
	var out string
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", err
	}
	trimmed := strings.TrimSpace(out)
	if strings.HasPrefix(strings.ToLower(trimmed), "error") {
		return out, errors.New(trimmed)
	}
	return trimmed, nil
}

// hmpExpectEmpty runs an HMP command that returns empty output on success.
func (c *QMPClient) hmpExpectEmpty(commandLine string) error {
	out, err := c.HMP(commandLine)
	if err != nil {
		return err
	}
	if strings.TrimSpace(out) != "" {
		return errors.New(strings.TrimSpace(out))
	}
	return nil
}

// SaveVM creates a live RAM + disk snapshot on a running VM's qcow2 disk.
func (c *QMPClient) SaveVM(name string) error { return c.hmpExpectEmpty("savevm " + name) }

// LoadVM restores a snapshot into a running VM.
func (c *QMPClient) LoadVM(name string) error { return c.hmpExpectEmpty("loadvm " + name) }

// DelVM deletes a snapshot from a running VM's qcow2 disk.
func (c *QMPClient) DelVM(name string) error { return c.hmpExpectEmpty("delvm " + name) }

// SnapshotDiskInternal creates an internal disk-only qcow2 snapshot on a running VM's
// block device (e.g. "disk0") without dumping guest RAM.
func (c *QMPClient) SnapshotDiskInternal(device, name string) error {
	device = strings.TrimSpace(device)
	name = strings.TrimSpace(name)
	if device == "" || name == "" {
		return errors.New("device and snapshot name are required")
	}
	_ = c.conn.SetDeadline(time.Now().Add(60 * time.Second))
	_, err := c.Execute("blockdev-snapshot-internal-sync", map[string]string{
		"device": device,
		"name":   name,
	})
	return err
}

// DeleteDiskSnapshotInternal deletes an internal disk-only qcow2 snapshot on a running VM's block device.
func (c *QMPClient) DeleteDiskSnapshotInternal(device, name string) error {
	device = strings.TrimSpace(device)
	name = strings.TrimSpace(name)
	if device == "" || name == "" {
		return errors.New("device and snapshot name are required")
	}
	_ = c.conn.SetDeadline(time.Now().Add(60 * time.Second))
	_, err := c.Execute("blockdev-snapshot-delete-internal-sync", map[string]string{
		"device": device,
		"name":   name,
	})
	return err
}
