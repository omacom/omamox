package manager

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"omamox/internal/model"
	"omamox/internal/qemu"
)

const (
	defaultRecordFPS = 10
	minRecordFPS     = 1
	maxRecordFPS     = 30
	typeKeyHold      = 10 * time.Millisecond
	typeKeyBatch     = 50
	maxPPMDimension  = 16384
	maxPPMPixels     = 64 * 1024 * 1024
)

var recordingTimestampSuffixRe = regexp.MustCompile(`-\d{8}-\d{6}\.mp4$`)

// validQKeyCodes is the allowlist of QEMU QKeyCode tokens accepted by QMP send-key.
var validQKeyCodes = map[string]struct{}{
	// Letters
	"a": {}, "b": {}, "c": {}, "d": {}, "e": {}, "f": {}, "g": {}, "h": {}, "i": {}, "j": {},
	"k": {}, "l": {}, "m": {}, "n": {}, "o": {}, "p": {}, "q": {}, "r": {}, "s": {}, "t": {},
	"u": {}, "v": {}, "w": {}, "x": {}, "y": {}, "z": {},
	// Digits
	"0": {}, "1": {}, "2": {}, "3": {}, "4": {}, "5": {}, "6": {}, "7": {}, "8": {}, "9": {},
	// Modifiers
	"shift": {}, "shift_r": {}, "alt": {}, "alt_r": {}, "ctrl": {}, "ctrl_r": {},
	"meta_l": {}, "meta_r": {},
	// Navigation & editing
	"ret": {}, "tab": {}, "spc": {}, "backspace": {}, "esc": {}, "delete": {}, "insert": {},
	"home": {}, "end": {}, "pgup": {}, "pgdn": {}, "up": {}, "down": {}, "left": {}, "right": {},
	"caps_lock": {}, "num_lock": {}, "scroll_lock": {}, "sysrq": {}, "print": {}, "pause": {}, "menu": {},
	// Function keys
	"f1": {}, "f2": {}, "f3": {}, "f4": {}, "f5": {}, "f6": {}, "f7": {}, "f8": {},
	"f9": {}, "f10": {}, "f11": {}, "f12": {}, "f13": {}, "f14": {}, "f15": {}, "f16": {},
	"f17": {}, "f18": {}, "f19": {}, "f20": {}, "f21": {}, "f22": {}, "f23": {}, "f24": {},
	// Punctuation
	"minus": {}, "equal": {}, "bracket_left": {}, "bracket_right": {}, "semicolon": {},
	"apostrophe": {}, "grave_accent": {}, "backslash": {}, "comma": {}, "dot": {}, "slash": {}, "less": {},
	// Keypad
	"kp_0": {}, "kp_1": {}, "kp_2": {}, "kp_3": {}, "kp_4": {},
	"kp_5": {}, "kp_6": {}, "kp_7": {}, "kp_8": {}, "kp_9": {},
	"kp_enter": {}, "kp_add": {}, "kp_subtract": {}, "kp_multiply": {}, "kp_divide": {},
	"kp_decimal": {}, "kp_comma": {}, "kp_equals": {},
}

var qKeyCodeAliases = map[string]string{
	"enter":  "ret",
	"return": "ret",
	"space":  "spc",
	"escape": "esc",
	"super":  "meta_l",
	"meta":   "meta_l",
	"del":    "delete",
	"bs":     "backspace",
}

type vmRecorder struct {
	mu       sync.Mutex
	status   model.RecordingStatus
	stopCh   chan struct{}
	doneCh   chan struct{}
	stopOnce sync.Once
}

func (r *vmRecorder) stop() {
	r.stopOnce.Do(func() {
		close(r.stopCh)
	})
}

func (r *vmRecorder) snapshot() model.RecordingStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	return cloneRecordingStatus(r.status)
}

func cloneRecordingStatus(st model.RecordingStatus) model.RecordingStatus {
	cp := st
	if st.StartedAt != nil {
		t := *st.StartedAt
		cp.StartedAt = &t
	}
	if st.FinishedAt != nil {
		t := *st.FinishedAt
		cp.FinishedAt = &t
	}
	return cp
}

func (m *Manager) lookPathFFmpeg() (string, error) {
	if m.ops.lookPathFFmpeg != nil {
		return m.ops.lookPathFFmpeg()
	}
	return exec.LookPath("ffmpeg")
}

func (m *Manager) runningVMPathsForQMP(name string) (qemu.VMPaths, error) {
	unlock := m.lockVM(name)
	defer unlock()

	vm, err := m.store.GetVM(name)
	if err != nil {
		return qemu.VMPaths{}, err
	}
	vm = m.reconcileAndPublishLocked(vm)
	if vm.State != model.StateRunning && vm.State != model.StatePaused {
		return qemu.VMPaths{}, fmt.Errorf("%w: vm %q is not running (state=%s)", ErrConflict, name, vm.State)
	}
	return m.vmPathsFor(vm), nil
}

// ScreenshotVM captures the VM's display framebuffer via QMP screendump,
// decodes the binary P6 PPM in pure Go stdlib, and returns PNG bytes.
func (m *Manager) ScreenshotVM(name string) ([]byte, error) {
	paths, err := m.runningVMPathsForQMP(name)
	if err != nil {
		return nil, err
	}

	tmpFile, err := os.CreateTemp(paths.RunDir, ".screendump-*.ppm")
	if err != nil {
		return nil, fmt.Errorf("create temp screendump file: %w", err)
	}
	tmpPath := tmpFile.Name()
	_ = tmpFile.Close()
	defer os.Remove(tmpPath)

	qmp, err := qemu.DialQMP(paths.QMPSock, 3*time.Second)
	if err != nil {
		return nil, fmt.Errorf("connect qmp for screenshot: %w", err)
	}
	dumpErr := qmp.Screendump(tmpPath)
	_ = qmp.Close()
	if dumpErr != nil {
		return nil, fmt.Errorf("qmp screendump: %w", dumpErr)
	}

	ppmBytes, err := os.ReadFile(tmpPath)
	if err != nil {
		return nil, fmt.Errorf("read screendump ppm: %w", err)
	}
	img, err := decodePPM(ppmBytes)
	if err != nil {
		return nil, fmt.Errorf("decode screendump ppm: %w", err)
	}

	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, fmt.Errorf("encode screenshot png: %w", err)
	}
	return buf.Bytes(), nil
}

// SendKeysVM validates QKeyCode tokens and injects them into a running VM via QMP send-key.
// If no element contains '-', all elements are sent together as one simultaneous key chord.
// If any element contains '-' (e.g. "ctrl-alt-delete" or "shift-a"), each element is split
// on '-' and sent in sequence as its own chord.
func (m *Manager) SendKeysVM(name string, keys []string) error {
	chords, err := parseKeyChords(keys)
	if err != nil {
		return err
	}
	paths, err := m.runningVMPathsForQMP(name)
	if err != nil {
		return err
	}
	defer m.lockKeyboard(name)()
	return sendQMPKeyChords(paths.QMPSock, chords, 0)
}

// TypeTextVM translates printable ASCII text (plus newline and tab) into QKeyCode chords
// and sends them sequentially into a running VM via QMP send-key.
func (m *Manager) TypeTextVM(name string, text string) error {
	if text == "" {
		return fmt.Errorf("%w: text is required", ErrInvalid)
	}
	chords, err := textToQKeyChords(text)
	if err != nil {
		return err
	}
	paths, err := m.runningVMPathsForQMP(name)
	if err != nil {
		return err
	}
	defer m.lockKeyboard(name)()
	return typeQMPKeyChords(paths.QMPSock, chords)
}

// lockKeyboard keeps keys sent to a VM while text is typed from landing inside that text.
// It doesn't hold up other work on the VM: the name can't be a VM's.
func (m *Manager) lockKeyboard(name string) func() {
	return m.lockVM("keys:" + name)
}

// typeQMPKeyChords sends chords no faster than QEMU types them. Its key queue is limited, and
// a full queue drops releases too, which leaves a key held down in the guest. QEMU also serves
// one QMP client at a time, so the connection is closed while a batch is typed.
func typeQMPKeyChords(qmpSock string, chords [][]string) error {
	for batch := range slices.Chunk(chords, typeKeyBatch) {
		if err := sendQMPKeyChords(qmpSock, batch, typeKeyHold); err != nil {
			return err
		}
		keys := 0
		for _, chord := range batch {
			keys += len(chord)
		}
		time.Sleep(time.Duration(2*keys) * typeKeyHold)
	}
	return nil
}

func sendQMPKeyChords(qmpSock string, chords [][]string, hold time.Duration) error {
	timeout := 5 * time.Second
	if extra := time.Duration(len(chords)) * 50 * time.Millisecond; extra > timeout {
		timeout = extra
	}
	qmp, err := qemu.DialQMP(qmpSock, timeout)
	if err != nil {
		return fmt.Errorf("connect qmp for send-key: %w", err)
	}
	defer qmp.Close()

	for _, chord := range chords {
		if err := qmp.SendKeyHold(chord, hold); err != nil {
			return fmt.Errorf("qmp send-key %v: %w", chord, err)
		}
	}
	return nil
}

func normalizeQKeyCode(raw string) (string, error) {
	tok := strings.ToLower(strings.TrimSpace(raw))
	if tok == "" {
		return "", fmt.Errorf("%w: empty key token", ErrInvalid)
	}
	if mapped, ok := qKeyCodeAliases[tok]; ok {
		tok = mapped
	}
	if _, ok := validQKeyCodes[tok]; !ok {
		return "", fmt.Errorf("%w: unsupported QKeyCode %q", ErrInvalid, raw)
	}
	return tok, nil
}

func parseKeyChords(keys []string) ([][]string, error) {
	if len(keys) == 0 {
		return nil, fmt.Errorf("%w: at least one key is required", ErrInvalid)
	}
	hasChordSyntax := false
	for _, k := range keys {
		if strings.Contains(k, "-") {
			hasChordSyntax = true
			break
		}
	}
	if !hasChordSyntax {
		chord := make([]string, 0, len(keys))
		for _, k := range keys {
			norm, err := normalizeQKeyCode(k)
			if err != nil {
				return nil, err
			}
			chord = append(chord, norm)
		}
		return [][]string{chord}, nil
	}

	chords := make([][]string, 0, len(keys))
	for _, item := range keys {
		parts := strings.Split(strings.TrimSpace(item), "-")
		chord := make([]string, 0, len(parts))
		for _, p := range parts {
			norm, err := normalizeQKeyCode(p)
			if err != nil {
				return nil, err
			}
			chord = append(chord, norm)
		}
		chords = append(chords, chord)
	}
	return chords, nil
}

func textToQKeyChords(text string) ([][]string, error) {
	normalized := strings.ReplaceAll(text, "\r\n", "\n")
	chords := make([][]string, 0, len(normalized))
	for _, r := range normalized {
		chord, ok := runeToQKeyChord(r)
		if !ok {
			return nil, fmt.Errorf("%w: unsupported character %q in text (printable ASCII, tab, and newline only)", ErrInvalid, r)
		}
		chords = append(chords, chord)
	}
	return chords, nil
}

func runeToQKeyChord(r rune) ([]string, bool) {
	if r >= 'a' && r <= 'z' {
		return []string{string(r)}, true
	}
	if r >= 'A' && r <= 'Z' {
		return []string{"shift", string(r - 'A' + 'a')}, true
	}
	if r >= '0' && r <= '9' {
		return []string{string(r)}, true
	}
	switch r {
	case ' ':
		return []string{"spc"}, true
	case '\n', '\r':
		return []string{"ret"}, true
	case '\t':
		return []string{"tab"}, true
	case '-':
		return []string{"minus"}, true
	case '=':
		return []string{"equal"}, true
	case '[':
		return []string{"bracket_left"}, true
	case ']':
		return []string{"bracket_right"}, true
	case ';':
		return []string{"semicolon"}, true
	case '\'':
		return []string{"apostrophe"}, true
	case '`':
		return []string{"grave_accent"}, true
	case '\\':
		return []string{"backslash"}, true
	case ',':
		return []string{"comma"}, true
	case '.':
		return []string{"dot"}, true
	case '/':
		return []string{"slash"}, true
	case '!':
		return []string{"shift", "1"}, true
	case '@':
		return []string{"shift", "2"}, true
	case '#':
		return []string{"shift", "3"}, true
	case '$':
		return []string{"shift", "4"}, true
	case '%':
		return []string{"shift", "5"}, true
	case '^':
		return []string{"shift", "6"}, true
	case '&':
		return []string{"shift", "7"}, true
	case '*':
		return []string{"shift", "8"}, true
	case '(':
		return []string{"shift", "9"}, true
	case ')':
		return []string{"shift", "0"}, true
	case '_':
		return []string{"shift", "minus"}, true
	case '+':
		return []string{"shift", "equal"}, true
	case '{':
		return []string{"shift", "bracket_left"}, true
	case '}':
		return []string{"shift", "bracket_right"}, true
	case ':':
		return []string{"shift", "semicolon"}, true
	case '"':
		return []string{"shift", "apostrophe"}, true
	case '~':
		return []string{"shift", "grave_accent"}, true
	case '|':
		return []string{"shift", "backslash"}, true
	case '<':
		return []string{"shift", "comma"}, true
	case '>':
		return []string{"shift", "dot"}, true
	case '?':
		return []string{"shift", "slash"}, true
	default:
		return nil, false
	}
}

// StartRecording starts capturing the VM's display framebuffer via QMP screendump
// and encoding it live to an H.264 MP4 via ffmpeg.
func (m *Manager) StartRecording(name, outPath string, fps int) (model.RecordingStatus, error) {
	if fps <= 0 {
		fps = defaultRecordFPS
	}
	if fps < minRecordFPS {
		fps = minRecordFPS
	}
	if fps > maxRecordFPS {
		fps = maxRecordFPS
	}

	ffmpegBin, err := m.lookPathFFmpeg()
	if err != nil {
		return model.RecordingStatus{}, fmt.Errorf("ffmpeg not found in PATH: %w", err)
	}

	paths, err := m.runningVMPathsForQMP(name)
	if err != nil {
		return model.RecordingStatus{}, err
	}

	outPath = strings.TrimSpace(outPath)
	if strings.ContainsAny(outPath, "\r\n\x00") {
		return model.RecordingStatus{}, fmt.Errorf("%w: invalid recording output path", ErrInvalid)
	}
	if outPath == "" {
		if err := os.MkdirAll(m.cfg.RecordingsDir(), 0o700); err != nil {
			return model.RecordingStatus{}, fmt.Errorf("create recordings dir: %w", err)
		}
		_ = os.Chmod(m.cfg.RecordingsDir(), 0o700)
		outPath = filepath.Join(m.cfg.RecordingsDir(), fmt.Sprintf("%s-%s.mp4", name, time.Now().UTC().Format("20060102-150405")))
	} else {
		abs, err := filepath.Abs(outPath)
		if err != nil {
			return model.RecordingStatus{}, fmt.Errorf("%w: resolve output path: %v", ErrInvalid, err)
		}
		if !strings.EqualFold(filepath.Ext(abs), ".mp4") {
			return model.RecordingStatus{}, fmt.Errorf("%w: recording output path must end with .mp4", ErrInvalid)
		}
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			return model.RecordingStatus{}, fmt.Errorf("create output directory: %w", err)
		}
		outPath = abs
	}

	if _, err := os.Lstat(outPath); err == nil {
		return model.RecordingStatus{}, fmt.Errorf("%w: recording output path %q already exists", ErrConflict, outPath)
	} else if !errors.Is(err, os.ErrNotExist) {
		return model.RecordingStatus{}, fmt.Errorf("stat recording output path %q: %w", outPath, err)
	}

	m.recMu.Lock()
	if _, active := m.recordings[name]; active {
		m.recMu.Unlock()
		return model.RecordingStatus{}, fmt.Errorf("%w: recording already active for VM %q", ErrConflict, name)
	}

	var stderrBuf bytes.Buffer
	cmd := exec.Command(
		ffmpegBin,
		"-n",
		"-f", "image2pipe",
		"-vcodec", "ppm",
		"-framerate", strconv.Itoa(fps),
		"-i", "-",
		"-c:v", "libx264",
		"-preset", "veryfast",
		"-pix_fmt", "yuv420p",
		"-movflags", "+faststart",
		outPath,
	)
	cmd.Stderr = &cappedWriter{buf: &stderrBuf, limit: 8192}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		m.recMu.Unlock()
		return model.RecordingStatus{}, fmt.Errorf("open ffmpeg stdin pipe: %w", err)
	}
	if err := cmd.Start(); err != nil {
		m.recMu.Unlock()
		return model.RecordingStatus{}, fmt.Errorf("start ffmpeg: %w", err)
	}

	now := time.Now().UTC()
	rec := &vmRecorder{
		status: model.RecordingStatus{
			VM:        name,
			Active:    true,
			Path:      outPath,
			FPS:       fps,
			StartedAt: &now,
		},
		stopCh: make(chan struct{}),
		doneCh: make(chan struct{}),
	}
	m.recordings[name] = rec
	m.recMu.Unlock()

	initial := rec.snapshot()
	m.emit("recording.updated", name, initial)

	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		defer close(rec.doneCh)

		tmpPPM := filepath.Join(paths.RunDir, fmt.Sprintf(".rec-%d.ppm", time.Now().UnixNano()))
		defer os.Remove(tmpPPM)

		var recErr error
		frames := 0
		var last []byte
		write := func(frame []byte) bool {
			if _, werr := stdin.Write(frame); werr != nil {
				recErr = fmt.Errorf("write frame to ffmpeg: %w", werr)
				return false
			}
			frames++
			rec.mu.Lock()
			rec.status.Frames = frames
			rec.mu.Unlock()
			return true
		}
		// Repeat the last picture for the frames missed while QEMU was busy, so the video keeps real time.
		fill := func() bool {
			for due := int(time.Since(now) * time.Duration(fps) / time.Second); last != nil && frames < due; {
				if !write(last) {
					return false
				}
			}
			return true
		}
		// QEMU serves one QMP client at a time, so let go of it between frames: screenshots,
		// typing, clicks, snapshots and pausing have to work while the VM is recorded.
		captureFrame := func() bool {
			qmp, qerr := qemu.DialQMP(paths.QMPSock, 2*time.Second)
			if qerr != nil {
				recErr = fmt.Errorf("qmp dial: %w", qerr)
				return errors.Is(qerr, os.ErrDeadlineExceeded) && fill() // busy with someone else
			}
			derr := qmp.Screendump(tmpPPM)
			_ = qmp.Close()
			if derr != nil {
				recErr = fmt.Errorf("qmp screendump: %w", derr)
				return errors.Is(derr, os.ErrDeadlineExceeded) && fill()
			}
			frame, rerr := os.ReadFile(tmpPPM)
			if rerr != nil {
				recErr = fmt.Errorf("read screendump frame: %w", rerr)
				return false
			}
			if len(frame) == 0 {
				return true
			}
			if !fill() || !write(frame) {
				return false
			}
			last = frame
			return true
		}

		// Capture an initial frame immediately so short recordings still yield a playable MP4.
		if captureFrame() {
			interval := time.Second / time.Duration(fps)
			ticker := time.NewTicker(interval)
			defer ticker.Stop()

			loop := true
			for loop {
				select {
				case <-rec.stopCh:
					loop = false
				case <-m.stopCh:
					loop = false
				case <-ticker.C:
					if !captureFrame() {
						loop = false
					}
				}
			}
		}

		_ = stdin.Close()
		waitErr := cmd.Wait()

		finished := time.Now().UTC()
		var sizeBytes int64
		if st, serr := os.Stat(outPath); serr == nil {
			sizeBytes = st.Size()
		}

		rec.mu.Lock()
		rec.status.Active = false
		rec.status.FinishedAt = &finished
		rec.status.SizeBytes = sizeBytes
		if waitErr != nil {
			detail := strings.TrimSpace(stderrBuf.String())
			if detail != "" {
				// Keep the last informative line(s) from ffmpeg stderr.
				lines := strings.Split(detail, "\n")
				if len(lines) > 3 {
					lines = lines[len(lines)-3:]
				}
				rec.status.Error = fmt.Sprintf("ffmpeg failed (%v): %s", waitErr, strings.Join(lines, " | "))
			} else {
				rec.status.Error = fmt.Sprintf("ffmpeg failed: %v", waitErr)
			}
		} else if rec.status.Frames == 0 && recErr != nil {
			rec.status.Error = recErr.Error()
		}
		finalStatus := cloneRecordingStatus(rec.status)
		rec.mu.Unlock()

		m.recMu.Lock()
		if cur, ok := m.recordings[name]; ok && cur == rec {
			delete(m.recordings, name)
		}
		m.lastRecording[name] = finalStatus
		m.recMu.Unlock()

		m.emit("recording.updated", name, finalStatus)
	}()

	return initial, nil
}

// StopRecording signals an active recording on name to stop, waits for ffmpeg to flush
// and finalize the MP4 cleanly, and returns the final RecordingStatus.
func (m *Manager) StopRecording(name string) (model.RecordingStatus, error) {
	m.recMu.Lock()
	rec, ok := m.recordings[name]
	m.recMu.Unlock()
	if !ok {
		return model.RecordingStatus{}, fmt.Errorf("%w: no active recording for VM %q", ErrNotFound, name)
	}
	rec.stop()
	<-rec.doneCh
	finalStatus := rec.snapshot()
	if finalStatus.Error != "" {
		return finalStatus, errors.New(finalStatus.Error)
	}
	return finalStatus, nil
}

// stopRecordingIfActive stops and waits for any active recording on name to finalize
// before stopping QEMU or removing VM runtime directories.
func (m *Manager) stopRecordingIfActive(name string) {
	m.recMu.Lock()
	rec, ok := m.recordings[name]
	m.recMu.Unlock()
	if !ok {
		return
	}
	rec.stop()
	<-rec.doneCh
}

// RecordingStatus returns the live recording status for name if active, the most recent
// finalized recording status if available, or an inactive status otherwise.
func (m *Manager) RecordingStatus(name string) model.RecordingStatus {
	m.recMu.Lock()
	rec, active := m.recordings[name]
	last, hasLast := m.lastRecording[name]
	m.recMu.Unlock()

	if active {
		st := rec.snapshot()
		if st.Path != "" {
			if fi, err := os.Stat(st.Path); err == nil {
				st.SizeBytes = fi.Size()
			}
		}
		return st
	}
	if hasLast {
		return cloneRecordingStatus(last)
	}
	return model.RecordingStatus{
		VM:     name,
		Active: false,
	}
}

// ListRecordings returns active and saved recordings, optionally filtered to a single VM name.
func (m *Manager) ListRecordings(name string) ([]model.RecordingStatus, error) {
	filter := strings.TrimSpace(name)
	seenPaths := make(map[string]struct{})
	out := make([]model.RecordingStatus, 0)

	m.recMu.Lock()
	for vmName, rec := range m.recordings {
		if filter != "" && vmName != filter {
			continue
		}
		st := rec.snapshot()
		if st.Path != "" {
			if fi, err := os.Stat(st.Path); err == nil {
				st.SizeBytes = fi.Size()
			}
			seenPaths[filepath.Clean(st.Path)] = struct{}{}
		}
		out = append(out, st)
	}
	lastCopy := make([]model.RecordingStatus, 0, len(m.lastRecording))
	for vmName, st := range m.lastRecording {
		if filter != "" && vmName != filter {
			continue
		}
		lastCopy = append(lastCopy, cloneRecordingStatus(st))
	}
	m.recMu.Unlock()

	if entries, err := os.ReadDir(m.cfg.RecordingsDir()); err == nil {
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".mp4") {
				continue
			}
			vmName := parseRecordingVMName(e.Name())
			if filter != "" && vmName != filter {
				continue
			}
			fullPath := filepath.Clean(filepath.Join(m.cfg.RecordingsDir(), e.Name()))
			if _, exists := seenPaths[fullPath]; exists {
				continue
			}
			fi, statErr := e.Info()
			if statErr != nil {
				continue
			}
			mod := fi.ModTime().UTC()
			seenPaths[fullPath] = struct{}{}
			out = append(out, model.RecordingStatus{
				VM:         vmName,
				Active:     false,
				Path:       fullPath,
				SizeBytes:  fi.Size(),
				FinishedAt: &mod,
			})
		}
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("read recordings dir: %w", err)
	}

	// Also surface recent completed recordings written to custom paths outside RecordingsDir.
	for _, st := range lastCopy {
		if st.Path == "" {
			continue
		}
		clean := filepath.Clean(st.Path)
		if _, exists := seenPaths[clean]; exists {
			continue
		}
		if fi, err := os.Stat(clean); err == nil {
			st.SizeBytes = fi.Size()
			seenPaths[clean] = struct{}{}
			out = append(out, st)
		}
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].Active != out[j].Active {
			return out[i].Active
		}
		return recordingSortTime(out[i]).After(recordingSortTime(out[j]))
	})
	return out, nil
}

func recordingSortTime(st model.RecordingStatus) time.Time {
	if st.StartedAt != nil {
		return *st.StartedAt
	}
	if st.FinishedAt != nil {
		return *st.FinishedAt
	}
	return time.Time{}
}

func parseRecordingVMName(filename string) string {
	if loc := recordingTimestampSuffixRe.FindStringIndex(filename); loc != nil && loc[0] > 0 {
		return filename[:loc[0]]
	}
	return strings.TrimSuffix(filename, filepath.Ext(filename))
}

// parsePPMHeader parses a binary P6 PPM header and returns its dimensions, maxval,
// and byte offset where raw pixel data begins.
func parsePPMHeader(data []byte) (width, height, maxVal, dataOffset int, err error) {
	pos := 0
	nextToken := func() (string, error) {
		for pos < len(data) {
			c := data[pos]
			if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
				pos++
				continue
			}
			if c == '#' {
				for pos < len(data) && data[pos] != '\n' {
					pos++
				}
				continue
			}
			break
		}
		if pos >= len(data) {
			return "", errors.New("unexpected EOF in PPM header")
		}
		start := pos
		for pos < len(data) {
			c := data[pos]
			if c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == '#' {
				break
			}
			pos++
		}
		return string(data[start:pos]), nil
	}

	magic, err := nextToken()
	if err != nil {
		return 0, 0, 0, 0, err
	}
	if magic != "P6" {
		return 0, 0, 0, 0, fmt.Errorf("unsupported PPM format %q (expected P6)", magic)
	}

	wTok, err := nextToken()
	if err != nil {
		return 0, 0, 0, 0, err
	}
	hTok, err := nextToken()
	if err != nil {
		return 0, 0, 0, 0, err
	}
	maxTok, err := nextToken()
	if err != nil {
		return 0, 0, 0, 0, err
	}

	width, err = strconv.Atoi(wTok)
	if err != nil || width <= 0 || width > maxPPMDimension {
		return 0, 0, 0, 0, fmt.Errorf("invalid PPM width %q", wTok)
	}
	height, err = strconv.Atoi(hTok)
	if err != nil || height <= 0 || height > maxPPMDimension {
		return 0, 0, 0, 0, fmt.Errorf("invalid PPM height %q", hTok)
	}
	if width*height > maxPPMPixels {
		return 0, 0, 0, 0, fmt.Errorf("PPM dimensions %dx%d exceed limit", width, height)
	}
	maxVal, err = strconv.Atoi(maxTok)
	if err != nil || maxVal < 1 || maxVal > 65535 {
		return 0, 0, 0, 0, fmt.Errorf("invalid PPM maxval %q", maxTok)
	}

	// Exactly one whitespace byte separates maxval from raw pixel raster data.
	if pos >= len(data) {
		return 0, 0, 0, 0, errors.New("unexpected EOF after PPM maxval")
	}
	if c := data[pos]; c != ' ' && c != '\t' && c != '\r' && c != '\n' {
		return 0, 0, 0, 0, errors.New("missing whitespace delimiter after PPM header")
	}
	return width, height, maxVal, pos + 1, nil
}

// decodePPM decodes a binary P6 PPM image into an *image.NRGBA using pure Go stdlib.
func decodePPM(data []byte) (*image.NRGBA, error) {
	width, height, maxVal, pos, err := parsePPMHeader(data)
	if err != nil {
		return nil, err
	}

	pixels := data[pos:]
	img := image.NewNRGBA(image.Rect(0, 0, width, height))

	if maxVal <= 255 {
		need := width * height * 3
		if len(pixels) < need {
			return nil, fmt.Errorf("truncated PPM pixel data: got %d bytes, want %d", len(pixels), need)
		}
		src := 0
		dst := 0
		if maxVal == 255 {
			for i := 0; i < width*height; i++ {
				img.Pix[dst] = pixels[src]
				img.Pix[dst+1] = pixels[src+1]
				img.Pix[dst+2] = pixels[src+2]
				img.Pix[dst+3] = 255
				src += 3
				dst += 4
			}
		} else {
			for i := 0; i < width*height; i++ {
				img.Pix[dst] = uint8((int(pixels[src]) * 255) / maxVal)
				img.Pix[dst+1] = uint8((int(pixels[src+1]) * 255) / maxVal)
				img.Pix[dst+2] = uint8((int(pixels[src+2]) * 255) / maxVal)
				img.Pix[dst+3] = 255
				src += 3
				dst += 4
			}
		}
		return img, nil
	}

	// 16-bit big-endian RGB samples
	need := width * height * 6
	if len(pixels) < need {
		return nil, fmt.Errorf("truncated 16-bit PPM pixel data: got %d bytes, want %d", len(pixels), need)
	}
	src := 0
	dst := 0
	for i := 0; i < width*height; i++ {
		r := (int(pixels[src]) << 8) | int(pixels[src+1])
		g := (int(pixels[src+2]) << 8) | int(pixels[src+3])
		b := (int(pixels[src+4]) << 8) | int(pixels[src+5])
		img.Pix[dst] = uint8((r * 255) / maxVal)
		img.Pix[dst+1] = uint8((g * 255) / maxVal)
		img.Pix[dst+2] = uint8((b * 255) / maxVal)
		img.Pix[dst+3] = 255
		src += 6
		dst += 4
	}
	return img, nil
}
