package manager

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"omamox/internal/config"
	"omamox/internal/model"
	"omamox/internal/qemu"
	"omamox/internal/recipes"
	"omamox/internal/sshkeys"
	"omamox/internal/store"
)

var (
	// ErrNotFound indicates a requested VM, image, or snapshot does not exist.
	ErrNotFound = store.ErrNotFound
	// ErrExists indicates a VM or image with the same name already exists.
	ErrExists = store.ErrExists
	// ErrInvalid indicates invalid caller input.
	ErrInvalid = errors.New("invalid argument")
	// ErrConflict indicates an operation is not valid for the VM's current state.
	ErrConflict = errors.New("state conflict")
	// ErrTimeout indicates a wait or polling operation exceeded its deadline.
	ErrTimeout = errors.New("timed out")
)

var (
	validNameRe           = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,62}$`)
	validSnapRe           = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)
	validUsernameRe       = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
	validBridgeRe         = regexp.MustCompile(`^[a-zA-Z0-9._-]{1,15}$`)
	validHostnamePrefixRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9-]{0,31}$`)
)

// backendOps abstracts external QEMU / OS execution calls so Manager can be
// thoroughly unit tested even on hosts without qemu-system-x86_64 or qemu-img.
type backendOps struct {
	detect                 func() qemu.Capabilities
	detectHostGPUs         func() []model.HostGPU
	detectHostTailscale    func() qemu.HostTailscaleStatus
	createBlankDisk        func(destPath string, sizeGB int) error
	createOverlayDisk      func(destPath, basePath, baseFormat string, sizeGB int) error
	resizeDisk             func(diskPath string, sizeGB int) error
	convertToBase          func(srcPath, destPath string) error
	convertSnapshot        func(srcPath, snapName, destPath string) error
	inspectDisk            func(path string) (*qemu.DiskInfo, error)
	listDiskSnapshots      func(diskPath string) ([]model.Snapshot, error)
	createOfflineSnapshot  func(diskPath, name string) error
	restoreOfflineSnapshot func(diskPath, name string) error
	deleteOfflineSnapshot  func(diskPath, name string) error
	ensureOVMFVars         func(paths qemu.VMPaths, caps qemu.Capabilities, cacheDir string) error
	launchVM               func(vm *model.VM, paths qemu.VMPaths, boot qemu.BootOptions, caps qemu.Capabilities) (int, error)
	processAlive           func(pid int, vmName string) bool
	readProcSample         func(pid int) (qemu.ProcSample, error)
	killProcess            func(pid int, sig syscall.Signal) error
	queryGuestIPs          func(sockPath string, timeout time.Duration) []string
	guestPing              func(sockPath string, timeout time.Duration) error
	guestExec              func(sockPath, path string, args []string, stdin []byte, timeout time.Duration) (int, string, string, error)
	guestFileRead          func(sockPath, path string, maxBytes int, timeout time.Duration) ([]byte, error)
	guestFileWrite         func(sockPath, path string, data []byte, appendMode bool, timeout time.Duration) (int, error)
	guestShutdown          func(sockPath, mode string, timeout time.Duration) error
	guestSetTime           func(sockPath string, timeout time.Duration) error
	guestFSFreezeStatus    func(sockPath string, timeout time.Duration) (string, error)
	guestFSFreeze          func(sockPath string, timeout time.Duration) (int, error)
	guestFSThaw            func(sockPath string, timeout time.Duration) (int, error)
	guestTailscaleLogout   func(sockPath string, timeout time.Duration) error
	probeSSH               func(addr string, timeout time.Duration) bool
	mintTailscaleKey       func(clientID, clientSecret, tags string, ephemeral bool) (string, error)
	tailscaleServeStatus   func(listenAddr string) (bool, string)
	setTailscaleServe      func(enable bool, targetURL string) (string, error)
	availableDiskBytes     func(dir string) (uint64, error)
	hostMemTotalMB         func() uint64
	cleanupIsolatedUser    func(runtimeName string)
	pullDiskSpaceBuffer    *int64
	manifestBaseURL        string
	lookPathGliff          func() (string, error)
	lookPathFFmpeg         func() (string, error)
	spawnGliff             func(bin string, args []string) error
	ensureSSHInclude       func(sshConfigPath string) error
	hostSSHKey             func() string
	hostChannel            func() string
	autoUpdateInterval     time.Duration
}

func defaultBackendOps() backendOps {
	return backendOps{
		detect:                 qemu.Detect,
		detectHostGPUs:         qemu.DetectHostGPUs,
		detectHostTailscale:    qemu.DetectHostTailscale,
		createBlankDisk:        qemu.CreateBlankDisk,
		createOverlayDisk:      qemu.CreateOverlayDisk,
		resizeDisk:             qemu.ResizeDisk,
		convertToBase:          qemu.ConvertToBase,
		convertSnapshot:        qemu.ConvertSnapshot,
		inspectDisk:            qemu.InspectDisk,
		listDiskSnapshots:      qemu.ListDiskSnapshots,
		createOfflineSnapshot:  qemu.CreateOfflineSnapshot,
		restoreOfflineSnapshot: qemu.RestoreOfflineSnapshot,
		deleteOfflineSnapshot:  qemu.DeleteOfflineSnapshot,
		ensureOVMFVars:         qemu.EnsureOVMFVars,
		launchVM:               qemu.LaunchWithBoot,
		processAlive:           qemu.VMProcessAlive,
		readProcSample:         qemu.ReadProcSample,
		killProcess:            syscall.Kill,
		queryGuestIPs:          qemu.QueryGuestIPs,
		guestPing:              qemu.GuestPing,
		guestExec:              qemu.GuestExec,
		guestFileRead:          qemu.GuestFileRead,
		guestFileWrite:         qemu.GuestFileWrite,
		guestShutdown:          qemu.GuestShutdown,
		guestSetTime:           qemu.GuestSetTime,
		guestFSFreezeStatus:    qemu.GuestFSFreezeStatus,
		guestFSFreeze:          qemu.GuestFSFreeze,
		guestFSThaw:            qemu.GuestFSThaw,
		guestTailscaleLogout:   qemu.GuestTailscaleLogout,
		probeSSH:               probeSSHReady,
		mintTailscaleKey:       qemu.MintTailscaleOAuthKey,
		tailscaleServeStatus:   qemu.TailscaleServeStatusForTarget,
		setTailscaleServe:      qemu.SetTailscaleServe,
		availableDiskBytes:     statfsAvailableBytes,
		hostMemTotalMB:         func() uint64 { return qemu.HostStats("/", 0, 0, 0).MemTotalBytes / (1024 * 1024) },
		cleanupIsolatedUser:    qemu.CleanupIsolatedVMUser,
		lookPathGliff:          func() (string, error) { return exec.LookPath("gliff") },
		lookPathFFmpeg:         func() (string, error) { return exec.LookPath("ffmpeg") },
		spawnGliff:             spawnGliffDetached,
		ensureSSHInclude:       sshkeys.EnsureUserSSHInclude,
		hostSSHKey:             config.DefaultSSHPublicKey,
		hostChannel:            detectHostOmarchyChannel,
	}
}

// Manager coordinates VM lifecycle, disk/image management, snapshots,
// managed SSH keys, Gliff integration, and live state reconciliation.
type Manager struct {
	cfg    config.Config
	store  *store.Store
	sshKey *sshkeys.KeyPair
	ops    backendOps

	catMu         sync.Mutex // short catalog lock for name/port/MAC/image reservations & ref checks
	pendingVMs    map[string]int // vm name -> reserved MemoryMB (0 for pool standbys)
	pendingPorts  map[int]struct{}
	pendingMACs   map[string]struct{}
	pendingImages map[string]struct{}

	vmLocksMu sync.Mutex // guards vmLocks map
	vmLocks   map[string]*sync.Mutex

	sshCfgMu   sync.Mutex // serializes ssh_config file writes
	authKeysMu sync.Mutex // serializes authorized_keys.json read/write operations
	authKeys   []model.AuthorizedSSHKey
	tsMu       sync.Mutex // serializes Tailscale key & config file operations

	defaultsMu   sync.Mutex // serializes defaults.json read/write operations
	hostDefaults model.HostDefaults
	recipesMu    sync.Mutex // serializes user recipe file writes/deletes

	recMu         sync.Mutex // guards active & completed VM video recorders
	recordings    map[string]*vmRecorder
	lastRecording map[string]model.RecordingStatus

	procMu      sync.Mutex // guards procSamples map
	procSamples map[int]qemu.ProcSample

	scrubCheckMu       sync.Mutex // guards lastScrubCheck timestamps
	lastScrubCheck     map[string]time.Time
	scrubCheckInterval time.Duration

	pullMu      sync.Mutex // guards pullJobs, pullCancels, and pullClosed
	pullJobs    map[string]*model.PullJob
	pullCancels map[string]context.CancelFunc
	pullClosed  bool

	updateMu    sync.Mutex // guards cached upstream cloud image manifest
	updateCache *cachedCloudManifest

	poolMu           sync.Mutex // serializes pool config, error, backoff, and warm trackers
	poolCfg          model.PoolConfig
	poolLastErr      string
	poolFailCount    int
	poolNextRetry    time.Time
	poolWarming      map[string]context.CancelFunc
	poolWakeCh       chan struct{}
	poolStarted      bool
	poolWarmTimeout  time.Duration
	poolSyncInterval time.Duration

	stopGraceTimeout time.Duration
	stopForceTimeout time.Duration

	subMu sync.RWMutex
	subs  map[int]chan model.Event
	nextS int

	stopCh    chan struct{}
	wg        sync.WaitGroup
	closeOnce sync.Once
}

// New initializes a Manager, ensures directories and Omamox's managed Ed25519
// SSH keypair, reconciles any surviving VMs, and starts the background monitor.
func New(cfg config.Config) (*Manager, error) {
	return newWithOps(cfg, defaultBackendOps())
}

func newWithOps(cfg config.Config, ops backendOps) (*Manager, error) {
	if err := cfg.EnsureDirs(); err != nil {
		return nil, fmt.Errorf("ensure dirs: %w", err)
	}
	st, err := store.Open(cfg.StatePath())
	if err != nil {
		return nil, fmt.Errorf("open store: %w", err)
	}
	kp, err := sshkeys.Ensure(cfg.PrivateKeyPath(), cfg.PublicKeyPath())
	if err != nil {
		return nil, fmt.Errorf("ensure ssh keypair: %w", err)
	}

	m := &Manager{
		cfg:              cfg,
		store:            st,
		sshKey:           kp,
		ops:              ops,
		pendingVMs:       make(map[string]int),
		pendingPorts:     make(map[int]struct{}),
		pendingMACs:      make(map[string]struct{}),
		pendingImages:    make(map[string]struct{}),
		vmLocks:            make(map[string]*sync.Mutex),
		recordings:         make(map[string]*vmRecorder),
		lastRecording:      make(map[string]model.RecordingStatus),
		procSamples:        make(map[int]qemu.ProcSample),
		lastScrubCheck:     make(map[string]time.Time),
		scrubCheckInterval: 15 * time.Second,
		pullJobs:           make(map[string]*model.PullJob),
		pullCancels:        make(map[string]context.CancelFunc),
		subs:               make(map[int]chan model.Event),
		stopCh:             make(chan struct{}),
		poolWarming:        make(map[string]context.CancelFunc),
		poolWakeCh:         make(chan struct{}, 1),
		poolWarmTimeout:    defaultPoolWarmLimit,
		poolSyncInterval:   defaultPoolSyncEvery,
		stopGraceTimeout:   20 * time.Second,
		stopForceTimeout:   3 * time.Second,
	}
	m.poolCfg = m.loadPoolConfig()
	hostDefaults, err := m.loadHostDefaults()
	if err != nil {
		return nil, err
	}
	m.hostDefaults = hostDefaults
	m.authKeys = m.loadAuthorizedSSHKeys()
	m.maybeAutoAuthorizeHostSSHKey()

	m.reconcileAll()
	_ = m.syncSSHConfig()
	m.maybeEnsureUserSSHInclude()

	m.wg.Add(1)
	go m.monitorLoop()
	return m, nil
}

func (m *Manager) getVMMutex(name string) *sync.Mutex {
	m.vmLocksMu.Lock()
	defer m.vmLocksMu.Unlock()
	mu, ok := m.vmLocks[name]
	if !ok {
		mu = &sync.Mutex{}
		m.vmLocks[name] = mu
	}
	return mu
}

// lockVM acquires the per-VM operation mutex for name and returns its unlock func.
func (m *Manager) lockVM(name string) func() {
	mu := m.getVMMutex(name)
	mu.Lock()
	return mu.Unlock
}

// tryLockVM attempts a non-blocking acquire of the per-VM mutex for name.
func (m *Manager) tryLockVM(name string) (func(), bool) {
	mu := m.getVMMutex(name)
	if !mu.TryLock() {
		return nil, false
	}
	return mu.Unlock, true
}

// lockTwoVMs locks two distinct VM names in deterministic sorted order to prevent deadlocks.
func (m *Manager) lockTwoVMs(a, b string) func() {
	if a == b {
		return m.lockVM(a)
	}
	first, second := a, b
	if second < first {
		first, second = second, first
	}
	u1 := m.lockVM(first)
	u2 := m.lockVM(second)
	return func() {
		u2()
		u1()
	}
}

func (m *Manager) stopGraceDuration() time.Duration {
	if m.stopGraceTimeout > 0 {
		return m.stopGraceTimeout
	}
	return 20 * time.Second
}

func (m *Manager) stopForceDuration() time.Duration {
	if m.stopForceTimeout > 0 {
		return m.stopForceTimeout
	}
	return 3 * time.Second
}

func (m *Manager) killProcess(pid int, sig syscall.Signal) error {
	if m.ops.killProcess != nil {
		return m.ops.killProcess(pid, sig)
	}
	return syscall.Kill(pid, sig)
}

// StartAutoStartVMs asynchronously starts all stopped VMs marked with AutoStart=true,
// at most once per host boot so daemon restarts (e.g. package upgrades) do not reboot
// VMs that the user manually stopped.
func (m *Manager) StartAutoStartVMs() {
	bootID := "boot"
	if raw, err := os.ReadFile("/proc/sys/kernel/random/boot_id"); err == nil {
		if s := strings.TrimSpace(string(raw)); s != "" {
			bootID = s
		}
	}
	marker := filepath.Join(m.cfg.RuntimeDir, "autostart.boot_id")
	if prev, err := os.ReadFile(marker); err == nil && strings.TrimSpace(string(prev)) == bootID {
		return
	}
	_ = os.WriteFile(marker, []byte(bootID+"\n"), 0o600)

	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		for _, vm := range m.store.ListVMs() {
			select {
			case <-m.stopCh:
				return
			default:
			}
			if !vm.PoolStandby && vm.AutoStart && vm.State == model.StateStopped {
				_, _ = m.StartVM(vm.Name)
			}
		}
	}()
}

// Close shuts down background reconciliation, active image pulls, and auto-start tasks cleanly.
func (m *Manager) Close() error {
	m.closeOnce.Do(func() {
		close(m.stopCh)
		m.cancelAllPulls()
		m.wg.Wait()
		m.subMu.Lock()
		for id, ch := range m.subs {
			delete(m.subs, id)
			close(ch)
		}
		m.subMu.Unlock()
	})
	return nil
}

// Config returns the active Omamox configuration.
func (m *Manager) Config() config.Config { return m.cfg }

// Subscribe registers a listener for live VM, image, and host events.
func (m *Manager) Subscribe() (<-chan model.Event, func()) {
	ch := make(chan model.Event, 32)
	m.subMu.Lock()
	id := m.nextS
	m.nextS++
	m.subs[id] = ch
	m.subMu.Unlock()

	var once sync.Once
	return ch, func() {
		once.Do(func() {
			m.subMu.Lock()
			if existing, ok := m.subs[id]; ok {
				delete(m.subs, id)
				close(existing)
			}
			m.subMu.Unlock()
		})
	}
}

func (m *Manager) emit(evType, vmName string, payload any) {
	ev := model.Event{
		Type:      evType,
		VM:        vmName,
		Timestamp: time.Now().UTC(),
		Payload:   payload,
	}
	m.subMu.RLock()
	defer m.subMu.RUnlock()
	for _, ch := range m.subs {
		select {
		case ch <- ev:
		default:
		}
	}
}

// HostInfo returns live host metrics and VM/image summary counts.
func (m *Manager) HostInfo() model.HostInfo {
	vms := m.ListVMs()
	running := 0
	for _, vm := range vms {
		if vm.State == model.StateRunning || vm.State == model.StatePaused {
			running++
		}
	}
	return qemu.HostStats(m.cfg.DataDir, len(vms), running, len(m.store.ListImages()))
}

// HostGPUs returns PCI VGA/3D GPUs discovered on the host along with IOMMU & VFIO status.
func (m *Manager) HostGPUs() []model.HostGPU {
	if m.ops.detectHostGPUs != nil {
		return m.ops.detectHostGPUs()
	}
	return qemu.DetectHostGPUs()
}

// Doctor returns host readiness checks including QEMU, KVM, OVMF, Gliff, and SSH identity.
func (m *Manager) Doctor() []model.DoctorCheck {
	checks := qemu.Doctor(m.cfg.DataDir)
	return append(checks, model.DoctorCheck{
		Name:   "Omamox managed SSH key",
		OK:     m.sshKey != nil && m.sshKey.PublicKey != "",
		Detail: fmt.Sprintf("%s (%s)", m.sshKey.Fingerprint, m.sshKey.PrivateKeyPath),
	})
}

// Presets returns the built-in Omarchy VM resource profiles.
func (m *Manager) Presets() []model.Preset { return config.Presets() }

func defaultHostDefaults() model.HostDefaults {
	return model.HostDefaults{
		IsolateNetwork:        false,
		PureTailscaleSSH:      false,
		TailscaleAcceptRoutes: true,
		DefaultCloudInit:      "",
	}
}

func (m *Manager) loadHostDefaults() (model.HostDefaults, error) {
	cfg := defaultHostDefaults()
	path := m.cfg.DefaultsPath()
	b, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return cfg, nil
		}
		return model.HostDefaults{}, fmt.Errorf("read host defaults %s: %w", path, err)
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		return model.HostDefaults{}, fmt.Errorf("parse host defaults %s (refusing to fall back to insecure defaults): %w", path, err)
	}
	if cfg.DefaultCloudInit != "" {
		_, norm, err := qemu.ValidateCustomCloudInit(cfg.DefaultCloudInit)
		if err != nil {
			return model.HostDefaults{}, fmt.Errorf("invalid default_cloud_init in %s: %w", path, err)
		}
		cfg.DefaultCloudInit = norm
	}
	if cfg.CloudChannel != "" {
		normCh, err := validateCloudChannelSetting(cfg.CloudChannel)
		if err != nil {
			return model.HostDefaults{}, fmt.Errorf("invalid cloud_channel in %s: %w", path, err)
		}
		cfg.CloudChannel = normCh
	}
	return cfg, nil
}

// GetDefaults returns host-wide default VM isolation, Tailscale, and cloud-init settings.
func (m *Manager) GetDefaults() model.HostDefaults {
	m.defaultsMu.Lock()
	defer m.defaultsMu.Unlock()
	return m.hostDefaults
}

// SetDefaults validates and atomically persists host-wide default VM settings to defaults.json.
func (m *Manager) SetDefaults(req model.UpdateHostDefaultsRequest) (model.HostDefaults, error) {
	var normalizedCI string
	if req.DefaultCloudInit != nil {
		_, norm, err := qemu.ValidateCustomCloudInit(*req.DefaultCloudInit)
		if err != nil {
			return model.HostDefaults{}, fmt.Errorf("%w: %v", ErrInvalid, err)
		}
		normalizedCI = norm
	}

	if req.DefaultVCPUs != nil && *req.DefaultVCPUs < 0 {
		return model.HostDefaults{}, fmt.Errorf("%w: default_vcpus must be >= 0", ErrInvalid)
	}
	if req.DefaultMemoryMB != nil && *req.DefaultMemoryMB != 0 && *req.DefaultMemoryMB < 512 {
		return model.HostDefaults{}, fmt.Errorf("%w: default_memory_mb must be 0 or >= 512", ErrInvalid)
	}
	if req.DefaultDiskGB != nil && *req.DefaultDiskGB != 0 && *req.DefaultDiskGB < 4 {
		return model.HostDefaults{}, fmt.Errorf("%w: default_disk_gb must be 0 or >= 4", ErrInvalid)
	}
	if req.HostMemReserveMB != nil && *req.HostMemReserveMB < 0 {
		return model.HostDefaults{}, fmt.Errorf("%w: host_mem_reserve_mb must be >= 0", ErrInvalid)
	}
	if req.HostDiskReserveGB != nil && *req.HostDiskReserveGB < 0 {
		return model.HostDefaults{}, fmt.Errorf("%w: host_disk_reserve_gb must be >= 0", ErrInvalid)
	}
	if req.MaxVMs != nil && *req.MaxVMs < 0 {
		return model.HostDefaults{}, fmt.Errorf("%w: max_vms must be >= 0", ErrInvalid)
	}
	if req.SnapshotKeep != nil && *req.SnapshotKeep < 0 {
		return model.HostDefaults{}, fmt.Errorf("%w: snapshot_keep must be >= 0", ErrInvalid)
	}

	var normalizedChannel string
	if req.CloudChannel != nil {
		normCh, err := validateCloudChannelSetting(*req.CloudChannel)
		if err != nil {
			return model.HostDefaults{}, fmt.Errorf("%w: %v", ErrInvalid, err)
		}
		normalizedChannel = normCh
	}

	m.defaultsMu.Lock()
	next := m.hostDefaults
	prevChannel := m.hostDefaults.CloudChannel
	if req.IsolateNetwork != nil {
		next.IsolateNetwork = *req.IsolateNetwork
	}
	if req.PureTailscaleSSH != nil {
		next.PureTailscaleSSH = *req.PureTailscaleSSH
	}
	if req.TailscaleAcceptRoutes != nil {
		next.TailscaleAcceptRoutes = *req.TailscaleAcceptRoutes
	}
	if req.Headless != nil {
		next.Headless = *req.Headless
	}
	if req.DefaultVCPUs != nil {
		next.DefaultVCPUs = *req.DefaultVCPUs
	}
	if req.DefaultMemoryMB != nil {
		next.DefaultMemoryMB = *req.DefaultMemoryMB
	}
	if req.DefaultDiskGB != nil {
		next.DefaultDiskGB = *req.DefaultDiskGB
	}
	if req.DefaultAutoStart != nil {
		next.DefaultAutoStart = *req.DefaultAutoStart
	}
	if req.HostMemReserveMB != nil {
		next.HostMemReserveMB = *req.HostMemReserveMB
	}
	if req.HostDiskReserveGB != nil {
		next.HostDiskReserveGB = *req.HostDiskReserveGB
	}
	if req.MaxVMs != nil {
		next.MaxVMs = *req.MaxVMs
	}
	if req.SnapshotKeep != nil {
		next.SnapshotKeep = *req.SnapshotKeep
	}
	if req.DefaultCloudInit != nil {
		next.DefaultCloudInit = normalizedCI
	}
	if req.CloudChannel != nil {
		next.CloudChannel = normalizedChannel
	}
	channelChanged := next.CloudChannel != prevChannel
	raw, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		m.defaultsMu.Unlock()
		return model.HostDefaults{}, err
	}
	raw = append(raw, '\n')
	if err := config.WriteFileAtomic(m.cfg.DefaultsPath(), raw, 0o600); err != nil {
		m.defaultsMu.Unlock()
		return model.HostDefaults{}, fmt.Errorf("write host defaults: %w", err)
	}
	m.hostDefaults = next
	m.defaultsMu.Unlock()

	m.emit("defaults.updated", "", next)
	if channelChanged {
		m.onCloudChannelChanged()
	}
	return next, nil
}

// ListRecipes returns all embedded built-in recipes merged with user recipes.
// User recipes override built-in recipes with the same name.
func (m *Manager) ListRecipes() ([]*model.Recipe, error) {
	m.recipesMu.Lock()
	defer m.recipesMu.Unlock()
	return recipes.LoadAll(m.cfg.RecipesDir())
}

// GetRecipe returns a single recipe by name, preferring user recipes over built-ins.
func (m *Manager) GetRecipe(name string) (*model.Recipe, error) {
	name = strings.TrimSpace(name)
	if err := recipes.ValidateName(name); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
	}

	m.recipesMu.Lock()
	defer m.recipesMu.Unlock()

	userPath := filepath.Join(m.cfg.RecipesDir(), name+".md")
	if b, err := os.ReadFile(userPath); err == nil {
		r, perr := recipes.Parse(string(b))
		if perr != nil {
			return nil, fmt.Errorf("%w: parse recipe %q: %v", ErrInvalid, name, perr)
		}
		r.BuiltIn = false
		return r, nil
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("read recipe %q: %w", name, err)
	}

	return nil, fmt.Errorf("%w: recipe %q not found", ErrNotFound, name)
}

// SaveRecipe parses, validates, and atomically saves a Markdown recipe to RecipesDir.
func (m *Manager) SaveRecipe(raw string) (*model.Recipe, error) {
	return m.saveRecipe(raw, true)
}

func (m *Manager) saveRecipe(raw string, allowOverwrite bool) (*model.Recipe, error) {
	r, err := recipes.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	r.BuiltIn = false

	m.recipesMu.Lock()
	if err := os.MkdirAll(m.cfg.RecipesDir(), 0o700); err != nil {
		m.recipesMu.Unlock()
		return nil, fmt.Errorf("create recipes dir: %w", err)
	}
	_ = os.Chmod(m.cfg.RecipesDir(), 0o700)
	dest := filepath.Join(m.cfg.RecipesDir(), r.Name+".md")
	if !allowOverwrite {
		if _, statErr := os.Stat(dest); statErr == nil {
			m.recipesMu.Unlock()
			return nil, fmt.Errorf("%w: recipe %q already exists (pass --force to overwrite)", ErrConflict, r.Name)
		}
	}
	if err := config.WriteFileAtomic(dest, []byte(r.Raw), 0o600); err != nil {
		m.recipesMu.Unlock()
		return nil, fmt.Errorf("write recipe %q: %w", r.Name, err)
	}
	m.recipesMu.Unlock()

	m.emit("recipe.updated", "", r)
	return r, nil
}

// DeleteRecipe deletes a user-saved recipe by name.
func (m *Manager) DeleteRecipe(name string) error {
	name = strings.TrimSpace(name)
	if err := recipes.ValidateName(name); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalid, err)
	}

	m.recipesMu.Lock()
	userPath := filepath.Join(m.cfg.RecipesDir(), name+".md")
	err := os.Remove(userPath)
	m.recipesMu.Unlock()

	if err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("%w: recipe %q not found", ErrNotFound, name)
		}
		return fmt.Errorf("delete recipe %q: %w", name, err)
	}

	m.emit("recipe.deleted", "", map[string]string{"name": name})
	return nil
}

const maxPullRecipeBytes = 256 * 1024

// PullRecipe fetches a Markdown recipe from an HTTPS URL (size-capped at 256 KiB),
// parses and validates it, forces any port forwards to host loopback (127.0.0.1),
// and saves it into RecipesDir (refusing to overwrite an existing recipe unless force is true).
func (m *Manager) PullRecipe(rawURL string, force bool) (*model.Recipe, error) {
	u, err := validatePullURL(rawURL)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	resp, err := newPullHTTPClient(10*time.Second, 5).Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch recipe %s: %w", u.String(), err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetch recipe %s: unexpected HTTP status %s", u.String(), resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxPullRecipeBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read recipe %s: %w", u.String(), err)
	}
	if len(body) > maxPullRecipeBytes {
		return nil, fmt.Errorf("%w: recipe from %s exceeds %d KiB limit", ErrInvalid, u.String(), maxPullRecipeBytes/1024)
	}
	sanitized, err := recipes.ForceLoopbackPorts(string(body))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	return m.saveRecipe(sanitized, force)
}

// SSHKeyInfo returns Omamox's managed Ed25519 SSH identity metadata,
// saved authorized public keys, and detected host SSH public key.
func (m *Manager) SSHKeyInfo() model.SSHKeyInfo {
	return model.SSHKeyInfo{
		PublicKey:      m.sshKey.PublicKey,
		Fingerprint:    m.sshKey.Fingerprint,
		PrivateKeyPath: m.sshKey.PrivateKeyPath,
		SSHConfigPath:  m.cfg.SSHConfigPath(),
		AuthorizedKeys: m.ListAuthorizedSSHKeys(),
		HostSSHKey:     m.hostDefaultSSHKey(),
	}
}

func (m *Manager) hostDefaultSSHKey() string {
	var raw string
	if m.ops.hostSSHKey != nil {
		raw = m.ops.hostSSHKey()
	} else {
		raw = config.DefaultSSHPublicKey()
	}
	for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if _, canonical, _, _, err := sshkeys.ParsePublicKey(trimmed); err == nil {
			return canonical
		}
		return trimmed
	}
	return ""
}

func (m *Manager) loadAuthorizedSSHKeys() []model.AuthorizedSSHKey {
	b, err := os.ReadFile(m.cfg.AuthorizedKeysPath())
	if err != nil {
		return []model.AuthorizedSSHKey{}
	}
	var keys []model.AuthorizedSSHKey
	if err := json.Unmarshal(b, &keys); err != nil || keys == nil {
		return []model.AuthorizedSSHKey{}
	}
	return keys
}

// maybeAutoAuthorizeHostSSHKey saves the host's default SSH public key (e.g. ~/.ssh/id_ed25519.pub)
// as "Host Key" on first boot when authorized_keys.json does not yet exist on disk.
// It never overrides an existing file (including one the user intentionally emptied).
func (m *Manager) maybeAutoAuthorizeHostSSHKey() {
	if _, err := os.Stat(m.cfg.AuthorizedKeysPath()); err == nil || !errors.Is(err, os.ErrNotExist) {
		return
	}
	raw := m.hostDefaultSSHKey()
	if raw == "" {
		return
	}
	kt, canonical, fp, _, err := sshkeys.ParsePublicKey(raw)
	if err != nil {
		return
	}
	entry := model.AuthorizedSSHKey{
		ID:          randomAuthorizedKeyID(nil),
		Label:       "Host Key",
		KeyType:     kt,
		PublicKey:   canonical,
		Fingerprint: fp,
		AddedAt:     time.Now().UTC(),
	}
	m.authKeysMu.Lock()
	defer m.authKeysMu.Unlock()
	if err := m.saveAuthorizedSSHKeysLocked([]model.AuthorizedSSHKey{entry}); err != nil {
		return
	}
	m.authKeys = []model.AuthorizedSSHKey{entry}
}

func (m *Manager) saveAuthorizedSSHKeysLocked(keys []model.AuthorizedSSHKey) error {
	if err := os.MkdirAll(m.cfg.KeysDir(), 0o700); err != nil {
		return fmt.Errorf("create keys dir: %w", err)
	}
	_ = os.Chmod(m.cfg.KeysDir(), 0o700)
	if keys == nil {
		keys = []model.AuthorizedSSHKey{}
	}
	raw, err := json.MarshalIndent(keys, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return config.WriteFileAtomic(m.cfg.AuthorizedKeysPath(), raw, 0o600)
}

// ListAuthorizedSSHKeys returns all user-managed SSH public keys injected into new VMs.
func (m *Manager) ListAuthorizedSSHKeys() []model.AuthorizedSSHKey {
	m.authKeysMu.Lock()
	defer m.authKeysMu.Unlock()
	out := make([]model.AuthorizedSSHKey, len(m.authKeys))
	copy(out, m.authKeys)
	return out
}

// AddAuthorizedSSHKeys validates and saves one or more newline-separated SSH public keys,
// skipping blank/comment lines, deduplicating by SHA256 fingerprint, and using the key's
// comment as fallback label when req.Label is empty.
func (m *Manager) AddAuthorizedSSHKeys(req model.AddSSHKeyRequest) ([]model.AuthorizedSSHKey, error) {
	reqLabel := strings.TrimSpace(req.Label)
	if strings.ContainsAny(reqLabel, "\r\n\x00") {
		return nil, fmt.Errorf("%w: invalid key label (must not contain newlines or NUL bytes)", ErrInvalid)
	}
	for _, r := range reqLabel {
		if r < 0x20 || r == 0x7f {
			return nil, fmt.Errorf("%w: invalid key label (must not contain control characters)", ErrInvalid)
		}
	}
	if len([]rune(reqLabel)) > 128 {
		return nil, fmt.Errorf("%w: key label too long (max 128 characters)", ErrInvalid)
	}

	type parsedKey struct {
		keyType     string
		canonical   string
		fingerprint string
		comment     string
	}
	var parsed []parsedKey
	normalized := strings.ReplaceAll(req.PublicKey, "\r\n", "\n")
	for idx, rawLine := range strings.Split(normalized, "\n") {
		trimmed := strings.TrimSpace(rawLine)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		kt, canonical, fp, comment, err := sshkeys.ParsePublicKey(rawLine)
		if err != nil {
			return nil, fmt.Errorf("%w: line %d: %v", ErrInvalid, idx+1, err)
		}
		parsed = append(parsed, parsedKey{
			keyType:     kt,
			canonical:   canonical,
			fingerprint: fp,
			comment:     comment,
		})
	}
	if len(parsed) == 0 {
		return nil, fmt.Errorf("%w: no SSH public keys provided", ErrInvalid)
	}

	m.authKeysMu.Lock()
	existingFP := make(map[string]bool, len(m.authKeys)+len(parsed))
	existingID := make(map[string]bool, len(m.authKeys)+len(parsed))
	for _, k := range m.authKeys {
		existingFP[k.Fingerprint] = true
		existingID[k.ID] = true
	}

	next := make([]model.AuthorizedSSHKey, len(m.authKeys), len(m.authKeys)+len(parsed))
	copy(next, m.authKeys)
	added := make([]model.AuthorizedSSHKey, 0, len(parsed))
	now := time.Now().UTC()

	for _, pk := range parsed {
		if existingFP[pk.fingerprint] {
			continue
		}
		existingFP[pk.fingerprint] = true
		id := randomAuthorizedKeyID(existingID)
		existingID[id] = true

		label := reqLabel
		if label != "" && len(parsed) > 1 {
			label = fmt.Sprintf("%s-%d", reqLabel, len(added)+1)
		}
		if label == "" {
			label = strings.TrimSpace(pk.comment)
			if len([]rune(label)) > 128 {
				label = string([]rune(label)[:128])
			}
		}
		if label == "" {
			suffix := strings.TrimPrefix(id, "key-")
			if len(suffix) > 6 {
				suffix = suffix[:6]
			}
			label = shortSSHKeyType(pk.keyType) + "-" + suffix
		}

		entry := model.AuthorizedSSHKey{
			ID:          id,
			Label:       label,
			KeyType:     pk.keyType,
			PublicKey:   pk.canonical,
			Fingerprint: pk.fingerprint,
			AddedAt:     now,
		}
		next = append(next, entry)
		added = append(added, entry)
	}

	if len(added) > 0 {
		if err := m.saveAuthorizedSSHKeysLocked(next); err != nil {
			m.authKeysMu.Unlock()
			return nil, fmt.Errorf("write authorized keys: %w", err)
		}
		m.authKeys = next
	}
	m.authKeysMu.Unlock()

	if len(added) > 0 {
		m.emit("sshkeys.updated", "", m.SSHKeyInfo())
	}
	return added, nil
}

// DeleteAuthorizedSSHKey removes a saved authorized SSH public key matching id or label.
func (m *Manager) DeleteAuthorizedSSHKey(id string) error {
	target := strings.TrimSpace(id)
	if target == "" {
		return fmt.Errorf("%w: key id or label is required", ErrInvalid)
	}

	m.authKeysMu.Lock()
	matchIdx := -1
	for i, k := range m.authKeys {
		if k.ID == target {
			matchIdx = i
			break
		}
	}
	if matchIdx < 0 {
		for i, k := range m.authKeys {
			if k.Label == target {
				matchIdx = i
				break
			}
		}
	}
	if matchIdx < 0 {
		m.authKeysMu.Unlock()
		return fmt.Errorf("%w: authorized ssh key %q not found", ErrNotFound, target)
	}

	next := make([]model.AuthorizedSSHKey, 0, len(m.authKeys)-1)
	next = append(next, m.authKeys[:matchIdx]...)
	next = append(next, m.authKeys[matchIdx+1:]...)
	if err := m.saveAuthorizedSSHKeysLocked(next); err != nil {
		m.authKeysMu.Unlock()
		return fmt.Errorf("write authorized keys: %w", err)
	}
	m.authKeys = next
	m.authKeysMu.Unlock()

	m.emit("sshkeys.updated", "", m.SSHKeyInfo())
	return nil
}

func randomAuthorizedKeyID(existing map[string]bool) string {
	for range 16 {
		var b [4]byte
		if _, err := rand.Read(b[:]); err == nil {
			cand := "key-" + hex.EncodeToString(b[:])
			if !existing[cand] {
				return cand
			}
		}
	}
	return fmt.Sprintf("key-%08x", time.Now().UnixNano()&0xffffffff)
}

func shortSSHKeyType(keyType string) string {
	switch keyType {
	case "ssh-ed25519":
		return "ed25519"
	case "ssh-rsa":
		return "rsa"
	case "sk-ssh-ed25519@openssh.com":
		return "sk-ed25519"
	case "sk-ecdsa-sha2-nistp256@openssh.com":
		return "sk-ecdsa"
	default:
		return strings.TrimPrefix(keyType, "ecdsa-sha2-")
	}
}

// PrepScript returns the golden image first-boot provisioning setup script.
func (m *Manager) PrepScript() string { return qemu.GoldenImagePrepScript() }

type tailscaleDiskConfig struct {
	DefaultTags    string `json:"default_tags,omitempty"`
	TailscaleSSH   *bool  `json:"tailscale_ssh,omitempty"`
	HostnamePrefix string `json:"hostname_prefix,omitempty"`
}

type tailscaleOAuthConfig struct {
	ClientID     string `json:"client_id"`
	ClientSecret string `json:"client_secret"`
}

func (m *Manager) detectHostTailscale() qemu.HostTailscaleStatus {
	if m.ops.detectHostTailscale != nil {
		return m.ops.detectHostTailscale()
	}
	return qemu.DetectHostTailscale()
}

func (m *Manager) tailscaleServeStatus() (bool, string) {
	addr := strings.TrimSpace(m.cfg.ListenAddr)
	if addr == "" {
		addr = config.DefaultListenAddr
	}
	if m.ops.tailscaleServeStatus != nil {
		return m.ops.tailscaleServeStatus(addr)
	}
	return qemu.TailscaleServeStatusForTarget(addr)
}

func (m *Manager) setTailscaleServe(enable bool, targetURL string) (string, error) {
	if m.ops.setTailscaleServe != nil {
		return m.ops.setTailscaleServe(enable, targetURL)
	}
	return qemu.SetTailscaleServe(enable, targetURL)
}

func (m *Manager) mintTailscaleKey(clientID, clientSecret, tags string, ephemeral bool) (string, error) {
	if m.ops.mintTailscaleKey != nil {
		return m.ops.mintTailscaleKey(clientID, clientSecret, tags, ephemeral)
	}
	return qemu.MintTailscaleOAuthKey(clientID, clientSecret, tags, ephemeral)
}

func (m *Manager) guestTailscaleLogout(sockPath string, timeout time.Duration) error {
	if m.ops.guestTailscaleLogout != nil {
		return m.ops.guestTailscaleLogout(sockPath, timeout)
	}
	return qemu.GuestTailscaleLogout(sockPath, timeout)
}

func (m *Manager) convertSnapshot(srcPath, snapName, destPath string) error {
	if m.ops.convertSnapshot != nil {
		return m.ops.convertSnapshot(srcPath, snapName, destPath)
	}
	return qemu.ConvertSnapshot(srcPath, snapName, destPath)
}

func (m *Manager) readProcSample(pid int) (qemu.ProcSample, error) {
	if m.ops.readProcSample != nil {
		return m.ops.readProcSample(pid)
	}
	return qemu.ReadProcSample(pid)
}

func (m *Manager) deleteProcSample(pid int) {
	if pid <= 0 {
		return
	}
	m.procMu.Lock()
	delete(m.procSamples, pid)
	m.procMu.Unlock()
}

func (m *Manager) loadTailscaleDiskConfigLocked() (defaultTags string, tsSSH bool, hostnamePrefix string) {
	tsSSH = true
	b, err := os.ReadFile(m.cfg.TailscaleConfigPath())
	if err != nil {
		return "", tsSSH, ""
	}
	var dc tailscaleDiskConfig
	if err := json.Unmarshal(b, &dc); err != nil {
		return "", tsSSH, ""
	}
	if validated, err := qemu.ValidateTailscaleTags(dc.DefaultTags); err == nil {
		defaultTags = validated
	}
	if dc.TailscaleSSH != nil {
		tsSSH = *dc.TailscaleSSH
	}
	if p := strings.TrimSpace(dc.HostnamePrefix); p != "" && validHostnamePrefixRe.MatchString(p) {
		hostnamePrefix = p
	}
	return defaultTags, tsSSH, hostnamePrefix
}

func (m *Manager) loadTailscaleOAuthLocked() (clientID, clientSecret string) {
	b, err := os.ReadFile(m.cfg.TailscaleOAuthPath())
	if err != nil {
		return "", ""
	}
	var oc tailscaleOAuthConfig
	if err := json.Unmarshal(b, &oc); err != nil {
		return "", ""
	}
	id := strings.TrimSpace(oc.ClientID)
	sec := strings.TrimSpace(oc.ClientSecret)
	if id == "" || sec == "" {
		return "", ""
	}
	return id, sec
}

func (m *Manager) activeTailscaleAuthKeyLocked() (key string, envOverride bool) {
	if envKey := strings.TrimSpace(os.Getenv("OMAMOX_TAILSCALE_AUTHKEY")); envKey != "" {
		return envKey, true
	}
	if b, err := os.ReadFile(m.cfg.TailscaleKeyPath()); err == nil {
		if k := strings.TrimSpace(string(b)); k != "" {
			return k, false
		}
	}
	return "", false
}

func (m *Manager) tailscaleHostname(vmName string) string {
	m.tsMu.Lock()
	_, _, prefix := m.loadTailscaleDiskConfigLocked()
	m.tsMu.Unlock()
	if prefix != "" {
		return prefix + "-" + vmName
	}
	return vmName
}

// TailscaleStatus returns Omamox's Tailnet enrollment configuration (with masked key/OAuth hints)
// alongside live host Tailscale and Serve status.
func (m *Manager) TailscaleStatus() model.TailscaleConfig {
	m.tsMu.Lock()
	defaultTags, tsSSH, prefix := m.loadTailscaleDiskConfigLocked()
	key, envOverride := m.activeTailscaleAuthKeyLocked()
	oauthID, oauthSecret := m.loadTailscaleOAuthLocked()
	m.tsMu.Unlock()

	oauthConfigured := oauthID != "" && oauthSecret != ""
	hostTS := m.detectHostTailscale()
	serveEnabled, serveURL := m.tailscaleServeStatus()

	return model.TailscaleConfig{
		Configured:        key != "" || oauthConfigured,
		KeyHint:           maskTailscaleKey(key),
		EnvOverride:       envOverride,
		DefaultTags:       defaultTags,
		TailscaleSSH:      tsSSH,
		HostTailnet:       hostTS.Tailnet,
		HostTailscaleIP:   hostTS.IP,
		HostConnected:     hostTS.Connected,
		OAuthConfigured:   oauthConfigured,
		OAuthClientIDHint: maskOAuthClientID(oauthID),
		HostnamePrefix:    prefix,
		ServeEnabled:      serveEnabled,
		ServeURL:          serveURL,
	}
}

// SetTailscaleConfig validates and persists Omamox's Tailscale auth key (0600),
// OAuth client credentials (0600), hostname prefix, and default options.
func (m *Manager) SetTailscaleConfig(req model.UpdateTailscaleRequest) (model.TailscaleConfig, error) {
	tags, err := qemu.ValidateTailscaleTags(req.DefaultTags)
	if err != nil {
		return model.TailscaleConfig{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	authKey := strings.TrimSpace(req.AuthKey)
	if authKey != "" {
		if err := validateTailscaleAuthKey(authKey); err != nil {
			return model.TailscaleConfig{}, err
		}
	}

	oauthID := strings.TrimSpace(req.OAuthClientID)
	oauthSecret := strings.TrimSpace(req.OAuthClientSecret)
	if (oauthID != "") != (oauthSecret != "") {
		return model.TailscaleConfig{}, fmt.Errorf("%w: both oauth_client_id and oauth_client_secret are required", ErrInvalid)
	}
	if oauthID != "" {
		if err := validateTailscaleOAuthCred(oauthID, "oauth_client_id"); err != nil {
			return model.TailscaleConfig{}, err
		}
		if err := validateTailscaleOAuthCred(oauthSecret, "oauth_client_secret"); err != nil {
			return model.TailscaleConfig{}, err
		}
	}

	var prefixVal string
	if req.HostnamePrefix != nil {
		prefixVal = strings.TrimSpace(*req.HostnamePrefix)
		if prefixVal != "" && !validHostnamePrefixRe.MatchString(prefixVal) {
			return model.TailscaleConfig{}, fmt.Errorf("%w: invalid hostname_prefix %q (must match ^[a-zA-Z0-9][a-zA-Z0-9-]{0,31}$)", ErrInvalid, prefixVal)
		}
	}

	m.tsMu.Lock()
	curTags, curSSH, curPrefix := m.loadTailscaleDiskConfigLocked()
	newSSH := curSSH
	if req.TailscaleSSH != nil {
		newSSH = *req.TailscaleSSH
	}
	newPrefix := curPrefix
	if req.HostnamePrefix != nil {
		newPrefix = prefixVal
	}
	newTags := tags
	// Preserve existing tags when caller only updates hostname_prefix (e.g. `tailscale set-prefix`).
	if req.DefaultTags == "" && authKey == "" && oauthID == "" && req.TailscaleSSH == nil && req.HostnamePrefix != nil {
		newTags = curTags
	}

	if authKey != "" || oauthID != "" {
		if err := os.MkdirAll(m.cfg.KeysDir(), 0o700); err != nil {
			m.tsMu.Unlock()
			return model.TailscaleConfig{}, fmt.Errorf("create keys dir: %w", err)
		}
		_ = os.Chmod(m.cfg.KeysDir(), 0o700)
	}

	if authKey != "" {
		if err := config.WriteFileAtomic(m.cfg.TailscaleKeyPath(), []byte(authKey+"\n"), 0o600); err != nil {
			m.tsMu.Unlock()
			return model.TailscaleConfig{}, fmt.Errorf("write tailscale key: %w", err)
		}
	}
	if oauthID != "" {
		rawOAuth, err := json.MarshalIndent(tailscaleOAuthConfig{
			ClientID:     oauthID,
			ClientSecret: oauthSecret,
		}, "", "  ")
		if err != nil {
			m.tsMu.Unlock()
			return model.TailscaleConfig{}, err
		}
		rawOAuth = append(rawOAuth, '\n')
		if err := config.WriteFileAtomic(m.cfg.TailscaleOAuthPath(), rawOAuth, 0o600); err != nil {
			m.tsMu.Unlock()
			return model.TailscaleConfig{}, fmt.Errorf("write tailscale oauth config: %w", err)
		}
	}

	diskCfg := tailscaleDiskConfig{
		DefaultTags:    newTags,
		TailscaleSSH:   &newSSH,
		HostnamePrefix: newPrefix,
	}
	raw, err := json.MarshalIndent(diskCfg, "", "  ")
	if err != nil {
		m.tsMu.Unlock()
		return model.TailscaleConfig{}, err
	}
	raw = append(raw, '\n')
	if err := config.WriteFileAtomic(m.cfg.TailscaleConfigPath(), raw, 0o600); err != nil {
		m.tsMu.Unlock()
		return model.TailscaleConfig{}, fmt.Errorf("write tailscale config: %w", err)
	}
	m.tsMu.Unlock()

	status := m.TailscaleStatus()
	m.emit("tailscale.updated", "", status)
	return status, nil
}

// SetTailscaleServe enables or disables Tailscale Serve HTTPS exposure for listenAddr
// and returns the refreshed TailscaleStatus.
func (m *Manager) SetTailscaleServe(enable bool, listenAddr string) (model.TailscaleConfig, error) {
	addr := strings.TrimSpace(listenAddr)
	if addr == "" {
		addr = m.cfg.ListenAddr
	}
	targetURL := addr
	if !strings.HasPrefix(targetURL, "http://") && !strings.HasPrefix(targetURL, "https://") {
		if strings.HasPrefix(targetURL, ":") {
			targetURL = "127.0.0.1" + targetURL
		} else if strings.HasPrefix(targetURL, "0.0.0.0:") {
			targetURL = "127.0.0.1:" + strings.TrimPrefix(targetURL, "0.0.0.0:")
		} else if strings.HasPrefix(targetURL, "[::]:") {
			targetURL = "127.0.0.1:" + strings.TrimPrefix(targetURL, "[::]:")
		}
		targetURL = "http://" + targetURL
	}
	if _, err := m.setTailscaleServe(enable, targetURL); err != nil {
		return model.TailscaleConfig{}, err
	}
	status := m.TailscaleStatus()
	m.emit("tailscale.updated", "", status)
	return status, nil
}

// ClearTailscaleKey deletes Omamox's saved Tailscale auth key and OAuth client files.
func (m *Manager) ClearTailscaleKey() error {
	m.tsMu.Lock()
	errKey := os.Remove(m.cfg.TailscaleKeyPath())
	errOAuth := os.Remove(m.cfg.TailscaleOAuthPath())
	m.tsMu.Unlock()
	if errKey != nil && !errors.Is(errKey, os.ErrNotExist) {
		return fmt.Errorf("remove tailscale key: %w", errKey)
	}
	if errOAuth != nil && !errors.Is(errOAuth, os.ErrNotExist) {
		return fmt.Errorf("remove tailscale oauth config: %w", errOAuth)
	}
	m.emit("tailscale.updated", "", m.TailscaleStatus())
	return nil
}

func (m *Manager) resolveTailscaleKeyForVM(tags string) (string, error) {
	m.tsMu.Lock()
	oauthID, oauthSecret := m.loadTailscaleOAuthLocked()
	savedKey, _ := m.activeTailscaleAuthKeyLocked()
	m.tsMu.Unlock()

	if oauthID != "" && oauthSecret != "" {
		minted, err := m.mintTailscaleKey(oauthID, oauthSecret, tags, true)
		if err != nil {
			return "", fmt.Errorf("mint tailscale oauth key: %w", err)
		}
		return minted, nil
	}
	return savedKey, nil
}

func (m *Manager) resolveTailscaleForCreate(req model.CreateVMRequest) (enabled, tsSSH bool, tags, authKey string, err error) {
	reqTags, err := qemu.ValidateTailscaleTags(req.TailscaleTags)
	if err != nil {
		return false, false, "", "", fmt.Errorf("%w: %v", ErrInvalid, err)
	}

	m.tsMu.Lock()
	defTags, defSSH, _ := m.loadTailscaleDiskConfigLocked()
	savedKey, _ := m.activeTailscaleAuthKeyLocked()
	oauthID, oauthSecret := m.loadTailscaleOAuthLocked()
	m.tsMu.Unlock()

	perVMKey := strings.TrimSpace(req.TailscaleAuthKey)
	oauthConfigured := oauthID != "" && oauthSecret != ""
	hasAnyAuth := perVMKey != "" || oauthConfigured || savedKey != ""

	if req.Tailscale != nil {
		enabled = *req.Tailscale
	} else {
		enabled = hasAnyAuth
	}
	if !enabled {
		return false, false, "", "", nil
	}

	tsSSH = defSSH
	if req.TailscaleSSH != nil {
		tsSSH = *req.TailscaleSSH
	}
	tags = reqTags
	if tags == "" {
		tags = defTags
	}

	if perVMKey != "" {
		authKey = perVMKey
	} else if oauthConfigured {
		minted, mintErr := m.mintTailscaleKey(oauthID, oauthSecret, tags, true)
		if mintErr != nil {
			return false, false, "", "", fmt.Errorf("mint tailscale oauth key: %w", mintErr)
		}
		authKey = strings.TrimSpace(minted)
	} else {
		authKey = savedKey
	}

	if authKey == "" {
		return false, false, "", "", fmt.Errorf("%w: tailscale enabled but no auth key configured (run 'omamox tailscale set-key <key>', 'omamox tailscale set-oauth', or pass --tailscale-key)", ErrInvalid)
	}
	if err := validateTailscaleAuthKey(authKey); err != nil {
		return false, false, "", "", err
	}
	return true, tsSSH, tags, authKey, nil
}

func validateTailscaleAuthKey(key string) error {
	k := strings.TrimSpace(key)
	if len(k) < 8 || len(k) > 512 {
		return fmt.Errorf("%w: invalid tailscale auth key length", ErrInvalid)
	}
	if strings.ContainsAny(k, " \t\r\n\x00") {
		return fmt.Errorf("%w: invalid tailscale auth key (must not contain whitespace or control characters)", ErrInvalid)
	}
	return nil
}

func validateTailscaleOAuthCred(val, label string) error {
	v := strings.TrimSpace(val)
	if len(v) < 1 || len(v) > 512 {
		return fmt.Errorf("%w: invalid %s length", ErrInvalid, label)
	}
	if strings.ContainsAny(v, " \t\r\n\x00") {
		return fmt.Errorf("%w: invalid %s (must not contain whitespace or control characters)", ErrInvalid, label)
	}
	return nil
}

func maskOAuthClientID(id string) string {
	v := strings.TrimSpace(id)
	if v == "" {
		return ""
	}
	if len(v) <= 8 {
		return "****"
	}
	return v[:4] + "..." + v[len(v)-4:]
}

func maskTailscaleKey(key string) string {
	k := strings.TrimSpace(key)
	if k == "" {
		return ""
	}
	if len(k) <= 8 {
		return "****"
	}
	last4 := k[len(k)-4:]
	if strings.HasPrefix(k, "tskey-auth-") {
		if len(k) > len("tskey-auth-")+4 {
			return "tskey-auth-..." + last4
		}
		return "tskey-auth-..."
	}
	if strings.HasPrefix(k, "tskey-") && len(k) > len("tskey-")+4 {
		return "tskey-..." + last4
	}
	return "..." + last4
}

// VMPaths returns all filesystem and runtime socket paths for a VM.
// For VMs claimed from the standby pool, paths resolve against RuntimeName.
func (m *Manager) VMPaths(name string) qemu.VMPaths {
	runtimeName := name
	if vm, err := m.store.GetVM(name); err == nil && vm != nil {
		runtimeName = vm.EffectiveRuntimeName()
	}
	return qemu.ResolveVMPaths(m.cfg.VMDir(runtimeName), m.cfg.VMRunDir(runtimeName))
}

func (m *Manager) vmPathsFor(vm *model.VM) qemu.VMPaths {
	runtimeName := vm.EffectiveRuntimeName()
	return qemu.ResolveVMPaths(m.cfg.VMDir(runtimeName), m.cfg.VMRunDir(runtimeName))
}

// ListVMs returns all user-facing VMs sorted by name (excluding internal standby pool VMs).
func (m *Manager) ListVMs() []*model.VM {
	all := m.store.ListVMs()
	out := make([]*model.VM, 0, len(all))
	for _, vm := range all {
		if vm.PoolStandby {
			continue
		}
		out = append(out, vm)
	}
	return out
}

// GetVM returns a single VM reconciled against live QEMU state.
// If reconciliation discovers a new bridge IP or state change, ssh_config is synced and events are emitted.
func (m *Manager) GetVM(name string) (*model.VM, error) {
	unlock := m.lockVM(name)
	defer unlock()

	vm, err := m.store.GetVM(name)
	if err != nil {
		return nil, err
	}
	updated := m.reconcileAndPublishLocked(vm)
	if updated.Ephemeral && updated.State == model.StateStopped {
		if _, err := m.store.GetVM(name); err != nil {
			return nil, err
		}
	}
	return updated, nil
}

// CreateVM creates a new Omarchy Tiny or Full Omarchy VM instance, allocates
// networking and disk storage, generates its NoCloud seed ISO (injecting
// Omamox's managed SSH key + optional user key + user/password/autologin/mode),
// and optionally starts it immediately. When StartNow is true and a matching
// pre-warmed standby VM is ready in the pool, CreateVM claims and resumes it
// in sub-second time via QMP + qemu-guest-agent guest-exec.
func (m *Manager) CreateVM(req model.CreateVMRequest) (*model.VM, error) {
	spec, err := m.validateCreateRequest(req)
	if err != nil {
		return nil, err
	}
	if claimed, ok, err := m.tryClaimStandby(spec); ok || err != nil {
		return claimed, err
	}
	vm, err := m.createVM(spec)
	if err != nil {
		return nil, err
	}
	if spec.startNow {
		return m.StartVM(vm.Name)
	}
	return vm, nil
}

func (m *Manager) createVM(spec validatedCreateSpec) (*model.VM, error) {
	name := spec.name
	diskGB := spec.diskGB

	unlock := m.lockVM(name)
	defer unlock()

	m.catMu.Lock()
	if m.vmNameOrRuntimeExistsLocked(name) {
		m.catMu.Unlock()
		return nil, fmt.Errorf("%w: vm %q already exists", ErrExists, name)
	}
	if err := m.checkCreateQuotasLocked(spec.memMB); err != nil {
		m.catMu.Unlock()
		return nil, err
	}

	var baseImg *model.Image
	if spec.image != "" {
		img, err := m.store.GetImage(spec.image)
		if err != nil {
			m.catMu.Unlock()
			return nil, fmt.Errorf("%w: base image %q not found", ErrNotFound, spec.image)
		}
		if img.Kind != model.ImageKindBase {
			m.catMu.Unlock()
			return nil, fmt.Errorf("%w: image %q is %q, not a base disk template", ErrInvalid, spec.image, img.Kind)
		}
		if _, err := os.Stat(img.Path); err != nil {
			m.catMu.Unlock()
			return nil, fmt.Errorf("base image file missing (%s): %w", img.Path, err)
		}
		if img.VirtualSize > 0 {
			minDiskGB := int((img.VirtualSize + (1 << 30) - 1) / (1 << 30))
			if spec.explicitDisk > 0 && spec.explicitDisk < minDiskGB {
				m.catMu.Unlock()
				return nil, fmt.Errorf("%w: disk_gb (%dG) is smaller than base image %q virtual size (%dG)", ErrInvalid, spec.explicitDisk, img.Name, minDiskGB)
			}
			diskGB = max(diskGB, minDiskGB)
		}
		baseImg = img
	}

	if spec.iso != "" {
		if _, err := m.resolveISOPath(spec.iso); err != nil {
			m.catMu.Unlock()
			return nil, err
		}
	}
	if spec.virtIOWinISO != "" {
		if _, err := m.resolveISOPath(spec.virtIOWinISO); err != nil {
			m.catMu.Unlock()
			return nil, err
		}
	}

	// Reserve VM's own PortForwards before allocating SSHPort so they never collide.
	usedPorts := m.usedPortsLocked("")
	var reservedPorts []int
	for _, pf := range spec.portForwards {
		if usedPorts[pf.HostPort] {
			m.catMu.Unlock()
			return nil, fmt.Errorf("%w: host port %d is already in use", ErrConflict, pf.HostPort)
		}
		usedPorts[pf.HostPort] = true
		reservedPorts = append(reservedPorts, pf.HostPort)
	}

	sshPort := 0
	if spec.netMode == "user" && !spec.noSSHForward && !spec.pureTailscaleSSH {
		port, err := m.allocateSSHPortExcluding(usedPorts)
		if err != nil {
			m.catMu.Unlock()
			return nil, err
		}
		sshPort = port
		reservedPorts = append(reservedPorts, sshPort)
	}

	macAddr := m.allocateMACAddressLocked()
	m.pendingVMs[name] = spec.memMB
	for _, p := range reservedPorts {
		m.pendingPorts[p] = struct{}{}
	}
	m.pendingMACs[macAddr] = struct{}{}
	m.catMu.Unlock()

	releasePending := func() {
		m.catMu.Lock()
		delete(m.pendingVMs, name)
		for _, p := range reservedPorts {
			delete(m.pendingPorts, p)
		}
		delete(m.pendingMACs, macAddr)
		m.catMu.Unlock()
	}
	released := false
	defer func() {
		if !released {
			releasePending()
		}
	}()

	paths := qemu.ResolveVMPaths(m.cfg.VMDir(name), m.cfg.VMRunDir(name))
	cleanup, err := reserveVMDirs(paths)
	if err != nil {
		return nil, err
	}

	caps := m.ops.detect()
	machineType := caps.DefaultMachine
	if machineType == "" {
		machineType = "q35"
	}

	vm := &model.VM{
		Name:              name,
		InstanceID:        generateInstanceID(),
		Image:             spec.image,
		ISO:               spec.iso,
		Mode:              spec.mode,
		Preset:            spec.preset,
		VCPUs:             spec.vcpus,
		MemoryMB:          spec.memMB,
		DiskGB:            diskGB,
		TinyMode:          spec.tinyMode,
		UEFI:                  spec.uefi,
		Ephemeral:             spec.ephemeral,
		Headless:              spec.headless,
		GPUAccel:              spec.gpuAccel,
		Windows:               spec.windows,
		TPM:                   spec.tpm,
		SecureBoot:            spec.secureBoot,
		VirtIOWinISO:          spec.virtIOWinISO,
		PCIDevices:            append([]string(nil), spec.pciDevices...),
		LookingGlassMB:        spec.lookingGlassMB,
		Arch:                  runtime.GOARCH,
		MachineType:       machineType,
		NetworkMode:       spec.netMode,
		BridgeName:        spec.bridgeName,
		MACAddress:        macAddr,
		SSHPort:           sshPort,
		PortForwards:      spec.portForwards,
		Shares:            spec.shares,
		SSHPublicKey:      spec.storedPubKey,
		Username:          spec.username,
		PasswordSet:       spec.password != "",
		PasswordlessLogin: spec.passwordless,
		AutoStart:         spec.autoStart,
		Tailscale:             spec.tsEnabled,
		TailscaleSSH:          spec.tsSSH,
		TailscaleTags:         spec.tsTags,
		IsolateNetwork:        spec.isolateNetwork,
		PureTailscaleSSH:      spec.pureTailscaleSSH,
		NoSSHForward:          spec.noSSHForward,
		TailscaleAcceptRoutes: cloneBoolPtr(spec.tsAcceptRoutes),
		CloudInit:             spec.cloudInit,
		Notes:                 spec.notes,
		State:             model.StateStopped,
		CreatedAt:         time.Now().UTC(),
	}

	// Run independent VM preparation steps concurrently (disk creation, seed/unattend ISO, OVMF_VARS & TPM state)
	prepTasks := []func() error{
		func() error {
			if baseImg != nil {
				return m.ops.createOverlayDisk(paths.Disk, baseImg.Path, baseImg.Format, diskGB)
			}
			return m.ops.createBlankDisk(paths.Disk, diskGB)
		},
		func() error {
			if vm.Windows {
				// Fresh Windows ISO install: write pure-Go Autounattend.xml seed ISO.
				// Clones from a sealed master Windows template skip cloud-init seed generation.
				if vm.ISO != "" {
					if err := qemu.WriteWindowsUnattendISO(paths.SeedISO, qemu.WindowsUnattendOptions{
						Hostname: vm.Name,
						Username: vm.Username,
						Password: spec.password,
					}); err != nil {
						return fmt.Errorf("write windows autounattend iso: %w", err)
					}
				}
				return nil
			}
			if err := writeBootstrapSecrets(paths.BootstrapFile, spec.password, spec.tsAuthKey); err != nil {
				return fmt.Errorf("write bootstrap secrets: %w", err)
			}
			if err := m.writeSeedISO(vm, paths, spec.password, spec.tsAuthKey); err != nil {
				return fmt.Errorf("write seed.iso: %w", err)
			}
			return nil
		},
		func() error {
			hasSidecarOVMF := false
			if baseImg != nil {
				sidecarOVMF := imageOVMFVarsSidecar(baseImg.Path)
				if fi, statErr := os.Stat(sidecarOVMF); statErr == nil && fi.Mode().IsRegular() {
					if err := qemu.CopyFile(sidecarOVMF, paths.OVMFVarsQCOW2); err != nil {
						return fmt.Errorf("clone template OVMF_VARS: %w", err)
					}
					hasSidecarOVMF = true
				}
				sidecarTPM := imageTPMSidecarDir(baseImg.Path)
				if fi, statErr := os.Stat(sidecarTPM); statErr == nil && fi.IsDir() {
					if err := copyDir(sidecarTPM, paths.TPMDir); err != nil {
						return fmt.Errorf("clone template TPM state: %w", err)
					}
				}
			}
			if !hasSidecarOVMF && vm.UEFI && m.ops.ensureOVMFVars != nil {
				ovmfCaps := caps
				if vm.SecureBoot && ovmfCaps.OVMFSecbootVarsPath != "" {
					ovmfCaps.OVMFVarsPath = ovmfCaps.OVMFSecbootVarsPath
				}
				return m.ops.ensureOVMFVars(paths, ovmfCaps, m.cfg.CacheDir())
			}
			return nil
		},
	}
	if err := runParallel(prepTasks...); err != nil {
		cleanup()
		return nil, err
	}

	if info, err := m.ops.inspectDisk(paths.Disk); err == nil && info != nil {
		vm.DiskActual = info.ActualSize
		vm.DiskVirtual = info.VirtualSize
	} else if st, err := os.Stat(paths.Disk); err == nil {
		vm.DiskActual = st.Size()
		vm.DiskVirtual = int64(diskGB) * 1024 * 1024 * 1024
	}

	m.catMu.Lock()
	err = m.store.CreateVM(vm)
	delete(m.pendingVMs, name)
	for _, p := range reservedPorts {
		delete(m.pendingPorts, p)
	}
	delete(m.pendingMACs, macAddr)
	released = true
	m.catMu.Unlock()
	if err != nil {
		cleanup()
		return nil, err
	}

	_ = m.syncSSHConfig()
	m.emit("vm.updated", vm.Name, vm)
	return vm, nil
}

// UpdateVM updates VM configuration fields. Hardware, mode, and provisioning
// updates require the VM to be stopped; notes and auto_start can change live.
func (m *Manager) UpdateVM(name string, req model.UpdateVMRequest) (*model.VM, error) {
	if req.Shares != nil {
		if err := validateShares(req.Shares); err != nil {
			return nil, err
		}
	}
	if req.PortForwards != nil {
		if err := validatePortForwards(req.PortForwards); err != nil {
			return nil, err
		}
	}

	unlock := m.lockVM(name)
	defer unlock()

	vm, err := m.store.GetVM(name)
	if err != nil {
		return nil, err
	}
	vm = m.reconcileAndPublishLocked(vm)

	needsStopped := req.VCPUs != nil || req.MemoryMB != nil || req.DiskGB != nil ||
		req.Mode != nil || req.TinyMode != nil || req.PasswordlessLogin != nil ||
		req.ISO != nil || req.PortForwards != nil || req.Shares != nil || req.Headless != nil || req.GPUAccel != nil ||
		req.Windows != nil || req.TPM != nil || req.SecureBoot != nil ||
		req.VirtIOWinISO != nil || req.PCIDevices != nil || req.LookingGlassMB != nil

	if needsStopped && vm.State != model.StateStopped && vm.State != model.StateError {
		return nil, fmt.Errorf("%w: stop VM %q before modifying hardware or boot settings", ErrConflict, name)
	}

	var normPCIDevices []string
	if req.PCIDevices != nil {
		var pciErr error
		normPCIDevices, pciErr = qemu.ValidatePCIDevices(req.PCIDevices)
		if pciErr != nil {
			return nil, fmt.Errorf("%w: %v", ErrInvalid, pciErr)
		}
	}
	if req.LookingGlassMB != nil && *req.LookingGlassMB != 0 && (*req.LookingGlassMB < 16 || *req.LookingGlassMB > 512) {
		return nil, fmt.Errorf("%w: looking_glass_mb must be 0 or between 16 and 512 (got %d)", ErrInvalid, *req.LookingGlassMB)
	}
	if req.VirtIOWinISO != nil && strings.TrimSpace(*req.VirtIOWinISO) != "" {
		if _, err := m.resolveISOPath(strings.TrimSpace(*req.VirtIOWinISO)); err != nil {
			return nil, err
		}
	}
	if req.SecureBoot != nil && *req.SecureBoot && !vm.UEFI {
		return nil, fmt.Errorf("%w: secure_boot requires UEFI", ErrInvalid)
	}
	if vm.IsolateNetwork {
		if len(normPCIDevices) > 0 {
			return nil, fmt.Errorf("%w: isolate_network cannot be combined with PCI device passthrough", ErrInvalid)
		}
		if len(req.PortForwards) > 0 {
			return nil, fmt.Errorf("%w: isolate_network cannot be combined with host port forwards", ErrInvalid)
		}
	}

	var newMode string
	var newTiny bool
	modeChanged := req.Mode != nil || req.TinyMode != nil
	if modeChanged {
		modeStr := ""
		if req.Mode != nil {
			modeStr = *req.Mode
		}
		if newMode, newTiny, err = resolveMode(modeStr, req.TinyMode); err != nil {
			return nil, err
		}
	}

	if req.VCPUs != nil && *req.VCPUs < 1 {
		return nil, fmt.Errorf("%w: vcpus must be >= 1", ErrInvalid)
	}
	if req.MemoryMB != nil && *req.MemoryMB < 512 {
		return nil, fmt.Errorf("%w: memory_mb must be >= 512", ErrInvalid)
	}
	if req.DiskGB != nil && *req.DiskGB < vm.DiskGB {
		return nil, fmt.Errorf("%w: disk cannot be shrunk (%dG -> %dG)", ErrInvalid, vm.DiskGB, *req.DiskGB)
	}
	if req.ISO != nil && strings.TrimSpace(*req.ISO) != "" {
		if _, err := m.resolveISOPath(strings.TrimSpace(*req.ISO)); err != nil {
			return nil, err
		}
	}

	if req.PortForwards != nil {
		m.catMu.Lock()
		used := m.usedPortsLocked(vm.Name)
		if vm.SSHPort > 0 {
			used[vm.SSHPort] = true
		}
		for _, pf := range req.PortForwards {
			if used[pf.HostPort] {
				m.catMu.Unlock()
				return nil, fmt.Errorf("%w: host port %d is already in use", ErrConflict, pf.HostPort)
			}
		}
		m.catMu.Unlock()
	}

	paths := m.vmPathsFor(vm)
	if req.DiskGB != nil && *req.DiskGB > vm.DiskGB {
		if err := m.ops.resizeDisk(paths.Disk, *req.DiskGB); err != nil {
			return nil, err
		}
	}

	updated, err := m.store.UpdateVM(name, func(v *model.VM) error {
		if req.VCPUs != nil {
			v.VCPUs = *req.VCPUs
		}
		if req.MemoryMB != nil {
			v.MemoryMB = *req.MemoryMB
		}
		if req.DiskGB != nil {
			v.DiskGB = *req.DiskGB
		}
		if modeChanged {
			v.Mode = newMode
			v.TinyMode = newTiny
		}
		if req.PasswordlessLogin != nil {
			v.PasswordlessLogin = *req.PasswordlessLogin
		}
		if req.AutoStart != nil {
			v.AutoStart = *req.AutoStart
		}
		if req.Ephemeral != nil {
			v.Ephemeral = *req.Ephemeral
		}
		if req.Headless != nil {
			v.Headless = *req.Headless
		}
		if req.GPUAccel != nil {
			v.GPUAccel = *req.GPUAccel
		}
		if req.Windows != nil {
			v.Windows = *req.Windows
		}
		if req.TPM != nil {
			v.TPM = *req.TPM
		}
		if req.SecureBoot != nil {
			v.SecureBoot = *req.SecureBoot
		}
		if req.VirtIOWinISO != nil {
			v.VirtIOWinISO = strings.TrimSpace(*req.VirtIOWinISO)
		}
		if req.PCIDevices != nil {
			v.PCIDevices = append([]string(nil), normPCIDevices...)
		}
		if req.LookingGlassMB != nil {
			v.LookingGlassMB = *req.LookingGlassMB
		}
		if req.ISO != nil {
			v.ISO = strings.TrimSpace(*req.ISO)
		}
		if req.Notes != nil {
			v.Notes = *req.Notes
		}
		if req.PortForwards != nil {
			v.PortForwards = append([]model.PortForward(nil), req.PortForwards...)
		}
		if req.Shares != nil {
			v.Shares = append([]model.ShareMount(nil), req.Shares...)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	// Only regenerate seed.iso when provisioning-relevant fields actually changed,
	// preserving any pending pre-first-boot secrets stored in bootstrap.json.
	provChanged := !updated.Windows && (updated.Mode != vm.Mode ||
		updated.TinyMode != vm.TinyMode ||
		updated.PasswordlessLogin != vm.PasswordlessLogin ||
		!slices.Equal(updated.Shares, vm.Shares))
	if provChanged {
		sec, _ := readBootstrapSecrets(paths.BootstrapFile)
		if err := m.writeSeedISO(updated, paths, sec.Password, sec.TailscaleAuthKey); err != nil {
			return nil, fmt.Errorf("regenerate seed.iso: %w", err)
		}
	}

	_ = m.syncSSHConfig()
	m.emit("vm.updated", updated.Name, updated)
	return updated, nil
}

// DeleteVM stops (if running) and permanently removes a VM and its files.
// If the VM is running with Tailscale enabled, it performs a best-effort guest Tailscale logout first.
func (m *Manager) DeleteVM(name string) error {
	unlock := m.lockVM(name)
	defer unlock()

	vm, err := m.store.GetVM(name)
	if err != nil {
		return err
	}
	paths := m.vmPathsFor(vm)
	isStandby := vm.PoolStandby
	oldPID := vm.PID
	m.stopRecordingIfActive(name)
	vm, _ = m.reconcileVMLocked(vm)
	if vm.State == model.StateRunning && vm.Tailscale {
		_ = m.guestTailscaleLogout(paths.QGASock, 3*time.Second)
	}
	if vm.State == model.StateRunning || vm.State == model.StatePaused || vm.State == model.StateStarting || (vm.PID > 0 && m.ops.processAlive(vm.PID, vm.EffectiveRuntimeName())) {
		if _, err := m.stopVMLocked(name, true, false); err != nil {
			return fmt.Errorf("stop vm before delete: %w", err)
		}
	}
	m.deleteProcSample(oldPID)
	m.deleteProcSample(vm.PID)
	m.clearScrubCheck(name)
	qemu.StopTPM(paths)
	qemu.CleanupLookingGlassSHM(vm.EffectiveRuntimeName())

	if err := m.store.DeleteVM(name); err != nil {
		if errors.Is(err, ErrNotFound) && vm.Ephemeral {
			_ = os.RemoveAll(paths.DataDir)
			_ = os.RemoveAll(paths.RunDir)
			return nil
		}
		return err
	}
	_ = os.RemoveAll(paths.DataDir)
	_ = os.RemoveAll(paths.RunDir)
	if vm.IsolateNetwork && m.ops.cleanupIsolatedUser != nil {
		m.ops.cleanupIsolatedUser(vm.EffectiveRuntimeName())
	}

	if !isStandby {
		_ = m.syncSSHConfig()
		m.emit("vm.deleted", name, nil)
	}
	return nil
}

// StartVM launches the QEMU process for a stopped VM.
func (m *Manager) StartVM(name string) (*model.VM, error) {
	unlock := m.lockVM(name)
	defer unlock()
	return m.startVMLocked(name)
}

func (m *Manager) startVMLocked(name string) (*model.VM, error) {
	vm, err := m.store.GetVM(name)
	if err != nil {
		return nil, err
	}
	vm = m.reconcileAndPublishLocked(vm)
	if vm.State == model.StateRunning {
		return vm, nil
	}
	if vm.State == model.StatePaused {
		return nil, fmt.Errorf("%w: vm %q is paused (use resume)", ErrConflict, name)
	}
	if err := m.checkStartMemoryQuota(vm); err != nil {
		return nil, err
	}

	paths := m.vmPathsFor(vm)
	if _, err := os.Stat(paths.Disk); err != nil {
		return nil, fmt.Errorf("vm disk missing (%s): %w", paths.Disk, err)
	}
	if !vm.Windows {
		if _, err := os.Stat(paths.SeedISO); err != nil {
			if sec, ok := readBootstrapSecrets(paths.BootstrapFile); ok {
				_ = m.writeSeedISO(vm, paths, sec.Password, sec.TailscaleAuthKey)
			}
		}
	}

	boot := qemu.BootOptions{
		CacheDir:   m.cfg.CacheDir(),
		ImagesDir:  m.cfg.ImagesDir(),
		KeysDir:    m.cfg.KeysDir(),
		DaemonSock: m.cfg.SocketPath,
	}
	if vm.ISO != "" {
		boot.ISOPath, err = m.resolveISOPath(vm.ISO)
		if err != nil {
			return nil, err
		}
	}
	if vm.VirtIOWinISO != "" {
		boot.VirtIOWinISOPath, err = m.resolveISOPath(vm.VirtIOWinISO)
		if err != nil {
			return nil, err
		}
	}
	if vm.Image != "" {
		if baseImg, err := m.store.GetImage(vm.Image); err == nil {
			boot.KernelPath = baseImg.KernelPath
			boot.InitrdPath = baseImg.InitrdPath
			boot.KernelArgs = baseImg.KernelArgs
		}
	}

	pid, err := m.ops.launchVM(vm, paths, boot, m.ops.detect())
	if err != nil {
		if errors.Is(err, qemu.ErrQMPTimeout) && pid > 0 {
			now := time.Now().UTC()
			updated, _ := m.store.UpdateVM(name, func(v *model.VM) error {
				v.State = model.StateStarting
				v.PID = pid
				v.StartedAt = &now
				v.LastError = err.Error()
				return nil
			})
			if updated != nil {
				m.emit("vm.updated", updated.Name, updated)
			}
			return nil, err
		}
		updated, _ := m.store.UpdateVM(name, func(v *model.VM) error {
			v.State = model.StateError
			v.PID = 0
			v.StartedAt = nil
			v.LastError = err.Error()
			return nil
		})
		if updated != nil {
			m.emit("vm.updated", updated.Name, updated)
		}
		return nil, err
	}

	now := time.Now().UTC()
	updated, err := m.store.UpdateVM(name, func(v *model.VM) error {
		v.State = model.StateRunning
		v.PID = pid
		v.StartedAt = &now
		v.LastError = ""
		return nil
	})
	if err != nil {
		return nil, err
	}

	_ = m.syncSSHConfig()
	m.emit("vm.updated", updated.Name, updated)
	m.fastReconcileAfterStart(updated.Name)
	return updated, nil
}

// StopVM gracefully shuts down a VM via QGA guest-shutdown (falling back to ACPI powerdown),
// or immediately terminates it via QMP quit / SIGTERM / SIGKILL when force is true.
// Disposable/ephemeral VMs are automatically deleted once stopped cleanly.
func (m *Manager) StopVM(name string, force bool) (*model.VM, error) {
	unlock := m.lockVM(name)
	defer unlock()
	return m.stopVMLocked(name, force, true)
}

func (m *Manager) stopVMLocked(name string, force, autoDeleteEphemeral bool) (*model.VM, error) {
	// Always finalize any active video recording BEFORE stopping QEMU or deleting ephemeral dirs.
	m.stopRecordingIfActive(name)

	vm, err := m.store.GetVM(name)
	if err != nil {
		return nil, err
	}
	vm, _ = m.reconcileVMLocked(vm)
	paths := m.vmPathsFor(vm)
	runtimeName := vm.EffectiveRuntimeName()

	if vm.State == model.StateStopped && (vm.PID == 0 || !m.ops.processAlive(vm.PID, runtimeName)) {
		qemu.StopTPM(paths)
		qemu.CleanupLookingGlassSHM(runtimeName)
		return vm, nil
	}

	if !force {
		if vm.State == model.StatePaused {
			if qmp, qerr := qemu.DialQMP(paths.QMPSock, 2*time.Second); qerr == nil {
				_ = qmp.Resume()
				qmp.Close()
			}
		}

		// Prefer QGA guest-shutdown (works on Omarchy where logind ignores ACPI power key),
		// falling back to QMP ACPI system_powerdown when QGA is unavailable.
		shutdownSent := false
		if err := m.guestShutdown(paths.QGASock, "powerdown", 2*time.Second); err == nil {
			shutdownSent = true
		} else if qmp, qerr := qemu.DialQMP(paths.QMPSock, 2*time.Second); qerr == nil {
			if perr := qmp.SystemPowerdown(); perr == nil {
				shutdownSent = true
			}
			qmp.Close()
		}

		if shutdownSent && m.waitProcessExit(vm.PID, runtimeName, m.stopGraceDuration()) {
			return m.markStoppedLocked(name, paths, vm.PID, autoDeleteEphemeral)
		}
		if vm.PID == 0 || !m.ops.processAlive(vm.PID, runtimeName) {
			return m.markStoppedLocked(name, paths, vm.PID, autoDeleteEphemeral)
		}
		return nil, fmt.Errorf("%w: guest did not shut down gracefully within timeout; retry with --force", ErrConflict)
	}

	forceWait := m.stopForceDuration()
	if qmp, err := qemu.DialQMP(paths.QMPSock, 2*time.Second); err == nil {
		_ = qmp.Quit()
		qmp.Close()
		if m.waitProcessExit(vm.PID, runtimeName, forceWait) {
			return m.markStoppedLocked(name, paths, vm.PID, autoDeleteEphemeral)
		}
	}

	if vm.PID > 0 && m.ops.processAlive(vm.PID, runtimeName) {
		_ = m.killProcess(vm.PID, syscall.SIGTERM)
		if !m.waitProcessExit(vm.PID, runtimeName, forceWait) && m.ops.processAlive(vm.PID, runtimeName) {
			_ = m.killProcess(vm.PID, syscall.SIGKILL)
			_ = m.waitProcessExit(vm.PID, runtimeName, forceWait)
		}
	}

	if vm.PID > 0 && m.ops.processAlive(vm.PID, runtimeName) {
		return nil, fmt.Errorf("failed to stop VM %q: qemu process %d is still alive", name, vm.PID)
	}

	return m.markStoppedLocked(name, paths, vm.PID, autoDeleteEphemeral)
}

func (m *Manager) markStoppedLocked(name string, paths qemu.VMPaths, oldPID int, autoDeleteEphemeral bool) (*model.VM, error) {
	for _, s := range []string{paths.QMPSock, paths.VNCSock, paths.SerialSock, paths.QGASock, paths.PIDFile} {
		_ = os.Remove(s)
	}
	qemu.StopTPM(paths)
	runtimeName := name
	if cur, err := m.store.GetVM(name); err == nil && cur != nil {
		runtimeName = cur.EffectiveRuntimeName()
	}
	qemu.CleanupLookingGlassSHM(runtimeName)
	m.deleteProcSample(oldPID)

	updated, err := m.store.UpdateVM(name, func(v *model.VM) error {
		v.State = model.StateStopped
		v.PoolReady = false
		v.PID = 0
		v.StartedAt = nil
		v.GuestIPs = nil
		v.TailscaleIP = ""
		v.TailscaleDNS = ""
		v.CPUPercent = 0
		v.MemRSSBytes = 0
		v.LastError = ""
		return nil
	})
	if err != nil {
		return nil, err
	}
	if autoDeleteEphemeral && updated.Ephemeral && !updated.PoolStandby {
		_ = m.store.DeleteVM(name)
		_ = os.RemoveAll(paths.DataDir)
		_ = os.RemoveAll(paths.RunDir)
		_ = m.syncSSHConfig()
		m.emit("vm.deleted", updated.Name, nil)
		return updated, nil
	}
	if !updated.PoolStandby {
		_ = m.syncSSHConfig()
		m.emit("vm.updated", updated.Name, updated)
	}
	return updated, nil
}

// StopAllVMs gracefully stops all running/paused non-standby VMs in parallel
// and drains all active standby pool VMs (preserving the saved pool target config).
func (m *Manager) StopAllVMs() []error {
	m.cancelAllStandbyWarms()

	all := m.store.ListVMs()
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		errs []error
	)
	for _, vm := range all {
		if vm.PoolStandby {
			wg.Add(1)
			go func(standbyName string) {
				defer wg.Done()
				unlock := m.lockVM(standbyName)
				err := m.deleteStandbyLocked(standbyName)
				unlock()
				if err != nil {
					mu.Lock()
					errs = append(errs, fmt.Errorf("standby %s: %w", standbyName, err))
					mu.Unlock()
				}
			}(vm.Name)
			continue
		}
		if vm.State != model.StateRunning && vm.State != model.StatePaused && vm.State != model.StateStarting {
			continue
		}
		wg.Add(1)
		go func(vmName string) {
			defer wg.Done()
			if _, err := m.StopVM(vmName, false); err != nil {
				mu.Lock()
				errs = append(errs, fmt.Errorf("vm %s: %w", vmName, err))
				mu.Unlock()
			}
		}(vm.Name)
	}
	wg.Wait()
	m.emit("pool.updated", "", m.PoolStatus())
	return errs
}

// ExecVM executes a command inside a running VM via qemu-guest-agent.
func (m *Manager) ExecVM(name string, req model.ExecRequest) (*model.ExecResult, error) {
	if len(req.Command) == 0 || strings.TrimSpace(req.Command[0]) == "" {
		return nil, fmt.Errorf("%w: command is required", ErrInvalid)
	}

	timeoutSec := req.TimeoutSec
	if timeoutSec <= 0 {
		timeoutSec = 30
	} else if timeoutSec > 300 {
		timeoutSec = 300
	}

	unlock := m.lockVM(name)
	vm, err := m.store.GetVM(name)
	if err != nil {
		unlock()
		return nil, err
	}
	vm = m.reconcileAndPublishLocked(vm)
	if vm.State != model.StateRunning {
		unlock()
		return nil, fmt.Errorf("%w: vm %q is not running (state=%s)", ErrConflict, name, vm.State)
	}
	paths := m.vmPathsFor(vm)
	unlock()

	exitCode, stdout, stderr, err := m.guestExec(
		paths.QGASock,
		req.Command[0],
		req.Command[1:],
		nil,
		time.Duration(timeoutSec)*time.Second,
	)
	if err != nil {
		return nil, err
	}
	return &model.ExecResult{
		ExitCode: exitCode,
		Stdout:   stdout,
		Stderr:   stderr,
	}, nil
}

// RestartVM gracefully reboots a running VM via QGA guest-shutdown (mode=reboot),
// falling back to QMP system_reset (or starts a stopped VM).
func (m *Manager) RestartVM(name string) (*model.VM, error) {
	unlock := m.lockVM(name)
	defer unlock()

	vm, err := m.store.GetVM(name)
	if err != nil {
		return nil, err
	}
	vm = m.reconcileAndPublishLocked(vm)
	if vm.State == model.StateRunning || vm.State == model.StatePaused {
		paths := m.vmPathsFor(vm)
		if vm.State == model.StatePaused {
			if qmp, qerr := qemu.DialQMP(paths.QMPSock, 2*time.Second); qerr == nil {
				_ = qmp.Resume()
				qmp.Close()
			}
		}

		rebooted := false
		if err := m.guestShutdown(paths.QGASock, "reboot", 2*time.Second); err == nil {
			rebooted = true
		} else if qmp, qerr := qemu.DialQMP(paths.QMPSock, 2*time.Second); qerr == nil {
			if rerr := qmp.SystemReset(); rerr == nil {
				rebooted = true
			}
			qmp.Close()
		}

		if rebooted {
			now := time.Now().UTC()
			if updated, err := m.store.UpdateVM(name, func(v *model.VM) error {
				v.State = model.StateRunning
				v.StartedAt = &now
				v.LastError = ""
				return nil
			}); err == nil {
				m.emit("vm.updated", updated.Name, updated)
				return updated, nil
			}
		}
		if _, err := m.stopVMLocked(name, false, false); err != nil {
			return nil, err
		}
	}
	return m.startVMLocked(name)
}

// PauseVM suspends vCPU execution on a running VM via QMP.
func (m *Manager) PauseVM(name string) (*model.VM, error) { return m.setPaused(name, true) }

// ResumeVM resumes a paused (or io-error halted) VM via QMP and resyncs guest clock via QGA.
func (m *Manager) ResumeVM(name string) (*model.VM, error) { return m.setPaused(name, false) }

func (m *Manager) setPaused(name string, pause bool) (*model.VM, error) {
	unlock := m.lockVM(name)
	defer unlock()

	vm, err := m.store.GetVM(name)
	if err != nil {
		return nil, err
	}
	vm = m.reconcileAndPublishLocked(vm)

	if pause {
		if vm.State != model.StateRunning {
			return nil, fmt.Errorf("%w: vm %q is not %s (state=%s)", ErrConflict, name, model.StateRunning, vm.State)
		}
	} else {
		canResumeIOErr := vm.State == model.StateError && strings.Contains(vm.LastError, "io-error")
		if vm.State != model.StatePaused && !canResumeIOErr {
			return nil, fmt.Errorf("%w: vm %q is not %s (state=%s)", ErrConflict, name, model.StatePaused, vm.State)
		}
	}

	paths := m.vmPathsFor(vm)
	qmp, err := qemu.DialQMP(paths.QMPSock, 3*time.Second)
	if err != nil {
		return nil, fmt.Errorf("connect qmp: %w", err)
	}
	defer qmp.Close()

	targetState := model.StateRunning
	if pause {
		targetState = model.StatePaused
		err = qmp.Pause()
	} else {
		err = qmp.Resume()
	}
	if err != nil {
		return nil, err
	}

	if !pause {
		_ = m.guestSetTime(paths.QGASock, 2*time.Second)
	}

	updated, err := m.store.UpdateVM(name, func(v *model.VM) error {
		v.State = targetState
		if !pause {
			v.LastError = ""
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	m.emit("vm.updated", updated.Name, updated)
	return updated, nil
}

// CloneVM duplicates a stopped (or confirmed-dead error) VM's disk and config into a new VM
// with fresh InstanceID, unique MAC address, fresh SSH port, and seed ISO.
// Host PortForwards are cleared on the clone to prevent host port collisions.
func (m *Manager) CloneVM(src string, req model.CloneVMRequest) (*model.VM, error) {
	cloned, err := m.cloneVM(src, req)
	if err != nil {
		return nil, err
	}
	if req.StartNow {
		return m.StartVM(cloned.Name)
	}
	return cloned, nil
}

func (m *Manager) cloneVM(src string, req model.CloneVMRequest) (*model.VM, error) {
	dstName := strings.TrimSpace(req.TargetName)
	if err := validateName(dstName, "target_name"); err != nil {
		return nil, err
	}
	snapName := strings.TrimSpace(req.Snapshot)
	if snapName != "" && (!validSnapRe.MatchString(snapName) || strings.Contains(snapName, "..")) {
		return nil, fmt.Errorf("%w: invalid snapshot name %q", ErrInvalid, snapName)
	}

	unlock := m.lockTwoVMs(src, dstName)
	defer unlock()

	srcVM, err := m.store.GetVM(src)
	if err != nil {
		return nil, err
	}
	srcVM = m.reconcileAndPublishLocked(srcVM)
	if srcVM.State != model.StateStopped && srcVM.State != model.StateError {
		return nil, fmt.Errorf("%w: stop VM %q before cloning", ErrConflict, src)
	}
	if srcVM.PID > 0 && m.ops.processAlive(srcVM.PID, srcVM.EffectiveRuntimeName()) {
		return nil, fmt.Errorf("%w: VM %q process is still alive; stop it before cloning", ErrConflict, src)
	}

	srcPaths := m.vmPathsFor(srcVM)
	if snapName != "" {
		snaps, err := m.listVMSnapshots(srcPaths)
		if err != nil {
			return nil, err
		}
		found := false
		for _, s := range snaps {
			if s.Name == snapName {
				found = true
				break
			}
		}
		if !found {
			return nil, fmt.Errorf("%w: snapshot %q not found on VM %q", ErrNotFound, snapName, src)
		}
	}

	cloneIsolate := srcVM.IsolateNetwork || m.GetDefaults().IsolateNetwork
	if cloneIsolate {
		if srcVM.NetworkMode == "bridge" {
			return nil, fmt.Errorf("%w: isolate_network cannot be combined with bridge networking", ErrInvalid)
		}
		if len(srcVM.PCIDevices) > 0 {
			return nil, fmt.Errorf("%w: isolate_network cannot be combined with PCI device passthrough", ErrInvalid)
		}
	}
	cloneNoSSHForward := srcVM.NoSSHForward || cloneIsolate

	m.catMu.Lock()
	if m.vmNameOrRuntimeExistsLocked(dstName) {
		m.catMu.Unlock()
		return nil, fmt.Errorf("%w: vm %q already exists", ErrExists, dstName)
	}

	sshPort := 0
	if (srcVM.NetworkMode == "" || srcVM.NetworkMode == "user") && !cloneNoSSHForward && !srcVM.PureTailscaleSSH {
		p, err := m.allocateSSHPortExcluding(m.usedPortsLocked(""))
		if err != nil {
			m.catMu.Unlock()
			return nil, err
		}
		sshPort = p
	}
	macAddr := m.allocateMACAddressLocked()
	m.pendingVMs[dstName] = srcVM.MemoryMB
	if sshPort > 0 {
		m.pendingPorts[sshPort] = struct{}{}
	}
	m.pendingMACs[macAddr] = struct{}{}
	m.catMu.Unlock()

	released := false
	defer func() {
		if !released {
			m.catMu.Lock()
			delete(m.pendingVMs, dstName)
			if sshPort > 0 {
				delete(m.pendingPorts, sshPort)
			}
			delete(m.pendingMACs, macAddr)
			m.catMu.Unlock()
		}
	}()

	dstPaths := qemu.ResolveVMPaths(m.cfg.VMDir(dstName), m.cfg.VMRunDir(dstName))
	cleanup, err := reserveVMDirs(dstPaths)
	if err != nil {
		return nil, err
	}

	machineType := srcVM.MachineType
	if machineType == "" {
		if caps := m.ops.detect(); caps.DefaultMachine != "" {
			machineType = caps.DefaultMachine
		} else {
			machineType = "q35"
		}
	}

	cloned := *srcVM
	cloned.Name = dstName
	cloned.InstanceID = generateInstanceID()
	cloned.RuntimeName = ""
	cloned.PoolStandby = false
	cloned.PoolReady = false
	cloned.ClaimedFromPool = false
	cloned.Ephemeral = false
	cloned.MachineType = machineType
	if cloned.Arch == "" {
		cloned.Arch = runtime.GOARCH
	}
	cloned.MACAddress = macAddr
	cloned.SSHPort = sshPort
	cloned.IsolateNetwork = cloneIsolate
	cloned.NoSSHForward = cloneNoSSHForward
	cloned.PortForwards = nil // avoid host port collisions with source VM
	cloned.State = model.StateStopped
	cloned.PID = 0
	cloned.GuestIPs = nil
	cloned.TailscaleIP = ""
	cloned.TailscaleDNS = ""
	cloned.CPUPercent = 0
	cloned.MemRSSBytes = 0
	cloned.StartedAt = nil
	cloned.LastError = ""
	cloned.CreatedAt = time.Now().UTC()
	cloned.TailscaleAcceptRoutes = cloneBoolPtr(srcVM.TailscaleAcceptRoutes)
	if cloneIsolate && !srcVM.IsolateNetwork {
		f := false
		cloned.TailscaleAcceptRoutes = &f
	}
	if srcVM.Shares != nil {
		cloned.Shares = append([]model.ShareMount(nil), srcVM.Shares...)
	}
	if srcVM.PCIDevices != nil {
		cloned.PCIDevices = append([]string(nil), srcVM.PCIDevices...)
	}

	cloneTSKey := ""
	if cloned.Tailscale {
		cloneTSKey, err = m.resolveTailscaleKeyForVM(cloned.TailscaleTags)
		if err != nil {
			cleanup()
			return nil, err
		}
	}

	// Run disk copy/snapshot conversion, seed.iso build, and OVMF_VARS copy concurrently
	if err := runParallel(
		func() error {
			if snapName != "" {
				if err := m.convertSnapshot(srcPaths.Disk, snapName, dstPaths.Disk); err != nil {
					return fmt.Errorf("branch disk from snapshot %q: %w", snapName, err)
				}
				return nil
			}
			if err := qemu.CopyFile(srcPaths.Disk, dstPaths.Disk); err != nil {
				return fmt.Errorf("copy vm disk: %w", err)
			}
			return nil
		},
		func() error {
			if cloned.Windows {
				return nil
			}
			if err := writeBootstrapSecrets(dstPaths.BootstrapFile, "", cloneTSKey); err != nil {
				return fmt.Errorf("write cloned bootstrap secrets: %w", err)
			}
			if err := m.writeSeedISO(&cloned, dstPaths, "", cloneTSKey); err != nil {
				return fmt.Errorf("write cloned seed.iso: %w", err)
			}
			return nil
		},
		func() error {
			if fi, err := os.Stat(srcPaths.TPMDir); err == nil && fi.IsDir() {
				if cerr := copyDir(srcPaths.TPMDir, dstPaths.TPMDir); cerr != nil {
					return fmt.Errorf("copy TPM state: %w", cerr)
				}
			}
			if snapName != "" && srcPaths.OVMFVarsQCOW2 != "" {
				if _, err := os.Stat(srcPaths.OVMFVarsQCOW2); err == nil {
					if m.diskHasSnapshot(srcPaths.OVMFVarsQCOW2, snapName) {
						if cerr := m.convertSnapshot(srcPaths.OVMFVarsQCOW2, snapName, dstPaths.OVMFVarsQCOW2); cerr != nil {
							return fmt.Errorf("branch OVMF_VARS from snapshot %q: %w", snapName, cerr)
						}
						return nil
					}
					if cerr := qemu.CopyFile(srcPaths.OVMFVarsQCOW2, dstPaths.OVMFVarsQCOW2); cerr != nil {
						return fmt.Errorf("copy OVMF_VARS.qcow2: %w", cerr)
					}
					return nil
				}
			}
			for _, pair := range [][2]string{{srcPaths.OVMFVarsQCOW2, dstPaths.OVMFVarsQCOW2}, {srcPaths.OVMFVars, dstPaths.OVMFVars}} {
				if _, err := os.Stat(pair[0]); err == nil {
					if cerr := qemu.CopyFile(pair[0], pair[1]); cerr != nil {
						return fmt.Errorf("copy %s: %w", filepath.Base(pair[0]), cerr)
					}
				}
			}
			return nil
		},
	); err != nil {
		cleanup()
		return nil, err
	}

	if info, err := m.ops.inspectDisk(dstPaths.Disk); err == nil && info != nil {
		cloned.DiskActual = info.ActualSize
		cloned.DiskVirtual = info.VirtualSize
	} else if st, err := os.Stat(dstPaths.Disk); err == nil {
		cloned.DiskActual = st.Size()
	}

	m.catMu.Lock()
	err = m.store.CreateVM(&cloned)
	delete(m.pendingVMs, dstName)
	if sshPort > 0 {
		delete(m.pendingPorts, sshPort)
	}
	delete(m.pendingMACs, macAddr)
	released = true
	m.catMu.Unlock()
	if err != nil {
		cleanup()
		return nil, err
	}

	_ = m.syncSSHConfig()
	m.emit("vm.updated", cloned.Name, &cloned)
	return &cloned, nil
}

// SealVM flattens a stopped (or confirmed-dead error) VM's disk into a compressed standalone base
// template image. If the VM is currently running and qemu-guest-agent responds, SealVM automatically
// runs guest first-boot prep & identity cleanup via GuestExec and gracefully shuts down the VM first.
func (m *Manager) SealVM(name string, req model.SealVMRequest) (*model.Image, error) {
	imgName := strings.TrimSpace(req.ImageName)
	if err := validateName(imgName, "image_name"); err != nil {
		return nil, err
	}

	unlock := m.lockVM(name)
	defer unlock()

	vm, err := m.store.GetVM(name)
	if err != nil {
		return nil, err
	}
	vm = m.reconcileAndPublishLocked(vm)

	m.catMu.Lock()
	if _, err := m.store.GetImage(imgName); err == nil {
		m.catMu.Unlock()
		return nil, fmt.Errorf("%w: image %q already exists", ErrExists, imgName)
	}
	if _, pending := m.pendingImages[imgName]; pending {
		m.catMu.Unlock()
		return nil, fmt.Errorf("%w: image %q is already being created", ErrExists, imgName)
	}
	m.pendingImages[imgName] = struct{}{}
	m.catMu.Unlock()

	released := false
	defer func() {
		if !released {
			m.catMu.Lock()
			delete(m.pendingImages, imgName)
			m.catMu.Unlock()
		}
	}()

	if vm.State == model.StateRunning {
		paths := m.vmPathsFor(vm)
		if vm.Windows {
			if req.Sysprep {
				if err := m.guestPing(paths.QGASock, 3*time.Second); err != nil {
					return nil, fmt.Errorf("%w: VM %q is running and qemu-guest-agent is not responding (%v); stop VM or install qemu-guest-agent before sealing with --sysprep", ErrConflict, name, err)
				}
				exitCode, _, stderr, execErr := m.guestExec(
					paths.QGASock,
					`C:\Windows\System32\Sysprep\sysprep.exe`,
					[]string{"/generalize", "/oobe", "/shutdown", "/quiet"},
					nil,
					180*time.Second,
				)
				if execErr == nil && exitCode != 0 {
					return nil, fmt.Errorf("windows sysprep for %q exited with code %d: %s", name, exitCode, strings.TrimSpace(stderr))
				}
				waitLimit := m.stopGraceDuration()
				if m.stopGraceTimeout == 0 {
					waitLimit = 120 * time.Second
				}
				if m.waitProcessExit(vm.PID, vm.EffectiveRuntimeName(), waitLimit) {
					stopped, err := m.markStoppedLocked(name, paths, vm.PID, false)
					if err != nil {
						return nil, err
					}
					vm = stopped
				} else if execErr != nil {
					return nil, fmt.Errorf("windows sysprep for %q: %w", name, execErr)
				} else {
					return nil, fmt.Errorf("%w: Windows VM %q did not shut down after sysprep within timeout", ErrConflict, name)
				}
			} else {
				stopped, err := m.stopVMLocked(name, false, false)
				if err != nil {
					return nil, fmt.Errorf("gracefully shut down Windows VM %q before sealing: %w", name, err)
				}
				vm = stopped
			}
		} else {
			if err := m.guestPing(paths.QGASock, 3*time.Second); err != nil {
				return nil, fmt.Errorf("%w: VM %q is running and qemu-guest-agent is not responding (%v); stop VM before sealing", ErrConflict, name, err)
			}
			exitCode, _, stderr, execErr := m.guestExec(
				paths.QGASock,
				"/bin/bash",
				[]string{"-s"},
				[]byte(sealAutoPrepScript()),
				60*time.Second,
			)
			if execErr != nil {
				return nil, fmt.Errorf("auto-prep guest %q before sealing: %w", name, execErr)
			}
			if exitCode != 0 {
				return nil, fmt.Errorf("auto-prep guest %q exited with code %d: %s", name, exitCode, strings.TrimSpace(stderr))
			}
			stopped, err := m.stopVMLocked(name, false, false)
			if err != nil {
				return nil, fmt.Errorf("gracefully shut down %q after auto-prep: %w", name, err)
			}
			vm = stopped
		}
	}

	if vm.State != model.StateStopped && vm.State != model.StateError {
		return nil, fmt.Errorf("%w: stop VM %q before sealing it into a base image", ErrConflict, name)
	}
	if vm.PID > 0 && m.ops.processAlive(vm.PID, vm.EffectiveRuntimeName()) {
		return nil, fmt.Errorf("%w: VM %q process is still alive; stop it before sealing", ErrConflict, name)
	}

	srcPaths := m.vmPathsFor(vm)
	destPath := filepath.Join(m.cfg.ImagesDir(), imgName+".qcow2")
	if err := m.ops.convertToBase(srcPaths.Disk, destPath); err != nil {
		_ = os.Remove(destPath)
		return nil, err
	}
	_ = os.Chmod(destPath, 0o600)

	// Preserve Secure Boot OVMF_VARS and TPM 2.0 state alongside the sealed template
	// (critical for disposable Windows 11 master templates).
	sidecarOVMF := imageOVMFVarsSidecar(destPath)
	sidecarTPM := imageTPMSidecarDir(destPath)
	cleanupSealed := func() {
		_ = os.Remove(destPath)
		_ = os.Remove(sidecarOVMF)
		_ = os.RemoveAll(sidecarTPM)
	}
	if fi, statErr := os.Stat(srcPaths.OVMFVarsQCOW2); statErr == nil && fi.Mode().IsRegular() {
		if err := qemu.CopyFile(srcPaths.OVMFVarsQCOW2, sidecarOVMF); err != nil {
			cleanupSealed()
			return nil, fmt.Errorf("save template OVMF_VARS sidecar: %w", err)
		}
	}
	if fi, statErr := os.Stat(srcPaths.TPMDir); statErr == nil && fi.IsDir() {
		if err := copyDir(srcPaths.TPMDir, sidecarTPM); err != nil {
			cleanupSealed()
			return nil, fmt.Errorf("save template TPM sidecar: %w", err)
		}
	}

	var sizeBytes, virtualSize int64
	if info, err := m.ops.inspectDisk(destPath); err == nil && info != nil {
		sizeBytes = info.ActualSize
		virtualSize = info.VirtualSize
	}
	if sizeBytes == 0 {
		if st, err := os.Stat(destPath); err == nil {
			sizeBytes = st.Size()
		}
	}

	img := &model.Image{
		Name:        imgName,
		Kind:        model.ImageKindBase,
		Format:      "qcow2",
		Path:        destPath,
		SizeBytes:   sizeBytes,
		VirtualSize: virtualSize,
		Description: req.Description,
		TinyReady:   req.TinyReady,
		CreatedAt:   time.Now().UTC(),
	}

	m.catMu.Lock()
	err = m.store.PutImage(img)
	delete(m.pendingImages, imgName)
	released = true
	m.catMu.Unlock()
	if err != nil {
		cleanupSealed()
		return nil, err
	}
	m.emit("image.updated", "", img)
	m.wakePool()
	return img, nil
}

// sealAutoPrepScript builds the non-interactive root guest prep & identity cleanup
// script executed via qemu-guest-agent before sealing a running VM into a base template.
// On Omarchy Cloud guests (99-omarchy.cfg), it performs a clean inline reset of machine
// identity, cloud-init state, SSH host keys, Tailscale state, pacman keyring, and Omamox
// markers while preserving the user's cloned repos, runtimes, and preconfigured agents.
func sealAutoPrepScript() string {
	cloudBranch := `#!/bin/bash
set -euo pipefail
if [ -f /etc/cloud/cloud.cfg.d/99-omarchy.cfg ]; then
  systemctl stop tailscaled.service 2>/dev/null || true
  cloud-init clean --logs --seed --configs all 2>/dev/null || true
  rm -f /etc/ssh/ssh_host_*
  rm -rf /var/lib/tailscale/*
  chmod 0644 /etc/machine-id 2>/dev/null || true
  truncate -s 0 /etc/machine-id
  chmod 0444 /etc/machine-id
  rm -rf /etc/pacman.d/gnupg
  mkdir -p /var/lib/omarchy/image
  touch /var/lib/omarchy/image/pacman-keyring
  rm -f /var/lib/omamox-* /etc/omamox/tailscale.env
  sync
  exit 0
fi
`
	lines := strings.Split(qemu.GoldenImagePrepScript(), "\n")
	out := make([]string, 0, len(lines)+8)
	out = append(out, strings.TrimRight(cloudBranch, "\n"))
	inHeredoc := false
	skipMkinitcpio := false
	for i, line := range lines {
		if i == 0 && strings.HasPrefix(line, "#!") {
			continue
		}
		trimmed := strings.TrimSpace(line)
		if inHeredoc {
			out = append(out, line)
			if trimmed == "EOF" {
				inHeredoc = false
			}
			continue
		}
		if strings.Contains(line, "<<'EOF'") {
			inHeredoc = true
			out = append(out, strings.ReplaceAll(line, "| sudo tee", "| tee"))
			continue
		}
		if strings.HasPrefix(trimmed, "sudo pacman -S ") {
			continue
		}
		if strings.Contains(trimmed, "command -v mkinitcpio") {
			skipMkinitcpio = true
			continue
		}
		if skipMkinitcpio {
			if trimmed == "fi" {
				skipMkinitcpio = false
			}
			continue
		}
		if strings.HasPrefix(trimmed, "echo \"Ready!") {
			continue
		}
		clean := strings.ReplaceAll(line, "| sudo tee", "| tee")
		if idx := strings.Index(clean, "sudo "); idx >= 0 && strings.TrimSpace(clean[:idx]) == "" {
			clean = clean[:idx] + clean[idx+len("sudo "):]
		}
		if strings.HasPrefix(strings.TrimSpace(clean), "systemctl enable ") {
			clean = "systemctl enable omamox-firstboot.service omamox-tailscale.service qemu-guest-agent.service 2>/dev/null || true\n" +
				"systemctl enable sshd.service 2>/dev/null || true"
		}
		out = append(out, clean)
	}
	out = append(out, "sync")
	return strings.Join(out, "\n") + "\n"
}

// VMLogs returns the last N lines of a VM's QEMU log file (clamped to 2000 lines).
func (m *Manager) VMLogs(name string, lines int) (string, error) {
	if _, err := m.store.GetVM(name); err != nil {
		return "", err
	}
	if lines <= 0 {
		lines = 100
	}
	return qemu.TailFile(m.VMPaths(name).LogFile, min(lines, 2000)), nil
}

// GliffInfo computes one-click Gliff and SSH connection metadata for a VM.
func (m *Manager) GliffInfo(name string) (*model.GliffInfo, error) {
	vm, err := m.GetVM(name)
	if err != nil {
		return nil, err
	}
	entry, ok := m.sshEntryForVM(vm)
	if !ok {
		if vm.NoSSHForward || vm.PureTailscaleSSH {
			return nil, fmt.Errorf("%w: Tailscale address not yet reported for VM %q", ErrConflict, name)
		}
		return nil, fmt.Errorf("%w: guest IP not yet reported by qemu-guest-agent for bridge VM %q", ErrConflict, name)
	}
	return m.buildGliffInfo(vm, entry, false), nil
}

// LaunchGliff syncs ssh_config + ~/.ssh/config Include and launches a detached
// `gliff [--headless] omamox-<name>` process inheriting the current desktop session environment.
func (m *Manager) LaunchGliff(name string, headless bool) (*model.GliffInfo, error) {
	vm, err := m.GetVM(name)
	if err != nil {
		return nil, err
	}
	if vm.State != model.StateRunning {
		return nil, fmt.Errorf("%w: vm %q is not running (state=%s)", ErrConflict, name, vm.State)
	}
	entry, ok := m.sshEntryForVM(vm)
	if !ok {
		if vm.NoSSHForward || vm.PureTailscaleSSH {
			return nil, fmt.Errorf("%w: Tailscale address not yet reported for VM %q", ErrConflict, name)
		}
		return nil, fmt.Errorf("%w: guest IP not yet reported by qemu-guest-agent for bridge VM %q", ErrConflict, name)
	}

	if err := m.syncSSHConfig(); err != nil {
		return nil, fmt.Errorf("sync ssh_config: %w", err)
	}
	m.maybeEnsureUserSSHInclude()

	gliffBin, err := m.ops.lookPathGliff()
	if err != nil {
		return m.buildGliffInfo(vm, entry, false), fmt.Errorf("gliff not found in PATH: %w", err)
	}

	args := []string{entry.Alias}
	if headless {
		args = []string{"--headless", entry.Alias}
	}
	if err := m.ops.spawnGliff(gliffBin, args); err != nil {
		return nil, fmt.Errorf("launch gliff: %w", err)
	}
	return m.buildGliffInfo(vm, entry, true), nil
}

func (m *Manager) buildGliffInfo(vm *model.VM, entry sshkeys.HostEntry, launched bool) *model.GliffInfo {
	_, err := m.ops.lookPathGliff()
	tsCmd := ""
	if vm != nil {
		target := strings.TrimSpace(vm.TailscaleDNS)
		if target == "" {
			target = strings.TrimSpace(vm.TailscaleIP)
		}
		if target != "" {
			tsCmd = fmt.Sprintf("gliff %s@%s", entry.User, target)
		}
	}
	return &model.GliffInfo{
		GliffAvailable:   err == nil,
		Launched:         launched,
		SSHAlias:         entry.Alias,
		Host:             entry.HostName,
		Port:             entry.Port,
		User:             entry.User,
		Command:          "gliff " + entry.Alias,
		HeadlessCommand:  "gliff --headless " + entry.Alias,
		TailscaleCommand: tsCmd,
		SSHCommand:       fmt.Sprintf("ssh -F %s %s", m.cfg.SSHConfigPath(), entry.Alias),
		SSHConfig:        sshkeys.RenderHostBlock(entry, m.sshKey.PrivateKeyPath),
	}
}

// ListSnapshots returns all qcow2 snapshots stored on a VM's disk, merging live
// UEFI RAM state metadata from OVMF_VARS.qcow2 when present.
func (m *Manager) ListSnapshots(name string) ([]model.Snapshot, error) {
	if _, err := m.store.GetVM(name); err != nil {
		return nil, err
	}
	snaps, err := m.listVMSnapshots(m.VMPaths(name))
	if err != nil {
		return nil, err
	}
	if snaps == nil {
		return []model.Snapshot{}, nil
	}
	return snaps, nil
}

func (m *Manager) listVMSnapshots(paths qemu.VMPaths) ([]model.Snapshot, error) {
	snaps, err := m.ops.listDiskSnapshots(paths.Disk)
	if err != nil {
		return nil, err
	}
	if len(snaps) > 0 && paths.OVMFVarsQCOW2 != "" {
		if _, statErr := os.Stat(paths.OVMFVarsQCOW2); statErr == nil {
			if varsSnaps, varsErr := m.ops.listDiskSnapshots(paths.OVMFVarsQCOW2); varsErr == nil && len(varsSnaps) > 0 {
				snaps = qemu.MergeSnapshotMetadata(snaps, varsSnaps)
			}
		}
	}
	return snaps, nil
}

func (m *Manager) vmSnapshotDisks(paths qemu.VMPaths) []string {
	disks := qemu.VMSnapshotDisks(paths)
	if len(disks) == 0 && paths.Disk != "" {
		return []string{paths.Disk}
	}
	return disks
}

func (m *Manager) diskHasSnapshot(diskPath, snapName string) bool {
	snaps, err := m.ops.listDiskSnapshots(diskPath)
	if err != nil {
		return false
	}
	for _, s := range snaps {
		if s.Name == snapName {
			return true
		}
	}
	return false
}

// CreateSnapshot takes a live RAM+disk snapshot via QMP if the VM is running/paused,
// or a coordinated offline disk snapshot across all VM qcow2 images via qemu-img if stopped.
func (m *Manager) CreateSnapshot(name, snapName string) (model.Snapshot, error) {
	return m.CreateSnapshotWithOptions(name, snapName, false, 0)
}

// CreateSnapshotWithOptions creates a snapshot, optionally forcing a quiesced live disk-only
// snapshot (using QGA fsfreeze + QMP blockdev-snapshot-internal-sync) and pruning older
// snapshots when keep > 0.
func (m *Manager) CreateSnapshotWithOptions(name, snapName string, diskOnly bool, keep int) (model.Snapshot, error) {
	snapName = strings.TrimSpace(snapName)
	if snapName == "" {
		snapName = "snap-" + time.Now().UTC().Format("20060102-150405")
	}
	if !validSnapRe.MatchString(snapName) || strings.Contains(snapName, "..") {
		return model.Snapshot{}, fmt.Errorf("%w: invalid snapshot name %q", ErrInvalid, snapName)
	}
	if keep < 0 {
		return model.Snapshot{}, fmt.Errorf("%w: keep must be >= 0", ErrInvalid)
	}
	if err := m.checkHostDiskReserve(); err != nil {
		return model.Snapshot{}, err
	}

	unlock := m.lockVM(name)
	defer unlock()

	vm, err := m.store.GetVM(name)
	if err != nil {
		return model.Snapshot{}, err
	}
	vm = m.reconcileAndPublishLocked(vm)
	paths := m.vmPathsFor(vm)

	// Reject duplicate snapshot names across participating VM disks.
	if existing, err := m.listVMSnapshots(paths); err == nil {
		for _, s := range existing {
			if s.Name == snapName {
				return model.Snapshot{}, fmt.Errorf("%w: snapshot %q already exists on VM %q", ErrExists, snapName, name)
			}
		}
	}

	live := vm.State == model.StateRunning || vm.State == model.StatePaused
	hasRAM := live && !diskOnly
	if live {
		if !diskOnly && len(vm.Shares) > 0 {
			return model.Snapshot{}, fmt.Errorf("%w: cannot create live snapshot on VM %q while 9p shares are configured; stop VM first or pass --disk-only", ErrConflict, name)
		}
		qmp, err := qemu.DialQMP(paths.QMPSock, 3*time.Second)
		if err != nil {
			return model.Snapshot{}, fmt.Errorf("connect qmp for snapshot: %w", err)
		}
		if diskOnly {
			froze := m.tryFreezeGuestFS(paths.QGASock)
			snapErr := qmp.SnapshotDiskInternal(qemu.PrimaryDiskDeviceID, snapName)
			if froze {
				m.thawGuestFS(paths.QGASock)
			}
			_ = qmp.Close()
			if snapErr != nil {
				return model.Snapshot{}, snapErr
			}
		} else {
			// Clones only get the disk, so write out what the guest still holds in memory.
			if vm.State == model.StateRunning && m.guestPing(paths.QGASock, 2*time.Second) == nil {
				m.tryFreezeGuestFS(paths.QGASock)
				m.thawGuestFS(paths.QGASock)
			}
			snapErr := qmp.SaveVM(snapName)
			_ = qmp.Close()
			if snapErr != nil {
				return model.Snapshot{}, snapErr
			}
		}
	} else {
		disks := m.vmSnapshotDisks(paths)
		var created []string
		for _, disk := range disks {
			if err := m.ops.createOfflineSnapshot(disk, snapName); err != nil {
				for _, prev := range created {
					_ = m.ops.deleteOfflineSnapshot(prev, snapName)
				}
				return model.Snapshot{}, err
			}
			created = append(created, disk)
		}
	}

	if keep > 0 {
		if _, perr := m.pruneSnapshotsLocked(vm, paths, keep, snapName); perr != nil {
			return model.Snapshot{}, fmt.Errorf("created snapshot %q, but prune failed: %w", snapName, perr)
		}
	}

	m.emit("vm.updated", vm.Name, vm)
	if snaps, err := m.listVMSnapshots(paths); err == nil {
		for _, s := range snaps {
			if s.Name == snapName {
				return s, nil
			}
		}
	}
	return model.Snapshot{Name: snapName, HasRAM: hasRAM, CreatedAt: time.Now().UTC()}, nil
}

// PruneSnapshots deletes the oldest snapshots on a VM so at most keep remain.
func (m *Manager) PruneSnapshots(name string, keep int) ([]string, error) {
	if keep < 1 {
		return nil, fmt.Errorf("%w: keep must be >= 1", ErrInvalid)
	}
	unlock := m.lockVM(name)
	defer unlock()

	vm, err := m.store.GetVM(name)
	if err != nil {
		return nil, err
	}
	vm = m.reconcileAndPublishLocked(vm)
	paths := m.vmPathsFor(vm)

	deleted, err := m.pruneSnapshotsLocked(vm, paths, keep, "")
	if err != nil {
		return nil, err
	}
	if len(deleted) > 0 {
		m.emit("vm.updated", vm.Name, vm)
	}
	return deleted, nil
}

func (m *Manager) pruneSnapshotsLocked(vm *model.VM, paths qemu.VMPaths, keep int, protect string) ([]string, error) {
	snaps, err := m.listVMSnapshots(paths)
	if err != nil {
		return nil, err
	}
	if len(snaps) <= keep {
		return []string{}, nil
	}
	// Sort newest first by CreatedAt (falling back to numeric ID / reverse order).
	ordered := append([]model.Snapshot(nil), snaps...)
	sort.SliceStable(ordered, func(i, j int) bool {
		if !ordered[i].CreatedAt.Equal(ordered[j].CreatedAt) {
			return ordered[i].CreatedAt.After(ordered[j].CreatedAt)
		}
		return ordered[i].ID > ordered[j].ID
	})

	excess := len(ordered) - keep
	var toDelete []model.Snapshot
	for i := len(ordered) - 1; i >= 0 && len(toDelete) < excess; i-- {
		if protect != "" && ordered[i].Name == protect {
			continue
		}
		toDelete = append(toDelete, ordered[i])
	}
	if len(toDelete) == 0 {
		return []string{}, nil
	}

	live := vm.State == model.StateRunning || vm.State == model.StatePaused
	var qmp *qemu.QMPClient
	if live {
		qmp, err = qemu.DialQMP(paths.QMPSock, 3*time.Second)
		if err != nil {
			return nil, fmt.Errorf("connect qmp for snapshot prune: %w", err)
		}
		defer qmp.Close()
	}

	deleted := make([]string, 0, len(toDelete))
	for _, s := range toDelete {
		if live {
			if !s.HasRAM {
				if derr := qmp.DeleteDiskSnapshotInternal(qemu.PrimaryDiskDeviceID, s.Name); derr != nil {
					if derr2 := qmp.DelVM(s.Name); derr2 != nil {
						return deleted, derr
					}
				}
			} else if derr := qmp.DelVM(s.Name); derr != nil {
				return deleted, derr
			}
		} else {
			for _, disk := range m.vmSnapshotDisks(paths) {
				if !m.diskHasSnapshot(disk, s.Name) {
					continue
				}
				if derr := m.ops.deleteOfflineSnapshot(disk, s.Name); derr != nil {
					return deleted, derr
				}
			}
		}
		deleted = append(deleted, s.Name)
	}
	return deleted, nil
}

func (m *Manager) tryFreezeGuestFS(qgaSock string) bool {
	if m.ops.guestFSFreeze == nil || qgaSock == "" {
		return false
	}
	if m.ops.guestFSFreezeStatus != nil {
		if st, err := m.ops.guestFSFreezeStatus(qgaSock, 3*time.Second); err == nil && st == "frozen" {
			m.thawGuestFS(qgaSock)
		}
	}
	_, err := m.ops.guestFSFreeze(qgaSock, 10*time.Second)
	return err == nil
}

func (m *Manager) thawGuestFS(qgaSock string) {
	if m.ops.guestFSThaw == nil || qgaSock == "" {
		return
	}
	if _, err := m.ops.guestFSThaw(qgaSock, 10*time.Second); err != nil {
		_, _ = m.ops.guestFSThaw(qgaSock, 10*time.Second)
	}
}

func (m *Manager) checkHostDiskReserve() error {
	defaults := m.GetDefaults()
	if defaults.HostDiskReserveGB <= 0 || m.ops.availableDiskBytes == nil {
		return nil
	}
	avail, err := m.ops.availableDiskBytes(m.cfg.DataDir)
	if err != nil {
		return nil
	}
	reserveBytes := uint64(defaults.HostDiskReserveGB) * (1 << 30)
	if avail < reserveBytes {
		return fmt.Errorf("%w: insufficient host disk space (%d GiB free is below configured %d GiB host_disk_reserve_gb)", ErrConflict, avail/(1<<30), defaults.HostDiskReserveGB)
	}
	return nil
}

func (m *Manager) checkCreateQuotasLocked(addMemMB int) error {
	defaults := m.GetDefaults()
	all := m.store.ListVMs()
	var vmCount int
	var allocatedMemMB int
	for _, v := range all {
		if v.PoolStandby {
			continue
		}
		vmCount++
		allocatedMemMB += v.MemoryMB
	}
	var pendingCount int
	var pendingMemMB int
	for _, mem := range m.pendingVMs {
		if mem > 0 {
			pendingCount++
			pendingMemMB += mem
		}
	}
	if defaults.MaxVMs > 0 && vmCount+pendingCount >= defaults.MaxVMs {
		return fmt.Errorf("%w: host VM limit reached (%d/%d max_vms)", ErrConflict, vmCount+pendingCount, defaults.MaxVMs)
	}
	if defaults.HostMemReserveMB > 0 && m.ops.hostMemTotalMB != nil {
		hostMemMB := int(m.ops.hostMemTotalMB())
		if hostMemMB > 0 && allocatedMemMB+pendingMemMB+addMemMB > hostMemMB-defaults.HostMemReserveMB {
			return fmt.Errorf("%w: insufficient host memory (%d MiB allocated + %d MiB requested exceeds host %d MiB minus %d MiB reserve)",
				ErrConflict, allocatedMemMB+pendingMemMB, addMemMB, hostMemMB, defaults.HostMemReserveMB)
		}
	}
	return m.checkHostDiskReserve()
}

func (m *Manager) checkStartMemoryQuota(target *model.VM) error {
	defaults := m.GetDefaults()
	if defaults.HostMemReserveMB <= 0 || m.ops.hostMemTotalMB == nil {
		return nil
	}
	hostMemMB := int(m.ops.hostMemTotalMB())
	if hostMemMB <= 0 {
		return nil
	}
	var activeMemMB int
	for _, v := range m.store.ListVMs() {
		if v.Name == target.Name || v.PoolStandby {
			continue
		}
		if v.State == model.StateRunning || v.State == model.StateStarting || v.State == model.StatePaused {
			activeMemMB += v.MemoryMB
		}
	}
	if activeMemMB+target.MemoryMB > hostMemMB-defaults.HostMemReserveMB {
		return fmt.Errorf("%w: insufficient host memory to start %q (%d MiB running + %d MiB requested exceeds host %d MiB minus %d MiB reserve)",
			ErrConflict, target.Name, activeMemMB, target.MemoryMB, hostMemMB, defaults.HostMemReserveMB)
	}
	return nil
}

// RestoreSnapshot restores a snapshot via QMP (live, requiring HasRAM=true)
// or coordinates offline restore across all participating VM qcow2 images.
func (m *Manager) RestoreSnapshot(name, snapName string) error {
	snapName = strings.TrimSpace(snapName)
	if !validSnapRe.MatchString(snapName) || strings.Contains(snapName, "..") {
		return fmt.Errorf("%w: invalid snapshot name %q", ErrInvalid, snapName)
	}

	unlock := m.lockVM(name)
	defer unlock()

	vm, err := m.store.GetVM(name)
	if err != nil {
		return err
	}
	vm = m.reconcileAndPublishLocked(vm)
	paths := m.vmPathsFor(vm)

	snaps, err := m.listVMSnapshots(paths)
	if err != nil {
		return err
	}
	var target *model.Snapshot
	for i := range snaps {
		if snaps[i].Name == snapName {
			target = &snaps[i]
			break
		}
	}
	if target == nil {
		return fmt.Errorf("%w: snapshot %q not found on VM %q", ErrNotFound, snapName, name)
	}

	live := vm.State == model.StateRunning || vm.State == model.StatePaused
	if live {
		if !target.HasRAM {
			return fmt.Errorf("%w: cannot live-restore disk-only snapshot while VM is running; stop VM first", ErrConflict)
		}
		qmp, err := qemu.DialQMP(paths.QMPSock, 3*time.Second)
		if err != nil {
			return fmt.Errorf("connect qmp for snapshot restore: %w", err)
		}
		defer qmp.Close()
		if err := qmp.LoadVM(snapName); err != nil {
			return err
		}
		_ = m.guestSetTime(paths.QGASock, 2*time.Second)
	} else {
		disks := m.vmSnapshotDisks(paths)
		for idx, disk := range disks {
			// Primary disk must have the snapshot; secondary disks (e.g. OVMF_VARS.qcow2)
			// are restored whenever they contain the matching snapshot.
			if idx > 0 && !m.diskHasSnapshot(disk, snapName) {
				continue
			}
			if err := m.ops.restoreOfflineSnapshot(disk, snapName); err != nil {
				return err
			}
		}
	}

	m.emit("vm.updated", vm.Name, vm)
	return nil
}

// DeleteSnapshot deletes a snapshot via QMP (live) or across all participating VM qcow2 images (offline).
func (m *Manager) DeleteSnapshot(name, snapName string) error {
	snapName = strings.TrimSpace(snapName)
	if !validSnapRe.MatchString(snapName) || strings.Contains(snapName, "..") {
		return fmt.Errorf("%w: invalid snapshot name %q", ErrInvalid, snapName)
	}

	unlock := m.lockVM(name)
	defer unlock()

	vm, err := m.store.GetVM(name)
	if err != nil {
		return err
	}
	vm = m.reconcileAndPublishLocked(vm)
	paths := m.vmPathsFor(vm)

	live := vm.State == model.StateRunning || vm.State == model.StatePaused
	if live {
		isDiskOnly := false
		if snaps, err := m.listVMSnapshots(paths); err == nil {
			for _, s := range snaps {
				if s.Name == snapName {
					isDiskOnly = !s.HasRAM
					break
				}
			}
		}
		qmp, err := qemu.DialQMP(paths.QMPSock, 3*time.Second)
		if err != nil {
			return fmt.Errorf("connect qmp for snapshot delete: %w", err)
		}
		defer qmp.Close()
		if isDiskOnly {
			if err := qmp.DeleteDiskSnapshotInternal(qemu.PrimaryDiskDeviceID, snapName); err != nil {
				if err2 := qmp.DelVM(snapName); err2 != nil {
					return err
				}
			}
		} else if err := qmp.DelVM(snapName); err != nil {
			return err
		}
	} else {
		disks := m.vmSnapshotDisks(paths)
		deletedAny := false
		for _, disk := range disks {
			if !m.diskHasSnapshot(disk, snapName) {
				continue
			}
			if err := m.ops.deleteOfflineSnapshot(disk, snapName); err != nil {
				return err
			}
			deletedAny = true
		}
		if !deletedAny {
			return fmt.Errorf("%w: snapshot %q not found on VM %q", ErrNotFound, snapName, name)
		}
	}

	m.emit("vm.updated", vm.Name, vm)
	return nil
}

// ListImages returns all managed base disk templates and installer ISOs.
func (m *Manager) ListImages() []*model.Image { return m.store.ListImages() }

// ImportImage imports a local disk image (qcow2/raw) or installer ISO into Omamox.
func (m *Manager) ImportImage(req model.ImportImageRequest) (*model.Image, error) {
	name := strings.TrimSpace(req.Name)
	if err := validateName(name, "image name"); err != nil {
		return nil, err
	}
	src := strings.TrimSpace(req.SourcePath)
	if src == "" {
		return nil, fmt.Errorf("%w: source_path is required", ErrInvalid)
	}
	absSrc, err := filepath.Abs(src)
	if err != nil {
		return nil, err
	}
	st, err := os.Stat(absSrc)
	if err != nil {
		return nil, fmt.Errorf("source image %q: %w", absSrc, err)
	}
	if st.IsDir() {
		return nil, fmt.Errorf("%w: source_path %q is a directory", ErrInvalid, absSrc)
	}

	uncompBase, compression := splitCompressionExt(filepath.Base(absSrc))
	if compression != "" && !req.Copy {
		return nil, fmt.Errorf("%w: compressed image %q requires copy=true to decompress into Omamox storage", ErrInvalid, filepath.Base(absSrc))
	}
	ext := strings.ToLower(filepath.Ext(uncompBase))
	kind := req.Kind
	if kind == "" {
		if ext == ".iso" {
			kind = model.ImageKindISO
		} else {
			kind = model.ImageKindBase
		}
	}
	if kind != model.ImageKindBase && kind != model.ImageKindISO {
		return nil, fmt.Errorf("%w: image kind must be \"base\" or \"iso\"", ErrInvalid)
	}

	kernelPath, err := validateOptionalFilePath(req.KernelPath, "kernel_path")
	if err != nil {
		return nil, err
	}
	initrdPath, err := validateOptionalFilePath(req.InitrdPath, "initrd_path")
	if err != nil {
		return nil, err
	}
	if initrdPath != "" && kernelPath == "" {
		return nil, fmt.Errorf("%w: initrd_path requires kernel_path", ErrInvalid)
	}
	kernelArgs := strings.TrimSpace(req.KernelArgs)
	if strings.ContainsAny(kernelArgs, "\n\r\x00") {
		return nil, fmt.Errorf("%w: invalid kernel_args", ErrInvalid)
	}

	m.catMu.Lock()
	if _, err := m.store.GetImage(name); err == nil {
		m.catMu.Unlock()
		return nil, fmt.Errorf("%w: image %q already exists", ErrExists, name)
	}
	if _, pending := m.pendingImages[name]; pending {
		m.catMu.Unlock()
		return nil, fmt.Errorf("%w: image %q is already being imported", ErrExists, name)
	}
	m.pendingImages[name] = struct{}{}
	m.catMu.Unlock()

	released := false
	defer func() {
		if !released {
			m.catMu.Lock()
			delete(m.pendingImages, name)
			m.catMu.Unlock()
		}
	}()

	destPath := absSrc
	inspectPath := absSrc
	var tempDecompPath string
	defer func() {
		if tempDecompPath != "" {
			_ = os.Remove(tempDecompPath)
		}
	}()
	if req.Copy {
		if err := os.MkdirAll(m.cfg.ImagesDir(), 0o700); err != nil {
			return nil, fmt.Errorf("create images dir: %w", err)
		}
		if compression != "" {
			switch compression {
			case ".gz":
				tempDecompPath, err = decompressGzipFile(context.Background(), m.cfg.ImagesDir(), absSrc)
			case ".zst", ".zstd":
				tempDecompPath, err = decompressZstdFile(context.Background(), m.cfg.ImagesDir(), absSrc)
			}
			if err != nil {
				return nil, fmt.Errorf("decompress image: %w", err)
			}
			inspectPath = tempDecompPath
		}
	}

	format := "raw"
	sizeBytes, virtualSize := st.Size(), st.Size()
	if inspectPath != absSrc {
		if dstSt, statErr := os.Stat(inspectPath); statErr == nil {
			sizeBytes, virtualSize = dstSt.Size(), dstSt.Size()
		}
	}
	if kind == model.ImageKindISO {
		format = "iso"
	} else if info, err := m.ops.inspectDisk(inspectPath); err == nil && info != nil {
		if info.Format != "" {
			format = info.Format
		}
		if info.ActualSize > 0 {
			sizeBytes = info.ActualSize
		}
		if info.VirtualSize > 0 {
			virtualSize = info.VirtualSize
		}
	} else if ext == ".qcow2" {
		format = "qcow2"
	}

	if req.Copy {
		destExt := ext
		if destExt == "" {
			destExt = "." + format
		}
		destPath = filepath.Join(m.cfg.ImagesDir(), name+destExt)
		if tempDecompPath != "" {
			if err := os.Rename(tempDecompPath, destPath); err != nil {
				return nil, fmt.Errorf("finalize decompressed image: %w", err)
			}
			tempDecompPath = ""
		} else if err := qemu.CopyFile(absSrc, destPath); err != nil {
			return nil, fmt.Errorf("copy image: %w", err)
		}
	}

	tinyReady := req.TinyReady
	desc := strings.TrimSpace(req.Description)
	if kind == model.ImageKindBase && isOmarchyCloudImageName(name, uncompBase) {
		tinyReady = true
		if desc == "" {
			desc = "Omarchy Cloud base image"
		}
	}

	img := &model.Image{
		Name:        name,
		Kind:        kind,
		Format:      format,
		Path:        destPath,
		SizeBytes:   sizeBytes,
		VirtualSize: virtualSize,
		Description: desc,
		TinyReady:   tinyReady,
		KernelPath:  kernelPath,
		InitrdPath:  initrdPath,
		KernelArgs:  kernelArgs,
		CreatedAt:   time.Now().UTC(),
	}

	m.catMu.Lock()
	err = m.store.PutImage(img)
	delete(m.pendingImages, name)
	released = true
	m.catMu.Unlock()
	if err != nil {
		if req.Copy {
			_ = os.Remove(destPath)
		}
		return nil, err
	}
	m.emit("image.updated", "", img)
	if img.Kind == model.ImageKindBase {
		m.wakePool()
	}
	return img, nil
}

// DeleteImage removes an image from the catalog (and deletes its file if stored inside ImagesDir
// and not referenced by any other image entry).
func (m *Manager) DeleteImage(name string) error {
	m.catMu.Lock()
	img, err := m.store.GetImage(name)
	if err != nil {
		m.catMu.Unlock()
		return err
	}
	for _, vm := range m.store.ListVMs() {
		if vm.Image == name || vm.ISO == name || vm.VirtIOWinISO == name {
			m.catMu.Unlock()
			return fmt.Errorf("%w: image %q is in use by VM %q", ErrConflict, name, vm.Name)
		}
	}
	if err := m.store.DeleteImage(name); err != nil {
		m.catMu.Unlock()
		return err
	}

	targetCanon := canonicalFilePath(img.Path)
	sharedFile := false
	for _, other := range m.store.ListImages() {
		if canonicalFilePath(other.Path) == targetCanon {
			sharedFile = true
			break
		}
	}
	m.catMu.Unlock()

	imagesDir := filepath.Clean(m.cfg.ImagesDir()) + string(os.PathSeparator)
	if !sharedFile && strings.HasPrefix(filepath.Clean(img.Path), imagesDir) {
		_ = os.Remove(img.Path)
		_ = os.Remove(imageOVMFVarsSidecar(img.Path))
		_ = os.RemoveAll(imageTPMSidecarDir(img.Path))
	}
	m.emit("image.deleted", "", map[string]string{"name": name})
	return nil
}

func imageSidecarBase(imgPath string) string {
	ext := filepath.Ext(imgPath)
	if ext != "" {
		return strings.TrimSuffix(imgPath, ext)
	}
	return imgPath
}

func imageOVMFVarsSidecar(imgPath string) string {
	return imageSidecarBase(imgPath) + ".ovmf_vars.qcow2"
}

func imageTPMSidecarDir(imgPath string) string {
	return imageSidecarBase(imgPath) + ".tpm"
}

func copyDir(src, dst string) error {
	if err := os.MkdirAll(dst, 0o700); err != nil {
		return err
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, e := range entries {
		srcPath := filepath.Join(src, e.Name())
		dstPath := filepath.Join(dst, e.Name())
		if e.IsDir() {
			if err := copyDir(srcPath, dstPath); err != nil {
				return err
			}
			continue
		}
		if e.Type().IsRegular() {
			if err := qemu.CopyFile(srcPath, dstPath); err != nil {
				return err
			}
		}
	}
	return nil
}

// --- Internal helpers ---

func canonicalFilePath(p string) string {
	clean := filepath.Clean(p)
	if resolved, err := filepath.EvalSymlinks(clean); err == nil {
		return resolved
	}
	return clean
}

func (m *Manager) monitorLoop() {
	defer m.wg.Done()
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-m.stopCh:
			return
		case <-ticker.C:
			m.reconcileAll()
		}
	}
}

// fastReconcileAfterStart runs a short burst of polls right after StartVM so bridge IPs
// and ssh_config update in sub-second time rather than waiting for the 3s background tick.
func (m *Manager) fastReconcileAfterStart(name string) {
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		for _, delay := range []time.Duration{250 * time.Millisecond, 500 * time.Millisecond, time.Second, 2 * time.Second} {
			timer := time.NewTimer(delay)
			select {
			case <-m.stopCh:
				timer.Stop()
				return
			case <-timer.C:
			}

			unlock, ok := m.tryLockVM(name)
			if !ok {
				continue
			}
			vm, err := m.store.GetVM(name)
			if err != nil {
				unlock()
				return
			}
			updated := m.reconcileAndPublishLocked(vm)
			done := updated.State != model.StateRunning || (len(updated.GuestIPs) > 0 && (!updated.Tailscale || updated.TailscaleIP != ""))
			unlock()

			if done {
				return
			}
		}
	}()
}

func (m *Manager) reconcileAll() {
	poolChanged := false
	for _, vm := range m.store.ListVMs() {
		unlock, ok := m.tryLockVM(vm.Name)
		if !ok {
			continue
		}
		cur, err := m.store.GetVM(vm.Name)
		if err != nil {
			unlock()
			continue
		}
		prevState := cur.State
		prevIPs := append([]string(nil), cur.GuestIPs...)
		prevTSIP, prevTSDNS := cur.TailscaleIP, cur.TailscaleDNS
		updated, changed := m.reconcileVMLocked(cur)
		unlock()

		if !changed {
			continue
		}
		if updated.PoolStandby {
			poolChanged = true
			continue
		}
		if updated.State != prevState || !slices.Equal(updated.GuestIPs, prevIPs) || updated.TailscaleIP != prevTSIP || updated.TailscaleDNS != prevTSDNS {
			_ = m.syncSSHConfig()
		}
		m.emit("vm.updated", updated.Name, updated)
	}

	if poolChanged {
		m.wakePool()
		m.emit("pool.updated", "", m.PoolStatus())
	}
}

func (m *Manager) reconcileAndPublishLocked(vm *model.VM) *model.VM {
	prevState := vm.State
	prevIPs := append([]string(nil), vm.GuestIPs...)
	prevTSIP, prevTSDNS := vm.TailscaleIP, vm.TailscaleDNS
	updated, changed := m.reconcileVMLocked(vm)
	if changed && !updated.PoolStandby {
		if updated.State != prevState || !slices.Equal(updated.GuestIPs, prevIPs) || updated.TailscaleIP != prevTSIP || updated.TailscaleDNS != prevTSDNS {
			_ = m.syncSSHConfig()
		}
		m.emit("vm.updated", updated.Name, updated)
	}
	return updated
}

func (m *Manager) reconcileVMLocked(vm *model.VM) (*model.VM, bool) {
	paths := m.vmPathsFor(vm)
	runtimeName := vm.EffectiveRuntimeName()
	alive := vm.PID > 0 && m.ops.processAlive(vm.PID, runtimeName)

	newState, newPID, newIPs, newStartedAt := vm.State, vm.PID, vm.GuestIPs, vm.StartedAt
	newTSIP, newTSDNS := vm.TailscaleIP, vm.TailscaleDNS
	newPoolReady := vm.PoolReady
	newLastErr := vm.LastError
	newCPUPercent, newMemRSS := vm.CPUPercent, vm.MemRSSBytes
	newDiskActual := vm.DiskActual
	var disk syscall.Stat_t
	if err := syscall.Stat(paths.Disk, &disk); err == nil {
		newDiskActual = disk.Blocks * 512
	}
	transitionedToStopped := false

	if qmp, err := qemu.DialQMP(paths.QMPSock, 400*time.Millisecond); err == nil {
		st, err := qmp.Status()
		qmp.Close()
		if err == nil {
			alive = true
			if newPID == 0 {
				if recovered := qemu.ReadPIDFile(paths.PIDFile); recovered > 0 && m.ops.processAlive(recovered, runtimeName) {
					newPID = recovered
				}
			}
			switch st {
			case "paused":
				newState = model.StatePaused
				newLastErr = ""
			case "shutdown":
				newState = model.StateStopping
			case "io-error", "internal-error", "guest-panicked":
				newState = model.StateError
				newLastErr = fmt.Sprintf("qemu runstate: %s", st)
			default:
				newState = model.StateRunning
				newLastErr = ""
			}
		}
	} else if !alive {
		if vm.State == model.StateRunning || vm.State == model.StatePaused || vm.State == model.StateStarting || vm.State == model.StateStopping {
			newState, newPID, newIPs, newStartedAt = model.StateStopped, 0, nil, nil
			newTSIP, newTSDNS = "", ""
			newPoolReady = false
			newCPUPercent, newMemRSS = 0, 0
			transitionedToStopped = true
		} else if vm.State == model.StateError && vm.PID > 0 {
			newPID = 0
			newStartedAt = nil
			newIPs = nil
			newTSIP, newTSDNS = "", ""
			newCPUPercent, newMemRSS = 0, 0
		}
	}

	if newState == model.StateStopped || newPID == 0 {
		m.deleteProcSample(vm.PID)
		newCPUPercent = 0
		newMemRSS = 0
	}

	if transitionedToStopped {
		m.clearScrubCheck(vm.Name)
		qemu.StopTPM(paths)
		qemu.CleanupLookingGlassSHM(runtimeName)
	}

	// Auto-delete disposable/ephemeral VMs on clean guest self-shutdown.
	if transitionedToStopped && vm.Ephemeral && !vm.PoolStandby {
		m.stopRecordingIfActive(vm.Name)
		for _, s := range []string{paths.QMPSock, paths.VNCSock, paths.SerialSock, paths.QGASock, paths.PIDFile} {
			_ = os.Remove(s)
		}
		_ = m.store.DeleteVM(vm.Name)
		_ = os.RemoveAll(paths.DataDir)
		_ = os.RemoveAll(paths.RunDir)
		_ = m.syncSSHConfig()
		m.emit("vm.deleted", vm.Name, nil)
		deleted := *vm
		deleted.State = model.StateStopped
		deleted.PID = 0
		deleted.StartedAt = nil
		deleted.GuestIPs = nil
		deleted.TailscaleIP = ""
		deleted.TailscaleDNS = ""
		deleted.CPUPercent = 0
		deleted.MemRSSBytes = 0
		return &deleted, false
	}

	if newState == model.StateRunning && newPID > 0 {
		if sample, err := m.readProcSample(newPID); err == nil {
			m.procMu.Lock()
			prev, hasPrev := m.procSamples[newPID]
			m.procSamples[newPID] = sample
			m.procMu.Unlock()
			if hasPrev {
				newCPUPercent = qemu.ComputeCPUPercent(prev, sample)
			} else {
				newCPUPercent = 0
			}
			newMemRSS = sample.RSSBytes
		}
	}

	if newState == model.StateRunning && !vm.PoolStandby {
		if rawIPs := m.ops.queryGuestIPs(paths.QGASock, 400*time.Millisecond); len(rawIPs) > 0 {
			validIPs := make([]string, 0, len(rawIPs))
			for _, raw := range rawIPs {
				if ip, ok := qemu.ValidateGuestIP(raw); ok {
					validIPs = append(validIPs, ip)
				}
			}
			if len(validIPs) > 0 {
				newIPs = validIPs
				if tsIP := qemu.FindTailscaleIP(validIPs); tsIP != "" {
					newTSIP = tsIP
					if hostTS := m.detectHostTailscale(); hostTS.Tailnet != "" {
						newTSDNS = strings.ToLower(m.tailscaleHostname(vm.Name)) + "." + hostTS.Tailnet
					} else {
						newTSDNS = ""
					}
				} else {
					newTSIP = ""
					newTSDNS = ""
				}
			}
		}
		m.maybeScrubBootstrapSecretsLocked(vm, paths)
	}

	if newState != vm.State || newPID != vm.PID || !slices.Equal(newIPs, vm.GuestIPs) ||
		newTSIP != vm.TailscaleIP || newTSDNS != vm.TailscaleDNS ||
		newPoolReady != vm.PoolReady || newLastErr != vm.LastError ||
		newCPUPercent != vm.CPUPercent || newMemRSS != vm.MemRSSBytes || newDiskActual != vm.DiskActual {
		if updated, err := m.store.UpdateVM(vm.Name, func(v *model.VM) error {
			v.State = newState
			v.PID = newPID
			v.GuestIPs = newIPs
			v.TailscaleIP = newTSIP
			v.TailscaleDNS = newTSDNS
			v.StartedAt = newStartedAt
			v.PoolReady = newPoolReady
			v.LastError = newLastErr
			v.CPUPercent = newCPUPercent
			v.MemRSSBytes = newMemRSS
			v.DiskActual = newDiskActual
			return nil
		}); err == nil {
			return updated, true
		}
	}
	return vm, false
}

type bootstrapSecrets struct {
	Password         string `json:"password,omitempty"`
	TailscaleAuthKey string `json:"tailscale_auth_key,omitempty"`
}

func writeBootstrapSecrets(path, password, tsAuthKey string) error {
	if password == "" && strings.TrimSpace(tsAuthKey) == "" {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	raw, err := json.Marshal(bootstrapSecrets{
		Password:         password,
		TailscaleAuthKey: strings.TrimSpace(tsAuthKey),
	})
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return config.WriteFileAtomic(path, raw, 0o600)
}

func readBootstrapSecrets(path string) (bootstrapSecrets, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return bootstrapSecrets{}, false
	}
	var sec bootstrapSecrets
	if err := json.Unmarshal(b, &sec); err != nil {
		return bootstrapSecrets{}, false
	}
	return sec, true
}

func (m *Manager) shouldCheckScrub(vmName string) bool {
	interval := m.scrubCheckInterval
	if interval <= 0 {
		interval = 15 * time.Second
	}
	now := time.Now()
	m.scrubCheckMu.Lock()
	defer m.scrubCheckMu.Unlock()
	if last, ok := m.lastScrubCheck[vmName]; ok && now.Sub(last) < interval {
		return false
	}
	m.lastScrubCheck[vmName] = now
	return true
}

func (m *Manager) clearScrubCheck(vmName string) {
	m.scrubCheckMu.Lock()
	delete(m.lastScrubCheck, vmName)
	m.scrubCheckMu.Unlock()
}

func (m *Manager) maybeScrubBootstrapSecretsLocked(vm *model.VM, paths qemu.VMPaths) {
	if vm.Windows {
		if paths.SeedISO == "" {
			return
		}
		if _, err := os.Stat(paths.SeedISO); err != nil {
			return
		}
		if !m.shouldCheckScrub(vm.Name) {
			return
		}
		if err := m.guestPing(paths.QGASock, 1500*time.Millisecond); err != nil {
			return
		}
		if qmp, qerr := qemu.DialQMP(paths.QMPSock, 2*time.Second); qerr == nil {
			_ = qmp.EjectCDROM(qemu.SeedCDROMDeviceID)
			qmp.Close()
		}
		_ = os.Remove(paths.SeedISO)
		_ = os.Remove(paths.BootstrapFile)
		m.clearScrubCheck(vm.Name)
		return
	}

	if vm.InstanceID == "" || paths.BootstrapFile == "" {
		return
	}
	if _, err := os.Stat(paths.BootstrapFile); err != nil {
		return
	}
	if !m.shouldCheckScrub(vm.Name) {
		return
	}
	code, stdout, _, err := m.guestExec(paths.QGASock, "/bin/cat", []string{"/var/lib/omamox-instance-id"}, nil, 1500*time.Millisecond)
	if err != nil || code != 0 || strings.TrimSpace(stdout) != vm.InstanceID {
		return
	}

	ejected := false
	if qmp, qerr := qemu.DialQMP(paths.QMPSock, 2*time.Second); qerr == nil {
		if eerr := qmp.EjectCDROM(qemu.SeedCDROMDeviceID); eerr == nil {
			ejected = true
		}
		qmp.Close()
	}
	if ejected {
		_ = os.Remove(paths.SeedISO)
		_ = os.Remove(paths.BootstrapFile)
		m.clearScrubCheck(vm.Name)
		return
	}

	// Fallback for legacy VMs started before removable seed CD-ROM support.
	if err := m.writeSeedISO(vm, paths, "", ""); err == nil {
		_ = os.Remove(paths.BootstrapFile)
		m.clearScrubCheck(vm.Name)
	}
}

func (m *Manager) writeSeedISO(vm *model.VM, paths qemu.VMPaths, password, tsAuthKey string) error {
	if err := os.MkdirAll(filepath.Dir(paths.SeedISO), 0o700); err != nil {
		return err
	}
	return qemu.WriteSeedISO(paths.SeedISO, qemu.ProvisionOptions{
		InstanceID:            vm.InstanceID,
		Hostname:              vm.Name,
		TailscaleHostname:     m.tailscaleHostname(vm.Name),
		Username:              vm.Username,
		Password:              password,
		SSHPublicKeys:         m.authorizedKeysForVM(vm.SSHPublicKey),
		Mode:                  vm.Mode,
		TinyMode:              vm.TinyMode,
		PasswordlessLogin:     vm.PasswordlessLogin,
		Shares:                vm.Shares,
		Tailscale:             vm.Tailscale,
		TailscaleAuthKey:      tsAuthKey,
		TailscaleSSH:          vm.TailscaleSSH,
		TailscaleTags:         vm.TailscaleTags,
		PureTailscaleSSH:      vm.PureTailscaleSSH,
		TailscaleAcceptRoutes: vm.TailscaleAcceptRoutes,
		CustomCloudInit:       vm.CloudInit,
	})
}

func cloneBoolPtr(v *bool) *bool {
	if v == nil {
		return nil
	}
	cp := *v
	return &cp
}

func generateInstanceID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%032x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}

func (m *Manager) allocateMACAddressLocked() string {
	used := make(map[string]bool, len(m.pendingMACs)+8)
	for mac := range m.pendingMACs {
		used[mac] = true
	}
	for _, vm := range m.store.ListVMs() {
		if vm.MACAddress != "" {
			used[vm.MACAddress] = true
		}
	}
	for range 64 {
		var b [3]byte
		if _, err := rand.Read(b[:]); err == nil {
			cand := fmt.Sprintf("52:54:00:%02x:%02x:%02x", b[0], b[1], b[2])
			if !used[cand] {
				return cand
			}
		}
	}
	now := time.Now().UnixNano()
	return fmt.Sprintf("52:54:00:%02x:%02x:%02x", byte(now>>16), byte(now>>8), byte(now))
}

func (m *Manager) vmNameOrRuntimeExistsLocked(name string) bool {
	if _, ok := m.pendingVMs[name]; ok {
		return true
	}
	if _, err := m.store.GetVM(name); err == nil {
		return true
	}
	for _, vm := range m.store.ListVMs() {
		if vm.Name == name || vm.EffectiveRuntimeName() == name {
			return true
		}
	}
	return false
}

func (m *Manager) usedPortsLocked(excludeVM string) map[int]bool {
	used := make(map[int]bool, len(m.pendingPorts)+16)
	for p := range m.pendingPorts {
		used[p] = true
	}
	for _, v := range m.store.ListVMs() {
		if excludeVM != "" && v.Name == excludeVM {
			continue
		}
		if v.SSHPort > 0 {
			used[v.SSHPort] = true
		}
		for _, pf := range v.PortForwards {
			if pf.HostPort > 0 {
				used[pf.HostPort] = true
			}
		}
	}
	return used
}

// reserveVMDirs exclusively creates DataDir and RunDir with os.Mkdir (never reusing
// or wiping a pre-existing directory) and returns a cleanup func that removes ONLY
// the directories created by this call.
func reserveVMDirs(paths qemu.VMPaths) (func(), error) {
	for _, parent := range []string{filepath.Dir(paths.DataDir), filepath.Dir(paths.RunDir)} {
		if err := os.MkdirAll(parent, 0o700); err != nil {
			return nil, err
		}
	}

	createdData := false
	createdRun := false
	cleanup := func() {
		if createdData {
			_ = os.RemoveAll(paths.DataDir)
		}
		if createdRun {
			_ = os.RemoveAll(paths.RunDir)
		}
	}

	if err := os.Mkdir(paths.DataDir, 0o700); err != nil {
		return nil, err
	}
	createdData = true
	_ = os.Chmod(paths.DataDir, 0o700)

	if err := os.Mkdir(paths.RunDir, 0o700); err != nil {
		cleanup()
		return nil, err
	}
	createdRun = true
	_ = os.Chmod(paths.RunDir, 0o700)

	return cleanup, nil
}

func runParallel(fns ...func() error) error {
	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		firstErr error
	)
	for _, fn := range fns {
		wg.Add(1)
		go func(f func() error) {
			defer wg.Done()
			if err := f(); err != nil {
				mu.Lock()
				if firstErr == nil {
					firstErr = err
				}
				mu.Unlock()
			}
		}(fn)
	}
	wg.Wait()
	return firstErr
}

func validateOptionalFilePath(raw, label string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	if strings.ContainsAny(trimmed, "\n\r\x00") {
		return "", fmt.Errorf("%w: invalid %s", ErrInvalid, label)
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		return "", err
	}
	st, err := os.Stat(abs)
	if err != nil {
		return "", fmt.Errorf("%w: %s %q not found", ErrNotFound, label, abs)
	}
	if st.IsDir() {
		return "", fmt.Errorf("%w: %s %q is a directory", ErrInvalid, label, abs)
	}
	return abs, nil
}

// sshEntryForVM returns the SSH HostEntry for a VM and whether it has a reachable target.
// For bridge-mode VMs without a reported guest IP or no-SSH-forward VMs without a Tailscale
// address, it returns (_, false) so SSH/Gliff never emit broken 127.0.0.1:0 or 127.0.0.1:22 blocks.
func (m *Manager) sshEntryForVM(vm *model.VM) (sshkeys.HostEntry, bool) {
	user := vm.Username
	if user == "" {
		user = config.DefaultUsername
	}
	if vm.NoSSHForward || vm.PureTailscaleSSH {
		target := strings.TrimSpace(vm.TailscaleDNS)
		if target == "" {
			target = strings.TrimSpace(vm.TailscaleIP)
		}
		if target == "" {
			return sshkeys.HostEntry{}, false
		}
		return sshkeys.HostEntry{
			VMName:   vm.Name,
			Alias:    sshkeys.Alias(vm.Name),
			HostName: target,
			Port:     22,
			User:     user,
		}, true
	}
	if vm.NetworkMode == "bridge" {
		if len(vm.GuestIPs) == 0 {
			return sshkeys.HostEntry{}, false
		}
		return sshkeys.HostEntry{
			VMName:   vm.Name,
			Alias:    sshkeys.Alias(vm.Name),
			HostName: vm.GuestIPs[0],
			Port:     22,
			User:     user,
		}, true
	}
	if vm.SSHPort <= 0 {
		return sshkeys.HostEntry{}, false
	}
	return sshkeys.HostEntry{
		VMName:   vm.Name,
		Alias:    sshkeys.Alias(vm.Name),
		HostName: "127.0.0.1",
		Port:     vm.SSHPort,
		User:     user,
	}, true
}

func (m *Manager) syncSSHConfig() error {
	m.sshCfgMu.Lock()
	defer m.sshCfgMu.Unlock()

	vms := m.store.ListVMs()
	entries := make([]sshkeys.HostEntry, 0, len(vms))
	for _, vm := range vms {
		if vm.PoolStandby {
			continue
		}
		if entry, ok := m.sshEntryForVM(vm); ok {
			entries = append(entries, entry)
		}
	}
	return sshkeys.WriteSSHConfig(m.cfg.SSHConfigPath(), entries, m.sshKey.PrivateKeyPath)
}

func (m *Manager) maybeEnsureUserSSHInclude() {
	if os.Getenv("OMAMOX_NO_SSH_INCLUDE") == "1" || m.ops.ensureSSHInclude == nil {
		return
	}
	tmpDir := filepath.Clean(os.TempDir()) + string(os.PathSeparator)
	if strings.HasPrefix(filepath.Clean(m.cfg.DataDir), tmpDir) {
		return
	}
	_ = m.ops.ensureSSHInclude(m.cfg.SSHConfigPath())
}

func (m *Manager) authorizedKeysForVM(extraKey string) []string {
	saved := m.ListAuthorizedSSHKeys()
	sources := make([]string, 0, len(saved)+3)
	sources = append(sources, m.sshKey.PublicKey)
	for _, k := range saved {
		sources = append(sources, k.PublicKey)
	}
	sources = append(sources, extraKey, m.hostDefaultSSHKey())
	return sshkeys.MergeAuthorizedKeys(sources...)
}

func (m *Manager) resolveISOPath(ref string) (string, error) {
	if img, err := m.store.GetImage(ref); err == nil {
		if img.Kind != model.ImageKindISO {
			return "", fmt.Errorf("%w: image %q is %q, not an ISO", ErrInvalid, ref, img.Kind)
		}
		if _, err := os.Stat(img.Path); err != nil {
			return "", fmt.Errorf("iso file missing (%s): %w", img.Path, err)
		}
		return img.Path, nil
	}
	abs, err := filepath.Abs(ref)
	if err != nil {
		return "", err
	}
	st, err := os.Stat(abs)
	if err != nil {
		return "", fmt.Errorf("%w: iso %q not found", ErrNotFound, ref)
	}
	if st.IsDir() {
		return "", fmt.Errorf("%w: iso path %q is a directory", ErrInvalid, abs)
	}
	return abs, nil
}

func (m *Manager) allocateSSHPortExcluding(used map[int]bool) (int, error) {
	for port := config.SSHPortRangeStart; port <= config.SSHPortRangeEnd; port++ {
		if used[port] {
			continue
		}
		if ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port)); err == nil {
			_ = ln.Close()
			return port, nil
		}
	}
	return 0, fmt.Errorf("no free SSH ports available in range %d-%d", config.SSHPortRangeStart, config.SSHPortRangeEnd)
}

func (m *Manager) waitProcessExit(pid int, vmName string, timeout time.Duration) bool {
	if pid <= 0 {
		return true
	}
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if !m.ops.processAlive(pid, vmName) {
			return true
		}
		time.Sleep(150 * time.Millisecond)
	}
	return !m.ops.processAlive(pid, vmName)
}

func resolveMode(mode string, tinyMode *bool) (string, bool, error) {
	trimmed := strings.ToLower(strings.TrimSpace(mode))
	if trimmed != "" {
		if trimmed != model.ModeTiny && trimmed != model.ModeFull {
			return "", false, fmt.Errorf("%w: mode must be %q or %q (got %q)", ErrInvalid, model.ModeTiny, model.ModeFull, mode)
		}
		return trimmed, trimmed == model.ModeTiny, nil
	}
	if tinyMode != nil {
		if *tinyMode {
			return model.ModeTiny, true, nil
		}
		return model.ModeFull, false, nil
	}
	return model.ModeTiny, true, nil
}

func validateName(name, label string) error {
	if name == "" || !validNameRe.MatchString(name) || strings.Contains(name, "..") {
		return fmt.Errorf("%w: invalid %s %q (use letters, digits, '-', '_', '.')", ErrInvalid, label, name)
	}
	return nil
}

func validateUsername(u string) error {
	if !validUsernameRe.MatchString(u) {
		return fmt.Errorf("%w: invalid username %q (must match ^[a-z_][a-z0-9_-]{0,31}$)", ErrInvalid, u)
	}
	return nil
}

func validateBridgeName(b string) error {
	if !validBridgeRe.MatchString(b) {
		return fmt.Errorf("%w: invalid bridge_name %q (must match ^[a-zA-Z0-9._-]{1,15}$)", ErrInvalid, b)
	}
	return nil
}

func validateShares(shares []model.ShareMount) error {
	for _, sh := range shares {
		if err := validateName(sh.Tag, "share tag"); err != nil {
			return err
		}
		if sh.HostPath == "" || !filepath.IsAbs(sh.HostPath) || strings.ContainsAny(sh.HostPath, ",\n\r\x00") {
			return fmt.Errorf("%w: invalid share host_path %q (must be an absolute path without commas or control characters)", ErrInvalid, sh.HostPath)
		}
	}
	return nil
}

func validatePortForwards(pfs []model.PortForward) error {
	seen := make(map[string]bool, len(pfs))
	for _, pf := range pfs {
		proto := strings.ToLower(strings.TrimSpace(pf.Protocol))
		if proto == "" {
			proto = "tcp"
		}
		if proto != "tcp" && proto != "udp" {
			return fmt.Errorf("%w: invalid port forward protocol %q (use tcp or udp)", ErrInvalid, pf.Protocol)
		}
		if ip := strings.TrimSpace(pf.HostIP); ip != "" && net.ParseIP(ip) == nil {
			return fmt.Errorf("%w: invalid port forward host_ip %q", ErrInvalid, pf.HostIP)
		}
		if pf.HostPort < 1 || pf.HostPort > 65535 || pf.GuestPort < 1 || pf.GuestPort > 65535 {
			return fmt.Errorf("%w: invalid port forward %d->%d (ports must be 1..65535)", ErrInvalid, pf.HostPort, pf.GuestPort)
		}
		key := fmt.Sprintf("%s:%d", proto, pf.HostPort)
		if seen[key] {
			return fmt.Errorf("%w: duplicate host port binding %s", ErrInvalid, key)
		}
		seen[key] = true
	}
	return nil
}

func spawnGliffDetached(bin string, args []string) error {
	env := os.Environ()
	if os.Getenv("WAYLAND_DISPLAY") == "" {
		if wd := discoverWaylandDisplay(); wd != "" {
			env = append(env, "WAYLAND_DISPLAY="+wd)
		}
	}

	var stderr bytes.Buffer
	cmd := exec.Command(bin, args...)
	cmd.Env = env
	cmd.Stderr = &cappedWriter{buf: &stderr, limit: 4096}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	select {
	case err := <-done:
		if err != nil {
			if msg := strings.TrimSpace(stderr.String()); msg != "" {
				return fmt.Errorf("gliff exited immediately (%v): %s", err, msg)
			}
			return fmt.Errorf("gliff exited immediately: %w", err)
		}
	case <-time.After(250 * time.Millisecond):
	}
	return nil
}

func discoverWaylandDisplay() string {
	xdg := os.Getenv("XDG_RUNTIME_DIR")
	if xdg == "" {
		return ""
	}
	matches, err := filepath.Glob(filepath.Join(xdg, "wayland-*"))
	if err != nil || len(matches) == 0 {
		return ""
	}
	sort.Strings(matches)
	for _, m := range matches {
		if strings.HasSuffix(m, ".lock") {
			continue
		}
		if st, err := os.Stat(m); err == nil && st.Mode()&os.ModeSocket != 0 {
			return filepath.Base(m)
		}
	}
	return ""
}

type cappedWriter struct {
	mu    sync.Mutex
	buf   *bytes.Buffer
	limit int
}

func (w *cappedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if rem := w.limit - w.buf.Len(); rem > 0 {
		w.buf.Write(p[:min(len(p), rem)])
	}
	return len(p), nil
}
