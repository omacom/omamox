package manager

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"runtime"
	"sort"
	"strings"
	"time"

	"omamox/internal/config"
	"omamox/internal/model"
	"omamox/internal/qemu"
	"omamox/internal/recipes"
)

const (
	poolMaxTarget        = 5
	defaultPoolImage     = "base"
	defaultPoolMode      = model.ModeTiny
	defaultPoolPreset    = "small"
	defaultPoolWarmLimit = 90 * time.Second
	defaultPoolSyncEvery = 5 * time.Second
)

func defaultPoolConfig() model.PoolConfig {
	return model.PoolConfig{
		Target: 0,
		Image:  defaultPoolImage,
		Mode:   defaultPoolMode,
		Preset: defaultPoolPreset,
	}
}

func (m *Manager) loadPoolConfig() model.PoolConfig {
	cfg := defaultPoolConfig()
	b, err := os.ReadFile(m.cfg.PoolConfigPath())
	if err != nil {
		return cfg
	}
	var disk model.PoolConfig
	if err := json.Unmarshal(b, &disk); err != nil {
		return cfg
	}
	if disk.Target >= 0 && disk.Target <= poolMaxTarget {
		cfg.Target = disk.Target
	}
	if img := strings.TrimSpace(disk.Image); img != "" {
		cfg.Image = img
	}
	if mode := strings.ToLower(strings.TrimSpace(disk.Mode)); mode == model.ModeTiny || mode == model.ModeFull {
		cfg.Mode = mode
	}
	if p, ok := config.LookupPreset(strings.TrimSpace(disk.Preset)); ok {
		cfg.Preset = p.Name
	}
	return cfg
}

func (m *Manager) savePoolConfigLocked(cfg model.PoolConfig) error {
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return config.WriteFileAtomic(m.cfg.PoolConfigPath(), raw, 0o600)
}

func (m *Manager) wakePool() {
	select {
	case m.poolWakeCh <- struct{}{}:
	default:
	}
}

func poolBackoffDuration(failures int) time.Duration {
	switch {
	case failures <= 1:
		return 5 * time.Second
	case failures == 2:
		return 15 * time.Second
	case failures == 3:
		return 30 * time.Second
	case failures == 4:
		return 60 * time.Second
	default:
		return 120 * time.Second
	}
}

func (m *Manager) setPoolLastError(msg string) {
	m.poolMu.Lock()
	changed := m.poolLastErr != msg
	m.poolLastErr = msg
	m.poolMu.Unlock()
	if changed {
		m.emit("pool.updated", "", m.PoolStatus())
	}
}

func (m *Manager) recordPoolFailure(msg string) {
	m.poolMu.Lock()
	m.poolFailCount++
	m.poolNextRetry = time.Now().Add(poolBackoffDuration(m.poolFailCount))
	m.poolLastErr = msg
	m.poolMu.Unlock()
	m.emit("pool.updated", "", m.PoolStatus())
}

func (m *Manager) recordPoolSuccess() {
	m.poolMu.Lock()
	changed := m.poolLastErr != "" || m.poolFailCount != 0
	m.poolLastErr = ""
	m.poolFailCount = 0
	m.poolNextRetry = time.Time{}
	m.poolMu.Unlock()
	if changed {
		m.emit("pool.updated", "", m.PoolStatus())
	}
}

func (m *Manager) cancelStandbyWarm(name string) {
	m.poolMu.Lock()
	cancel, ok := m.poolWarming[name]
	if ok {
		delete(m.poolWarming, name)
	}
	m.poolMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (m *Manager) cancelAllStandbyWarms() {
	m.poolMu.Lock()
	cancels := make([]context.CancelFunc, 0, len(m.poolWarming))
	for k, c := range m.poolWarming {
		cancels = append(cancels, c)
		delete(m.poolWarming, k)
	}
	m.poolMu.Unlock()
	for _, c := range cancels {
		if c != nil {
			c()
		}
	}
}

// PoolStatus returns live pre-warmed standby pool configuration and standby VM status.
func (m *Manager) PoolStatus() model.PoolStatus {
	m.poolMu.Lock()
	cfg := m.poolCfg
	lastErr := m.poolLastErr
	m.poolMu.Unlock()

	allVMs := m.store.ListVMs()
	standbys := make([]model.PoolStandbyInfo, 0)
	ready, warming := 0, 0
	for _, vm := range allVMs {
		if !vm.PoolStandby {
			continue
		}
		isReady := vm.PoolReady && vm.State == model.StatePaused
		if isReady {
			ready++
		} else if vm.State == model.StateRunning || vm.State == model.StateStarting {
			warming++
		}
		standbys = append(standbys, model.PoolStandbyInfo{
			Name:      vm.Name,
			State:     vm.State,
			Ready:     isReady,
			Image:     vm.Image,
			Mode:      vm.Mode,
			Preset:    vm.Preset,
			CreatedAt: vm.CreatedAt,
		})
	}
	sort.Slice(standbys, func(i, j int) bool { return standbys[i].CreatedAt.Before(standbys[j].CreatedAt) })

	return model.PoolStatus{
		Target:    cfg.Target,
		Ready:     ready,
		Warming:   warming,
		Image:     cfg.Image,
		Mode:      cfg.Mode,
		Preset:    cfg.Preset,
		LastError: lastErr,
		Standbys:  standbys,
	}
}

// SetPoolConfig validates and persists warm standby pool configuration and triggers immediate sync.
func (m *Manager) SetPoolConfig(req model.UpdatePoolRequest) (model.PoolStatus, error) {
	m.poolMu.Lock()
	next := m.poolCfg
	m.poolMu.Unlock()

	if next.Mode == "" {
		next.Mode = defaultPoolMode
	}
	if next.Preset == "" {
		next.Preset = defaultPoolPreset
	}
	if next.Image == "" {
		next.Image = defaultPoolImage
	}

	if req.Target != nil {
		if *req.Target < 0 || *req.Target > poolMaxTarget {
			return model.PoolStatus{}, fmt.Errorf("%w: pool target must be between 0 and %d (got %d)", ErrInvalid, poolMaxTarget, *req.Target)
		}
		next.Target = *req.Target
	}
	if req.Mode != nil {
		mode := strings.ToLower(strings.TrimSpace(*req.Mode))
		if mode != model.ModeTiny && mode != model.ModeFull {
			return model.PoolStatus{}, fmt.Errorf("%w: pool mode must be %q or %q (got %q)", ErrInvalid, model.ModeTiny, model.ModeFull, *req.Mode)
		}
		next.Mode = mode
	}
	if req.Preset != nil {
		pName := strings.TrimSpace(*req.Preset)
		p, ok := config.LookupPreset(pName)
		if !ok {
			return model.PoolStatus{}, fmt.Errorf("%w: unknown pool preset %q (use nano, small, medium, or large)", ErrInvalid, pName)
		}
		next.Preset = p.Name
	}
	if req.Image != nil {
		imgName := strings.TrimSpace(*req.Image)
		if imgName != "" {
			img, err := m.store.GetImage(imgName)
			if err != nil {
				return model.PoolStatus{}, fmt.Errorf("%w: base image %q not found", ErrNotFound, imgName)
			}
			if img.Kind != model.ImageKindBase {
				return model.PoolStatus{}, fmt.Errorf("%w: image %q is %q, not a base disk template", ErrInvalid, imgName, img.Kind)
			}
			next.Image = img.Name
		} else {
			next.Image = ""
		}
	}

	m.poolMu.Lock()
	if err := m.savePoolConfigLocked(next); err != nil {
		m.poolMu.Unlock()
		return model.PoolStatus{}, fmt.Errorf("write pool config: %w", err)
	}
	m.poolCfg = next
	m.poolFailCount = 0
	m.poolNextRetry = time.Time{}
	if next.Target == 0 {
		m.poolLastErr = ""
	}
	m.poolMu.Unlock()

	m.wakePool()
	status := m.PoolStatus()
	m.emit("pool.updated", "", status)
	return status, nil
}

// DrainPool stops and deletes all standby VMs, sets target to 0, and persists pool.json.
func (m *Manager) DrainPool() (model.PoolStatus, error) {
	m.poolMu.Lock()
	next := m.poolCfg
	next.Target = 0
	if err := m.savePoolConfigLocked(next); err != nil {
		m.poolMu.Unlock()
		return model.PoolStatus{}, fmt.Errorf("write pool config: %w", err)
	}
	m.poolCfg = next
	m.poolLastErr = ""
	m.poolFailCount = 0
	m.poolNextRetry = time.Time{}
	m.poolMu.Unlock()

	m.cancelAllStandbyWarms()

	var firstErr error
	for _, vm := range m.store.ListVMs() {
		if !vm.PoolStandby {
			continue
		}
		unlock := m.lockVM(vm.Name)
		if err := m.deleteStandbyLocked(vm.Name); err != nil && firstErr == nil {
			firstErr = err
		}
		unlock()
	}

	status := m.PoolStatus()
	m.emit("pool.updated", "", status)
	return status, firstErr
}

// StartPoolManager launches the background standby pool reconciliation loop.
// Intended to be called by the daemon on startup (not inside manager.New so tests stay fast and isolated).
func (m *Manager) StartPoolManager() {
	m.poolMu.Lock()
	if m.poolStarted {
		m.poolMu.Unlock()
		return
	}
	m.poolStarted = true
	syncInterval := m.poolSyncInterval
	if syncInterval <= 0 {
		syncInterval = defaultPoolSyncEvery
	}
	m.poolMu.Unlock()

	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		defer m.cancelAllStandbyWarms()

		m.reconcilePool()

		ticker := time.NewTicker(syncInterval)
		defer ticker.Stop()

		for {
			select {
			case <-m.stopCh:
				return
			case <-m.poolWakeCh:
				m.reconcilePool()
			case <-ticker.C:
				m.reconcilePool()
			}
		}
	}()
}

func (m *Manager) reconcilePool() {
	select {
	case <-m.stopCh:
		return
	default:
	}

	m.poolMu.Lock()
	cfg := m.poolCfg
	nextRetry := m.poolNextRetry
	m.poolMu.Unlock()

	// Collect current standbys and remove any that died or no longer match (image, mode, preset).
	var matching []*model.VM
	changed := false
	for _, vm := range m.store.ListVMs() {
		if !vm.PoolStandby {
			continue
		}
		unlock, ok := m.tryLockVM(vm.Name)
		if !ok {
			matching = append(matching, vm)
			continue
		}
		cur, err := m.store.GetVM(vm.Name)
		if err != nil || !cur.PoolStandby {
			unlock()
			continue
		}
		cur, _ = m.reconcileVMLocked(cur)
		dead := cur.State == model.StateStopped || cur.State == model.StateError
		mismatch := cur.Image != cfg.Image || cur.Mode != cfg.Mode || cur.Preset != cfg.Preset
		if cfg.Target == 0 || dead || mismatch {
			_ = m.deleteStandbyLocked(cur.Name)
			changed = true
			unlock()
			continue
		}
		matching = append(matching, cur)
		unlock()
	}

	// Trim excess standbys (prefer removing warming standbys before ready ones).
	if len(matching) > cfg.Target {
		sort.Slice(matching, func(i, j int) bool {
			if matching[i].PoolReady != matching[j].PoolReady {
				return !matching[i].PoolReady // warming first so ready standbys are kept
			}
			return matching[i].CreatedAt.After(matching[j].CreatedAt)
		})
		excess := len(matching) - cfg.Target
		for i := 0; i < excess; i++ {
			unlock := m.lockVM(matching[i].Name)
			_ = m.deleteStandbyLocked(matching[i].Name)
			unlock()
			changed = true
		}
		matching = matching[excess:]
	}

	if changed {
		m.emit("pool.updated", "", m.PoolStatus())
	}

	// Ensure any surviving warming standbys (e.g. after daemon restart) have a warm goroutine running.
	for _, vm := range matching {
		if !vm.PoolReady && (vm.State == model.StateRunning || vm.State == model.StateStarting) {
			m.ensureStandbyWarming(vm.Name)
		}
	}

	if cfg.Target <= 0 {
		m.setPoolLastError("")
		return
	}

	if len(matching) >= cfg.Target {
		return
	}

	// Honor exponential backoff after consecutive warm/spawn failures.
	if !nextRetry.IsZero() && time.Now().Before(nextRetry) {
		return
	}

	// Verify configured base image exists before spawning standbys.
	if cfg.Image == "" {
		m.setPoolLastError("pool base image is not configured")
		return
	}
	baseImg, err := m.store.GetImage(cfg.Image)
	if err != nil {
		m.setPoolLastError(fmt.Sprintf("base image %q not found", cfg.Image))
		return
	}
	if baseImg.Kind != model.ImageKindBase {
		m.setPoolLastError(fmt.Sprintf("image %q is %q, not a base disk template", baseImg.Name, baseImg.Kind))
		return
	}
	if _, err := os.Stat(baseImg.Path); err != nil {
		m.setPoolLastError(fmt.Sprintf("base image file missing: %s", baseImg.Path))
		return
	}

	need := cfg.Target - len(matching)
	for i := 0; i < need; i++ {
		select {
		case <-m.stopCh:
			return
		default:
		}
		standbyName, err := m.spawnStandby(cfg, baseImg)
		if err != nil {
			m.recordPoolFailure(err.Error())
			return
		}
		m.emit("pool.updated", "", m.PoolStatus())
		m.ensureStandbyWarming(standbyName)
	}
}

func randomStandbyName() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("_pool-%016x", time.Now().UnixNano())
	}
	return "_pool-" + hex.EncodeToString(b[:])
}

func (m *Manager) spawnStandby(cfg model.PoolConfig, baseImg *model.Image) (string, error) {
	preset, ok := config.LookupPreset(cfg.Preset)
	if !ok {
		return "", fmt.Errorf("unknown pool preset %q", cfg.Preset)
	}
	diskGB := preset.DiskGB
	if baseImg.VirtualSize > 0 {
		minDiskGB := int((baseImg.VirtualSize + (1 << 30) - 1) / (1 << 30))
		diskGB = max(diskGB, minDiskGB)
	}

	var (
		name    string
		sshPort int
		macAddr string
		paths   qemu.VMPaths
		cleanup func()
	)
	for tries := 0; tries < 16; tries++ {
		cand := randomStandbyName()
		m.catMu.Lock()
		if m.vmNameOrRuntimeExistsLocked(cand) {
			m.catMu.Unlock()
			continue
		}
		port, err := m.allocateSSHPortExcluding(m.usedPortsLocked(""))
		if err != nil {
			m.catMu.Unlock()
			return "", err
		}
		mac := m.allocateMACAddressLocked()
		m.pendingVMs[cand] = 0
		m.pendingPorts[port] = struct{}{}
		m.pendingMACs[mac] = struct{}{}
		m.catMu.Unlock()

		candPaths := qemu.ResolveVMPaths(m.cfg.VMDir(cand), m.cfg.VMRunDir(cand))
		candCleanup, dirErr := reserveVMDirs(candPaths)
		if dirErr != nil {
			m.catMu.Lock()
			delete(m.pendingVMs, cand)
			delete(m.pendingPorts, port)
			delete(m.pendingMACs, mac)
			m.catMu.Unlock()
			if errors.Is(dirErr, os.ErrExist) {
				continue
			}
			return "", dirErr
		}
		name = cand
		sshPort = port
		macAddr = mac
		paths = candPaths
		cleanup = candCleanup
		break
	}
	if name == "" {
		return "", errors.New("could not allocate unique standby name")
	}

	released := false
	defer func() {
		if !released {
			m.catMu.Lock()
			delete(m.pendingVMs, name)
			delete(m.pendingPorts, sshPort)
			delete(m.pendingMACs, macAddr)
			m.catMu.Unlock()
		}
	}()

	caps := m.ops.detect()
	machineType := caps.DefaultMachine
	if machineType == "" {
		machineType = "q35"
	}

	vm := &model.VM{
		Name:              name,
		InstanceID:        generateInstanceID(),
		RuntimeName:       name,
		PoolStandby:       true,
		PoolReady:         false,
		Image:             baseImg.Name,
		Mode:              cfg.Mode,
		Preset:            preset.Name,
		VCPUs:             preset.VCPUs,
		MemoryMB:          preset.MemoryMB,
		DiskGB:            diskGB,
		TinyMode:          cfg.Mode == model.ModeTiny,
		UEFI:              true,
		Arch:              runtime.GOARCH,
		MachineType:       machineType,
		NetworkMode:       "user",
		MACAddress:        macAddr,
		SSHPort:           sshPort,
		SSHPublicKey:      m.sshKey.PublicKey,
		Username:          config.DefaultUsername,
		PasswordlessLogin: true,
		Tailscale:         false,
		State:             model.StateStarting,
		CreatedAt:         time.Now().UTC(),
	}

	prepTasks := []func() error{
		func() error {
			return m.ops.createOverlayDisk(paths.Disk, baseImg.Path, baseImg.Format, diskGB)
		},
		func() error {
			return m.writeSeedISO(vm, paths, "", "")
		},
	}
	if m.ops.ensureOVMFVars != nil {
		prepTasks = append(prepTasks, func() error {
			return m.ops.ensureOVMFVars(paths, caps, m.cfg.CacheDir())
		})
	}
	if err := runParallel(prepTasks...); err != nil {
		cleanup()
		return "", err
	}

	if info, err := m.ops.inspectDisk(paths.Disk); err == nil && info != nil {
		vm.DiskActual = info.ActualSize
		vm.DiskVirtual = info.VirtualSize
	}

	boot := qemu.BootOptions{
		CacheDir:   m.cfg.CacheDir(),
		KernelPath: baseImg.KernelPath,
		InitrdPath: baseImg.InitrdPath,
		KernelArgs: baseImg.KernelArgs,
	}
	pid, err := m.ops.launchVM(vm, paths, boot, caps)
	if err != nil {
		if pid > 0 {
			if qmp, qerr := qemu.DialQMP(paths.QMPSock, time.Second); qerr == nil {
				_ = qmp.Quit()
				qmp.Close()
			}
		}
		cleanup()
		return "", fmt.Errorf("launch standby %s: %w", name, err)
	}

	now := time.Now().UTC()
	vm.State = model.StateRunning
	vm.PID = pid
	vm.StartedAt = &now

	m.catMu.Lock()
	err = m.store.CreateVM(vm)
	delete(m.pendingVMs, name)
	delete(m.pendingPorts, sshPort)
	delete(m.pendingMACs, macAddr)
	released = true
	m.catMu.Unlock()
	if err != nil {
		if qmp, qerr := qemu.DialQMP(paths.QMPSock, time.Second); qerr == nil {
			_ = qmp.Quit()
			qmp.Close()
		}
		cleanup()
		return "", err
	}
	return name, nil
}

func (m *Manager) ensureStandbyWarming(name string) {
	m.poolMu.Lock()
	if _, exists := m.poolWarming[name]; exists {
		m.poolMu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.poolWarming[name] = cancel
	warmTimeout := m.poolWarmTimeout
	if warmTimeout <= 0 {
		warmTimeout = defaultPoolWarmLimit
	}
	m.poolMu.Unlock()

	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		defer func() {
			m.poolMu.Lock()
			delete(m.poolWarming, name)
			m.poolMu.Unlock()
			cancel()
		}()
		m.warmStandby(ctx, name, warmTimeout)
	}()
}

func (m *Manager) warmStandby(ctx context.Context, name string, timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	backoff := 100 * time.Millisecond

	for {
		select {
		case <-m.stopCh:
			return
		case <-ctx.Done():
			return
		default:
		}

		vm, err := m.store.GetVM(name)
		if err != nil || !vm.PoolStandby {
			return
		}
		if vm.PoolReady && vm.State == model.StatePaused {
			return
		}
		paths := m.vmPathsFor(vm)

		if err := m.guestPing(paths.QGASock, 800*time.Millisecond); err == nil {
			// Require explicit guest readiness before pausing so first-boot provisioning never races warm claims.
			// On Omarchy Cloud guests (99-omarchy.cfg), wait for /run/omamox-ready so cloud-init,
			// omarchy-cloud-setup, and headless Hyprland finish before pausing the warm standby.
			readyCode, _, _, readyErr := m.guestExec(
				paths.QGASock,
				"/bin/sh",
				[]string{"-c", "test -f /run/omamox-ready || ( [ ! -f /etc/cloud/cloud.cfg.d/99-omarchy.cfg ] && systemctl is-active -q sshd.service )"},
				nil,
				3*time.Second,
			)
			if readyErr == nil && readyCode == 0 {
				unlock := m.lockVM(name)
				cur, err := m.store.GetVM(name)
				if err != nil || !cur.PoolStandby {
					unlock()
					return
				}
				curPaths := m.vmPathsFor(cur)
				qmp, qerr := qemu.DialQMP(curPaths.QMPSock, 3*time.Second)
				if qerr != nil {
					_ = m.deleteStandbyLocked(name)
					unlock()
					m.recordPoolFailure(fmt.Sprintf("standby %s qmp pause dial failed: %v", name, qerr))
					return
				}
				perr := qmp.Pause()
				qmp.Close()
				if perr != nil {
					_ = m.deleteStandbyLocked(name)
					unlock()
					m.recordPoolFailure(fmt.Sprintf("standby %s qmp pause failed: %v", name, perr))
					return
				}
				_, uerr := m.store.UpdateVM(name, func(v *model.VM) error {
					v.State = model.StatePaused
					v.PoolReady = true
					v.LastError = ""
					return nil
				})
				unlock()
				if uerr == nil {
					m.recordPoolSuccess()
					m.emit("pool.updated", "", m.PoolStatus())
				}
				return
			}
		}

		// Verify the standby QEMU process is still alive so we fail fast if it crashed.
		if vm.PID > 0 && !m.ops.processAlive(vm.PID, vm.EffectiveRuntimeName()) {
			unlock := m.lockVM(name)
			_ = m.deleteStandbyLocked(name)
			unlock()
			m.recordPoolFailure(fmt.Sprintf("standby %s exited before guest became ready", name))
			return
		}

		if time.Now().After(deadline) {
			unlock := m.lockVM(name)
			_ = m.deleteStandbyLocked(name)
			unlock()
			m.recordPoolFailure(fmt.Sprintf("standby %s timed out waiting for guest readiness", name))
			return
		}

		timer := time.NewTimer(backoff)
		select {
		case <-m.stopCh:
			timer.Stop()
			return
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		switch {
		case backoff < 250*time.Millisecond:
			backoff = 250 * time.Millisecond
		case backoff < 500*time.Millisecond:
			backoff = 500 * time.Millisecond
		}
	}
}

func (m *Manager) deleteStandbyLocked(name string) error {
	m.cancelStandbyWarm(name)

	vm, err := m.store.GetVM(name)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		return err
	}
	paths := m.vmPathsFor(vm)
	vm, _ = m.reconcileVMLocked(vm)
	if vm.State == model.StateRunning || vm.State == model.StatePaused || vm.State == model.StateStarting || (vm.PID > 0 && m.ops.processAlive(vm.PID, vm.EffectiveRuntimeName())) {
		_, _ = m.stopVMLocked(name, true, false)
	}
	if err := m.store.DeleteVM(name); err != nil && !errors.Is(err, ErrNotFound) {
		return err
	}
	_ = os.RemoveAll(paths.DataDir)
	_ = os.RemoveAll(paths.RunDir)
	return nil
}

func (m *Manager) guestPing(sockPath string, timeout time.Duration) error {
	if m.ops.guestPing != nil {
		return m.ops.guestPing(sockPath, timeout)
	}
	return qemu.GuestPing(sockPath, timeout)
}

func (m *Manager) guestExec(sockPath, path string, args []string, stdin []byte, timeout time.Duration) (int, string, string, error) {
	if m.ops.guestExec != nil {
		return m.ops.guestExec(sockPath, path, args, stdin, timeout)
	}
	return qemu.GuestExec(sockPath, path, args, stdin, timeout)
}

func (m *Manager) guestShutdown(sockPath, mode string, timeout time.Duration) error {
	if m.ops.guestShutdown != nil {
		return m.ops.guestShutdown(sockPath, mode, timeout)
	}
	return qemu.GuestShutdown(sockPath, mode, timeout)
}

func (m *Manager) guestSetTime(sockPath string, timeout time.Duration) error {
	if m.ops.guestSetTime != nil {
		return m.ops.guestSetTime(sockPath, timeout)
	}
	return qemu.GuestSetTime(sockPath, timeout)
}

type validatedCreateSpec struct {
	name             string
	image            string
	iso              string
	mode             string
	tinyMode         bool
	preset           string
	vcpus            int
	memMB            int
	diskGB           int
	uefi             bool
	netMode          string
	bridgeName       string
	username         string
	password         string
	passwordless     bool
	tsEnabled        bool
	tsSSH            bool
	tsTags           string
	tsAuthKey        string
	isolateNetwork   bool
	pureTailscaleSSH bool
	noSSHForward     bool
	tsAcceptRoutes   *bool
	cloudInit        string
	cloudInitKind    string
	storedPubKey     string
	portForwards     []model.PortForward
	shares           []model.ShareMount
	autoStart        bool
	startNow         bool
	ephemeral        bool
	headless         bool
	gpuAccel         bool
	windows          bool
	tpm              bool
	secureBoot       bool
	virtIOWinISO     string
	pciDevices       []string
	lookingGlassMB   int
	notes            string
	explicitDisk     int
}

func (m *Manager) generateUniqueScratchName() string {
	m.catMu.Lock()
	defer m.catMu.Unlock()
	for range 32 {
		var b [2]byte
		if _, err := rand.Read(b[:]); err == nil {
			cand := "scratch-" + hex.EncodeToString(b[:])
			if !m.vmNameOrRuntimeExistsLocked(cand) {
				return cand
			}
		}
	}
	return fmt.Sprintf("scratch-%04x", time.Now().UnixNano()&0xffff)
}

func looksLikeRawRecipe(s string) bool {
	trimmed := strings.TrimPrefix(strings.TrimSpace(s), "\xef\xbb\xbf")
	return strings.HasPrefix(trimmed, "---\n") || strings.HasPrefix(trimmed, "---\r\n") || strings.Contains(trimmed, "\n---")
}

func (m *Manager) validateCreateRequest(req model.CreateVMRequest) (validatedCreateSpec, error) {
	if rawRecipe := strings.TrimSpace(req.Recipe); rawRecipe != "" {
		var rec *model.Recipe
		var err error
		if looksLikeRawRecipe(req.Recipe) {
			rec, err = recipes.Parse(req.Recipe)
			if err != nil {
				return validatedCreateSpec{}, fmt.Errorf("%w: %v", ErrInvalid, err)
			}
		} else {
			rec, err = m.GetRecipe(rawRecipe)
			if err != nil {
				return validatedCreateSpec{}, err
			}
		}
		if strings.TrimSpace(req.Preset) == "" && rec.Preset != "" {
			req.Preset = rec.Preset
		}
		if strings.TrimSpace(req.Mode) == "" && req.TinyMode == nil && rec.Mode != "" {
			req.Mode = rec.Mode
		}
		if strings.TrimSpace(req.Image) == "" && rec.Image != "" {
			req.Image = rec.Image
		}
		if len(req.PortForwards) == 0 && len(rec.Ports) > 0 {
			req.PortForwards = append([]model.PortForward(nil), rec.Ports...)
		}
		if strings.TrimSpace(req.CloudInit) == "" && rec.CloudInit != "" {
			req.CloudInit = rec.CloudInit
		}
	}

	defaults := m.GetDefaults()
	isolateNetwork := defaults.IsolateNetwork
	if req.IsolateNetwork != nil {
		isolateNetwork = *req.IsolateNetwork
	}
	pureTailscaleSSH := defaults.PureTailscaleSSH
	if req.PureTailscaleSSH != nil {
		pureTailscaleSSH = *req.PureTailscaleSSH
	}
	headless := defaults.Headless
	if req.Headless != nil {
		headless = *req.Headless
	}
	tsAcceptRoutesVal := defaults.TailscaleAcceptRoutes
	if isolateNetwork {
		tsAcceptRoutesVal = false
	}
	if req.TailscaleAcceptRoutes != nil {
		tsAcceptRoutesVal = *req.TailscaleAcceptRoutes
	}
	noSSHForward := false
	if req.NoSSHForward != nil {
		noSSHForward = *req.NoSSHForward
	}
	if isolateNetwork {
		noSSHForward = true
	}
	cloudInitRaw := req.CloudInit
	if strings.TrimSpace(cloudInitRaw) == "" && defaults.DefaultCloudInit != "" {
		cloudInitRaw = defaults.DefaultCloudInit
	}
	cloudInitKind, cloudInitNorm, err := qemu.ValidateCustomCloudInit(cloudInitRaw)
	if err != nil {
		return validatedCreateSpec{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}

	if pureTailscaleSSH {
		noSSHForward = true
		if req.Tailscale != nil && !*req.Tailscale {
			return validatedCreateSpec{}, fmt.Errorf("%w: pure_tailscale_ssh requires tailscale to be enabled", ErrInvalid)
		}
		if req.TailscaleSSH != nil && !*req.TailscaleSSH {
			return validatedCreateSpec{}, fmt.Errorf("%w: pure_tailscale_ssh requires tailscale_ssh to be enabled", ErrInvalid)
		}
		t := true
		req.Tailscale = &t
		req.TailscaleSSH = &t
	}

	name := strings.TrimSpace(req.Name)
	if name == "" && req.Ephemeral {
		name = m.generateUniqueScratchName()
	}
	if err := validateName(name, "vm name"); err != nil {
		return validatedCreateSpec{}, err
	}
	mode, tinyMode, err := resolveMode(req.Mode, req.TinyMode)
	if err != nil {
		return validatedCreateSpec{}, err
	}

	presetName := strings.TrimSpace(req.Preset)
	var vcpus, memMB, diskGB int
	if presetName == "custom" {
		def, _ := config.LookupPreset("small")
		vcpus, memMB, diskGB = def.VCPUs, def.MemoryMB, def.DiskGB
	} else {
		p, ok := config.LookupPreset(presetName)
		if !ok {
			return validatedCreateSpec{}, fmt.Errorf("%w: unknown preset %q (use nano, small, medium, large, or custom)", ErrInvalid, presetName)
		}
		presetName = p.Name
		vcpus, memMB, diskGB = p.VCPUs, p.MemoryMB, p.DiskGB
		if strings.TrimSpace(req.Preset) == "" {
			if defaults.DefaultVCPUs > 0 {
				vcpus = defaults.DefaultVCPUs
			}
			if defaults.DefaultMemoryMB > 0 {
				memMB = defaults.DefaultMemoryMB
			}
			if defaults.DefaultDiskGB > 0 {
				diskGB = defaults.DefaultDiskGB
			}
		}
	}
	if req.VCPUs > 0 {
		vcpus = req.VCPUs
	}
	if req.MemoryMB > 0 {
		memMB = req.MemoryMB
	}
	if req.DiskGB > 0 {
		diskGB = req.DiskGB
	}
	if vcpus < 1 || memMB < 512 || diskGB < 4 {
		return validatedCreateSpec{}, fmt.Errorf("%w: invalid resources (vcpus>=1, memory_mb>=512, disk_gb>=4)", ErrInvalid)
	}

	uefi := req.UEFI == nil || *req.UEFI
	windows := req.Windows
	tpm := req.TPM
	secureBoot := req.SecureBoot
	if windows {
		tpm = true
		secureBoot = true
		uefi = true
		if req.Tailscale == nil {
			f := false
			req.Tailscale = &f
		}
	}
	if headless {
		if mode == model.ModeFull {
			return validatedCreateSpec{}, fmt.Errorf("%w: headless mode cannot be combined with --full desktop mode", ErrInvalid)
		}
		if req.GPUAccel {
			return validatedCreateSpec{}, fmt.Errorf("%w: headless mode cannot be combined with 3D GPU acceleration", ErrInvalid)
		}
		if windows {
			return validatedCreateSpec{}, fmt.Errorf("%w: headless mode cannot be combined with Windows VMs", ErrInvalid)
		}
	}
	if secureBoot && !uefi {
		return validatedCreateSpec{}, fmt.Errorf("%w: secure_boot requires UEFI", ErrInvalid)
	}
	pciDevices, err := qemu.ValidatePCIDevices(req.PCIDevices)
	if err != nil {
		return validatedCreateSpec{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if req.LookingGlassMB != 0 && (req.LookingGlassMB < 16 || req.LookingGlassMB > 512) {
		return validatedCreateSpec{}, fmt.Errorf("%w: looking_glass_mb must be 0 or between 16 and 512 (got %d)", ErrInvalid, req.LookingGlassMB)
	}

	netMode := strings.TrimSpace(req.NetworkMode)
	if netMode == "" {
		netMode = "user"
	}
	if netMode != "user" && netMode != "bridge" {
		return validatedCreateSpec{}, fmt.Errorf("%w: network_mode must be \"user\" or \"bridge\"", ErrInvalid)
	}
	bridgeName := strings.TrimSpace(req.BridgeName)
	if netMode == "bridge" {
		if err := validateBridgeName(bridgeName); err != nil {
			return validatedCreateSpec{}, err
		}
	}

	username := strings.TrimSpace(req.Username)
	if username == "" {
		username = config.DefaultUsername
	}
	if err := validateUsername(username); err != nil {
		return validatedCreateSpec{}, err
	}
	if err := validateShares(req.Shares); err != nil {
		return validatedCreateSpec{}, err
	}
	if err := validatePortForwards(req.PortForwards); err != nil {
		return validatedCreateSpec{}, err
	}
	if isolateNetwork {
		if netMode == "bridge" {
			return validatedCreateSpec{}, fmt.Errorf("%w: isolate_network cannot be combined with bridge networking", ErrInvalid)
		}
		if len(pciDevices) > 0 {
			return validatedCreateSpec{}, fmt.Errorf("%w: isolate_network cannot be combined with PCI device passthrough", ErrInvalid)
		}
		if len(req.PortForwards) > 0 {
			return validatedCreateSpec{}, fmt.Errorf("%w: isolate_network cannot be combined with host port forwards", ErrInvalid)
		}
	}

	passwordless := req.PasswordlessLogin == nil || *req.PasswordlessLogin

	tsEnabled, tsSSH, tsTags, tsAuthKey, err := m.resolveTailscaleForCreate(req)
	if err != nil {
		return validatedCreateSpec{}, err
	}

	storedPubKey := strings.TrimSpace(req.SSHPublicKey)
	if storedPubKey == "" {
		storedPubKey = m.sshKey.PublicKey
	}

	gpuAccel := req.GPUAccel

	autoStart := req.AutoStart || (!req.Ephemeral && defaults.DefaultAutoStart)

	tsAcceptRoutes := tsAcceptRoutesVal
	return validatedCreateSpec{
		name:             name,
		image:            strings.TrimSpace(req.Image),
		iso:              strings.TrimSpace(req.ISO),
		mode:             mode,
		tinyMode:         tinyMode,
		preset:           presetName,
		vcpus:            vcpus,
		memMB:            memMB,
		diskGB:           diskGB,
		uefi:             uefi,
		netMode:          netMode,
		bridgeName:       bridgeName,
		username:         username,
		password:         req.Password,
		passwordless:     passwordless,
		tsEnabled:        tsEnabled,
		tsSSH:            tsSSH,
		tsTags:           tsTags,
		tsAuthKey:        tsAuthKey,
		isolateNetwork:   isolateNetwork,
		pureTailscaleSSH: pureTailscaleSSH,
		noSSHForward:     noSSHForward,
		tsAcceptRoutes:   &tsAcceptRoutes,
		cloudInit:        cloudInitNorm,
		cloudInitKind:    cloudInitKind,
		storedPubKey:     storedPubKey,
		portForwards:     append([]model.PortForward(nil), req.PortForwards...),
		shares:           append([]model.ShareMount(nil), req.Shares...),
		autoStart:        autoStart,
		startNow:         req.StartNow,
		ephemeral:        req.Ephemeral,
		headless:         headless,
		gpuAccel:         gpuAccel,
		windows:          windows,
		tpm:              tpm,
		secureBoot:       secureBoot,
		virtIOWinISO:     strings.TrimSpace(req.VirtIOWinISO),
		pciDevices:       pciDevices,
		lookingGlassMB:   req.LookingGlassMB,
		notes:            req.Notes,
		explicitDisk:     req.DiskGB,
	}, nil
}

func (s validatedCreateSpec) canClaimFromPool() bool {
	return s.startNow &&
		!s.windows &&
		!s.tpm &&
		!s.secureBoot &&
		len(s.pciDevices) == 0 &&
		s.lookingGlassMB == 0 &&
		s.virtIOWinISO == "" &&
		!s.gpuAccel &&
		!s.headless &&
		!s.isolateNetwork &&
		!s.pureTailscaleSSH &&
		!s.noSSHForward &&
		s.cloudInitKind != "cloud-config" &&
		s.image != "" &&
		s.iso == "" &&
		len(s.shares) == 0 &&
		len(s.portForwards) == 0
}

func (m *Manager) tryClaimStandby(spec validatedCreateSpec) (*model.VM, bool, error) {
	if !spec.canClaimFromPool() {
		return nil, false, nil
	}

	unlockNew := m.lockVM(spec.name)
	defer unlockNew()

	m.catMu.Lock()
	if m.vmNameOrRuntimeExistsLocked(spec.name) {
		m.catMu.Unlock()
		return nil, false, fmt.Errorf("%w: vm %q already exists", ErrExists, spec.name)
	}

	baseImg, err := m.store.GetImage(spec.image)
	if err != nil {
		m.catMu.Unlock()
		return nil, false, fmt.Errorf("%w: base image %q not found", ErrNotFound, spec.image)
	}
	if baseImg.Kind != model.ImageKindBase {
		m.catMu.Unlock()
		return nil, false, fmt.Errorf("%w: image %q is %q, not a base disk template", ErrInvalid, spec.image, baseImg.Kind)
	}
	wantDiskGB := spec.diskGB
	if baseImg.VirtualSize > 0 {
		minDiskGB := int((baseImg.VirtualSize + (1 << 30) - 1) / (1 << 30))
		if spec.explicitDisk > 0 && spec.explicitDisk < minDiskGB {
			m.catMu.Unlock()
			return nil, false, fmt.Errorf("%w: disk_gb (%dG) is smaller than base image %q virtual size (%dG)", ErrInvalid, spec.explicitDisk, baseImg.Name, minDiskGB)
		}
		wantDiskGB = max(wantDiskGB, minDiskGB)
	}

	allVMs := m.store.ListVMs()
	m.catMu.Unlock()

	// Find a matching, live, paused PoolReady standby (must also match Username!).
	var (
		candidate  *model.VM
		candPaths  qemu.VMPaths
		qmp        *qemu.QMPClient
		unlockCand func()
	)
	for _, vm := range allVMs {
		if !vm.PoolStandby || !vm.PoolReady || vm.State != model.StatePaused {
			continue
		}
		if vm.Image != baseImg.Name ||
			vm.Mode != spec.mode ||
			vm.Preset != spec.preset ||
			vm.VCPUs != spec.vcpus ||
			vm.MemoryMB != spec.memMB ||
			vm.DiskGB != wantDiskGB ||
			vm.NetworkMode != spec.netMode ||
			vm.UEFI != spec.uefi ||
			vm.Username != spec.username {
			continue
		}
		uCand, ok := m.tryLockVM(vm.Name)
		if !ok {
			continue
		}
		cur, err := m.store.GetVM(vm.Name)
		if err != nil || !cur.PoolStandby || !cur.PoolReady {
			uCand()
			continue
		}
		liveVM, _ := m.reconcileVMLocked(cur)
		if liveVM.State != model.StatePaused {
			uCand()
			continue
		}
		paths := m.vmPathsFor(liveVM)
		client, derr := qemu.DialQMP(paths.QMPSock, 2*time.Second)
		if derr != nil {
			uCand()
			continue
		}
		candidate = liveVM
		candPaths = paths
		qmp = client
		unlockCand = uCand
		break
	}

	if candidate == nil {
		return nil, false, nil
	}

	oldName := candidate.Name
	runtimeName := candidate.EffectiveRuntimeName()
	now := time.Now().UTC()

	m.catMu.Lock()
	if m.vmNameOrRuntimeExistsLocked(spec.name) {
		m.catMu.Unlock()
		qmp.Close()
		unlockCand()
		return nil, false, fmt.Errorf("%w: vm %q already exists", ErrExists, spec.name)
	}
	claimed, err := m.store.RenameVM(oldName, spec.name, func(v *model.VM) error {
		v.RuntimeName = runtimeName
		v.PoolStandby = false
		v.PoolReady = false
		v.ClaimedFromPool = true
		v.Username = spec.username
		v.PasswordSet = spec.password != ""
		v.PasswordlessLogin = spec.passwordless
		v.SSHPublicKey = spec.storedPubKey
		v.Tailscale = spec.tsEnabled
		v.TailscaleSSH = spec.tsSSH
		v.TailscaleTags = spec.tsTags
		v.TailscaleAcceptRoutes = cloneBoolPtr(spec.tsAcceptRoutes)
		v.CloudInit = spec.cloudInit
		v.AutoStart = spec.autoStart
		v.Ephemeral = spec.ephemeral
		v.GPUAccel = false
		v.Notes = spec.notes
		v.State = model.StateRunning
		v.StartedAt = &now
		v.CreatedAt = now
		v.LastError = ""
		return nil
	})
	m.catMu.Unlock()
	unlockCand()
	if err != nil {
		qmp.Close()
		return nil, false, err
	}

	resumeErr := qmp.Resume()
	qmp.Close()
	if resumeErr != nil {
		_, _ = m.stopVMLocked(claimed.Name, true, false)
		_ = m.store.DeleteVM(claimed.Name)
		_ = os.RemoveAll(candPaths.DataDir)
		_ = os.RemoveAll(candPaths.RunDir)
		m.wakePool()
		m.emit("pool.updated", "", m.PoolStatus())
		return nil, true, fmt.Errorf("resume claimed standby %s: %w", claimed.Name, resumeErr)
	}

	// Resync guest clock immediately after resuming from paused standby state.
	_ = m.guestSetTime(candPaths.QGASock, 2*time.Second)

	// Run forced guest-exec provisioning live inside the resumed warm VM.
	script := qemu.BuildProvisionScript(qemu.ProvisionOptions{
		InstanceID:            claimed.InstanceID,
		Hostname:              claimed.Name,
		TailscaleHostname:     m.tailscaleHostname(claimed.Name),
		Username:              claimed.Username,
		Password:              spec.password,
		SSHPublicKeys:         m.authorizedKeysForVM(claimed.SSHPublicKey),
		Mode:                  claimed.Mode,
		TinyMode:              claimed.TinyMode,
		PasswordlessLogin:     claimed.PasswordlessLogin,
		Shares:                claimed.Shares,
		Tailscale:             claimed.Tailscale,
		TailscaleAuthKey:      spec.tsAuthKey,
		TailscaleSSH:          claimed.TailscaleSSH,
		TailscaleTags:         claimed.TailscaleTags,
		PureTailscaleSSH:      claimed.PureTailscaleSSH,
		TailscaleAcceptRoutes: claimed.TailscaleAcceptRoutes,
		CustomCloudInit:       claimed.CloudInit,
	})
	execTimeout := 15 * time.Second
	if claimed.CloudInit != "" {
		execTimeout = 120 * time.Second
	}
	exitCode, _, stderr, execErr := m.guestExec(
		candPaths.QGASock,
		"/bin/bash",
		[]string{"-c", "OMAMOX_FORCE_PROVISION=1 bash -s"},
		[]byte(script),
		execTimeout,
	)
	if execErr != nil || exitCode != 0 {
		msg := ""
		if execErr != nil {
			msg = fmt.Sprintf("warm claim provision failed: %v", execErr)
		} else {
			msg = fmt.Sprintf("warm claim provision exited with code %d: %s", exitCode, strings.TrimSpace(stderr))
		}
		_, _ = m.stopVMLocked(claimed.Name, true, false)
		_ = m.store.DeleteVM(claimed.Name)
		_ = os.RemoveAll(candPaths.DataDir)
		_ = os.RemoveAll(candPaths.RunDir)
		_ = m.syncSSHConfig()
		m.wakePool()
		m.emit("pool.updated", "", m.PoolStatus())
		return nil, true, errors.New(msg)
	}

	// Provisioning succeeded live: rewrite 0600 seed.iso WITHOUT bootstrap secrets and remove bootstrap.json.
	if err := m.writeSeedISO(claimed, candPaths, "", ""); err != nil {
		if updated, uerr := m.store.UpdateVM(claimed.Name, func(v *model.VM) error {
			v.LastError = fmt.Sprintf("regenerate seed.iso: %v", err)
			return nil
		}); uerr == nil {
			claimed = updated
		}
	}
	_ = os.Remove(candPaths.BootstrapFile)
	_ = m.syncSSHConfig()

	m.wakePool()
	m.emit("vm.updated", claimed.Name, claimed)
	m.emit("pool.updated", "", m.PoolStatus())
	m.fastReconcileAfterStart(claimed.Name)
	return claimed, true, nil
}
