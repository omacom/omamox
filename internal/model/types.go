package model

import "time"

// VMState represents the lifecycle state of a VM instance.
type VMState string

const (
	StateStopped  VMState = "stopped"
	StateStarting VMState = "starting"
	StateRunning  VMState = "running"
	StatePaused   VMState = "paused"
	StateStopping VMState = "stopping"
	StateError    VMState = "error"
)

// Omarchy VM execution modes.
const (
	ModeTiny = "tiny"
	ModeFull = "full"
)

// Preset defines an opinionated resource profile for Omarchy Tiny instances.
type Preset struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	VCPUs       int    `json:"vcpus"`
	MemoryMB    int    `json:"memory_mb"`
	DiskGB      int    `json:"disk_gb"`
}

// PortForward maps a host port to a guest port in user-mode networking.
type PortForward struct {
	Protocol  string `json:"protocol"` // tcp or udp
	HostIP    string `json:"host_ip"`  // default 127.0.0.1
	HostPort  int    `json:"host_port"`
	GuestPort int    `json:"guest_port"`
}

// ShareMount exposes a host directory into the guest via 9p virtfs.
type ShareMount struct {
	Tag      string `json:"tag"`
	HostPath string `json:"host_path"`
	ReadOnly bool   `json:"read_only"`
}

// ImageKind distinguishes golden backing templates from raw installer ISOs.
type ImageKind string

const (
	ImageKindBase ImageKind = "base" // qcow2/raw golden Omarchy Tiny disk template
	ImageKindISO  ImageKind = "iso"  // installer ISO
)

// Image represents a base disk template or installer ISO managed by Omamox.
type Image struct {
	Name        string    `json:"name"`
	Kind        ImageKind `json:"kind"`
	Format      string    `json:"format"` // qcow2, raw, iso
	Path        string    `json:"path"`
	SizeBytes   int64     `json:"size_bytes"`
	VirtualSize int64     `json:"virtual_size"`
	Description string    `json:"description,omitempty"`
	TinyReady   bool      `json:"tiny_ready"`
	KernelPath  string    `json:"kernel_path,omitempty"`
	InitrdPath  string    `json:"initrd_path,omitempty"`
	KernelArgs  string    `json:"kernel_args,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
}

// Snapshot represents a qcow2 snapshot on a VM disk.
type Snapshot struct {
	Name      string    `json:"name"`
	ID        string    `json:"id,omitempty"`
	VMSize    string    `json:"vm_size,omitempty"`
	HasRAM    bool      `json:"has_ram"`
	CreatedAt time.Time `json:"created_at"`
}

// VM represents an Omarchy Tiny or Full Omarchy virtual machine instance.
type VM struct {
	Name                  string        `json:"name"`
	InstanceID            string        `json:"instance_id,omitempty"`
	RuntimeName           string        `json:"runtime_name,omitempty"` // actual disk/runtime dir & QEMU -name stem when claimed from pool
	PoolStandby           bool          `json:"pool_standby,omitempty"`
	PoolReady             bool          `json:"pool_ready,omitempty"`
	ClaimedFromPool       bool          `json:"claimed_from_pool,omitempty"`
	Image                 string        `json:"image"`         // base image name (empty if blank/ISO install)
	ISO                   string        `json:"iso,omitempty"` // optional attached installer ISO
	Mode                  string        `json:"mode"`          // "tiny" (default) or "full"
	Preset                string        `json:"preset"`        // nano, small, medium, large, custom
	VCPUs                 int           `json:"vcpus"`
	MemoryMB              int           `json:"memory_mb"`
	DiskGB                int           `json:"disk_gb"`
	TinyMode              bool          `json:"tiny_mode"`              // synced with Mode == "tiny"
	UEFI                  bool          `json:"uefi"`                   // boot with OVMF UEFI firmware
	MachineType           string        `json:"machine_type,omitempty"` // pinned QEMU machine type (e.g. pc-q35-11.2)
	NetworkMode           string        `json:"network_mode"`           // user (default) or bridge
	BridgeName            string        `json:"bridge_name,omitempty"`  // e.g. omamox0
	MACAddress            string        `json:"mac_address,omitempty"`  // unique locally administered 52:54:00:xx:xx:xx MAC
	SSHPort               int           `json:"ssh_port"`               // auto-allocated host SSH port in user mode
	PortForwards          []PortForward `json:"port_forwards,omitempty"`
	Shares                []ShareMount  `json:"shares,omitempty"`
	SSHPublicKey          string        `json:"ssh_public_key,omitempty"`
	Username              string        `json:"username"`
	PasswordSet           bool          `json:"password_set"`
	PasswordlessLogin     bool          `json:"passwordless_login"`
	AutoStart             bool          `json:"auto_start"`
	Tailscale             bool          `json:"tailscale,omitempty"`
	TailscaleSSH          bool          `json:"tailscale_ssh,omitempty"`
	TailscaleTags         string        `json:"tailscale_tags,omitempty"`
	IsolateNetwork        bool          `json:"isolate_network,omitempty"`
	PureTailscaleSSH      bool          `json:"pure_tailscale_ssh,omitempty"`
	NoSSHForward          bool          `json:"no_ssh_forward,omitempty"`
	TailscaleAcceptRoutes *bool         `json:"tailscale_accept_routes,omitempty"`
	CloudInit             string        `json:"cloud_init,omitempty"`
	Notes                 string        `json:"notes,omitempty"`
	Ephemeral             bool          `json:"ephemeral,omitempty"`
	Headless              bool          `json:"headless,omitempty"`
	GPUAccel              bool          `json:"gpu_accel,omitempty"`
	Windows               bool          `json:"windows,omitempty"`
	TPM                   bool          `json:"tpm,omitempty"`
	SecureBoot            bool          `json:"secure_boot,omitempty"`
	VirtIOWinISO          string        `json:"virtio_win_iso,omitempty"`
	PCIDevices            []string      `json:"pci_devices,omitempty"`
	LookingGlassMB        int           `json:"looking_glass_mb,omitempty"`
	Arch                  string        `json:"arch,omitempty"`

	// Runtime fields (reconciled live against QEMU/QMP)
	State        VMState    `json:"state"`
	PID          int        `json:"pid,omitempty"`
	CPUPercent   float64    `json:"cpu_percent,omitempty"`
	MemRSSBytes  uint64     `json:"mem_rss_bytes,omitempty"`
	GuestIPs     []string   `json:"guest_ips,omitempty"`
	TailscaleIP  string     `json:"tailscale_ip,omitempty"`
	TailscaleDNS string     `json:"tailscale_dns,omitempty"`
	DiskActual   int64      `json:"disk_actual_bytes,omitempty"`
	DiskVirtual  int64      `json:"disk_virtual_bytes,omitempty"`
	LastError    string     `json:"last_error,omitempty"`
	CreatedAt    time.Time  `json:"created_at"`
	StartedAt    *time.Time `json:"started_at,omitempty"`
}

// EffectiveRuntimeName returns the backing disk/runtime directory and QEMU -name stem.
func (v *VM) EffectiveRuntimeName() string {
	if v == nil {
		return ""
	}
	if v.RuntimeName != "" {
		return v.RuntimeName
	}
	return v.Name
}

// PoolConfig persists pre-warmed standby pool configuration in pool.json.
type PoolConfig struct {
	Target int    `json:"target"`
	Image  string `json:"image"`
	Mode   string `json:"mode"`
	Preset string `json:"preset"`
}

// PoolStandbyInfo describes one internal pre-warmed standby VM in the pool.
type PoolStandbyInfo struct {
	Name      string    `json:"name"`
	State     VMState   `json:"state"`
	Ready     bool      `json:"ready"`
	Image     string    `json:"image"`
	Mode      string    `json:"mode"`
	Preset    string    `json:"preset"`
	CreatedAt time.Time `json:"created_at"`
}

// PoolStatus reports live standby pool state and configuration.
type PoolStatus struct {
	Target    int               `json:"target"`
	Ready     int               `json:"ready"`
	Warming   int               `json:"warming"`
	Image     string            `json:"image"`
	Mode      string            `json:"mode"`
	Preset    string            `json:"preset"`
	LastError string            `json:"last_error,omitempty"`
	Standbys  []PoolStandbyInfo `json:"standbys"`
}

// UpdatePoolRequest updates pre-warmed standby pool settings.
type UpdatePoolRequest struct {
	Target *int    `json:"target,omitempty"`
	Image  *string `json:"image,omitempty"`
	Mode   *string `json:"mode,omitempty"`
	Preset *string `json:"preset,omitempty"`
}

// HostDefaults persists host-wide default VM isolation, Tailscale, sizing, quota, and cloud-init settings in defaults.json.
type HostDefaults struct {
	IsolateNetwork        bool   `json:"isolate_network"`
	PureTailscaleSSH      bool   `json:"pure_tailscale_ssh"`
	TailscaleAcceptRoutes bool   `json:"tailscale_accept_routes"`
	Headless              bool   `json:"headless,omitempty"`
	DefaultVCPUs          int    `json:"default_vcpus,omitempty"`
	DefaultMemoryMB       int    `json:"default_memory_mb,omitempty"`
	DefaultDiskGB         int    `json:"default_disk_gb,omitempty"`
	DefaultAutoStart      bool   `json:"default_auto_start,omitempty"`
	HostMemReserveMB      int    `json:"host_mem_reserve_mb,omitempty"`
	HostDiskReserveGB     int    `json:"host_disk_reserve_gb,omitempty"`
	MaxVMs                int    `json:"max_vms,omitempty"`
	SnapshotKeep          int    `json:"snapshot_keep,omitempty"`
	DefaultCloudInit      string `json:"default_cloud_init,omitempty"`
	CloudChannel          string `json:"cloud_channel,omitempty"`
}

// UpdateHostDefaultsRequest updates host-wide default VM settings.
type UpdateHostDefaultsRequest struct {
	IsolateNetwork        *bool   `json:"isolate_network,omitempty"`
	PureTailscaleSSH      *bool   `json:"pure_tailscale_ssh,omitempty"`
	TailscaleAcceptRoutes *bool   `json:"tailscale_accept_routes,omitempty"`
	Headless              *bool   `json:"headless,omitempty"`
	DefaultVCPUs          *int    `json:"default_vcpus,omitempty"`
	DefaultMemoryMB       *int    `json:"default_memory_mb,omitempty"`
	DefaultDiskGB         *int    `json:"default_disk_gb,omitempty"`
	DefaultAutoStart      *bool   `json:"default_auto_start,omitempty"`
	HostMemReserveMB      *int    `json:"host_mem_reserve_mb,omitempty"`
	HostDiskReserveGB     *int    `json:"host_disk_reserve_gb,omitempty"`
	MaxVMs                *int    `json:"max_vms,omitempty"`
	SnapshotKeep          *int    `json:"snapshot_keep,omitempty"`
	DefaultCloudInit      *string `json:"default_cloud_init,omitempty"`
	CloudChannel          *string `json:"cloud_channel,omitempty"`
}

// HostInfo reports hypervisor host capabilities and live resource metrics.
type HostInfo struct {
	Hostname          string  `json:"hostname"`
	Arch              string  `json:"arch"`
	Kernel            string  `json:"kernel"`
	OmarchyTinyHost   bool    `json:"omarchy_tiny_host"`
	KVM               bool    `json:"kvm"`
	KVMError          string  `json:"kvm_error,omitempty"`
	GPUAccelAvailable bool    `json:"gpu_accel_available"`
	QEMUBinary        string  `json:"qemu_binary,omitempty"`
	QEMUVersion       string  `json:"qemu_version,omitempty"`
	QEMUImgBinary     string  `json:"qemu_img_binary,omitempty"`
	OVMFCodePath      string  `json:"ovmf_code_path,omitempty"`
	OVMFVarsPath      string  `json:"ovmf_vars_path,omitempty"`
	CPUCores          int     `json:"cpu_cores"`
	LoadAvg1          float64 `json:"load_avg_1"`
	MemTotalBytes     uint64  `json:"mem_total_bytes"`
	MemUsedBytes      uint64  `json:"mem_used_bytes"`
	MemAvailBytes     uint64  `json:"mem_avail_bytes"`
	DiskTotalBytes    uint64  `json:"disk_total_bytes"`
	DiskFreeBytes     uint64  `json:"disk_free_bytes"`
	DataDir           string  `json:"data_dir"`
	TotalVMs          int     `json:"total_vms"`
	RunningVMs        int     `json:"running_vms"`
	TotalImages       int     `json:"total_images"`
}

// HostGPU describes a PCI VGA/3D graphics controller discovered on the host
// along with its IOMMU group, driver binding, companion HDMI audio devices, and VFIO readiness.
type HostGPU struct {
	BDF        string   `json:"bdf"`
	VendorID   string   `json:"vendor_id"`
	DeviceID   string   `json:"device_id"`
	Vendor     string   `json:"vendor,omitempty"`
	IOMMUGroup string   `json:"iommu_group,omitempty"`
	Driver     string   `json:"driver,omitempty"`
	AudioBDFs  []string `json:"audio_bdfs,omitempty"`
	VFIOReady  bool     `json:"vfio_ready"`
}

// DoctorCheck represents a single readiness check for the host.
type DoctorCheck struct {
	Name     string `json:"name"`
	OK       bool   `json:"ok"`
	Optional bool   `json:"optional,omitempty"`
	Detail   string `json:"detail"`
	FixHint  string `json:"fix_hint,omitempty"`
}

// CreateVMRequest is the payload for creating a new Omarchy Tiny or Full instance.
type CreateVMRequest struct {
	Name                  string        `json:"name"`
	Recipe                string        `json:"recipe,omitempty"`
	Image                 string        `json:"image,omitempty"`
	ISO                   string        `json:"iso,omitempty"`
	Mode                  string        `json:"mode,omitempty"` // "tiny" (default) or "full"
	Preset                string        `json:"preset,omitempty"`
	VCPUs                 int           `json:"vcpus,omitempty"`
	MemoryMB              int           `json:"memory_mb,omitempty"`
	DiskGB                int           `json:"disk_gb,omitempty"`
	TinyMode              *bool         `json:"tiny_mode,omitempty"`
	UEFI                  *bool         `json:"uefi,omitempty"`
	NetworkMode           string        `json:"network_mode,omitempty"`
	BridgeName            string        `json:"bridge_name,omitempty"`
	PortForwards          []PortForward `json:"port_forwards,omitempty"`
	Shares                []ShareMount  `json:"shares,omitempty"`
	SSHPublicKey          string        `json:"ssh_public_key,omitempty"`
	Username              string        `json:"username,omitempty"`
	Password              string        `json:"password,omitempty"`
	PasswordlessLogin     *bool         `json:"passwordless_login,omitempty"`
	AutoStart             bool          `json:"auto_start,omitempty"`
	StartNow              bool          `json:"start_now,omitempty"`
	Tailscale             *bool         `json:"tailscale,omitempty"`
	TailscaleSSH          *bool         `json:"tailscale_ssh,omitempty"`
	TailscaleTags         string        `json:"tailscale_tags,omitempty"`
	TailscaleAuthKey      string        `json:"tailscale_auth_key,omitempty"`
	IsolateNetwork        *bool         `json:"isolate_network,omitempty"`
	PureTailscaleSSH      *bool         `json:"pure_tailscale_ssh,omitempty"`
	NoSSHForward          *bool         `json:"no_ssh_forward,omitempty"`
	TailscaleAcceptRoutes *bool         `json:"tailscale_accept_routes,omitempty"`
	CloudInit             string        `json:"cloud_init,omitempty"`
	Notes                 string        `json:"notes,omitempty"`
	Ephemeral             bool          `json:"ephemeral,omitempty"`
	Headless              *bool         `json:"headless,omitempty"`
	GPUAccel              bool          `json:"gpu_accel,omitempty"`
	Windows               bool          `json:"windows,omitempty"`
	TPM                   bool          `json:"tpm,omitempty"`
	SecureBoot            bool          `json:"secure_boot,omitempty"`
	VirtIOWinISO          string        `json:"virtio_win_iso,omitempty"`
	PCIDevices            []string      `json:"pci_devices,omitempty"`
	LookingGlassMB        int           `json:"looking_glass_mb,omitempty"`
}

// UpdateVMRequest updates stopped VM hardware/config fields.
type UpdateVMRequest struct {
	VCPUs             *int          `json:"vcpus,omitempty"`
	MemoryMB          *int          `json:"memory_mb,omitempty"`
	DiskGB            *int          `json:"disk_gb,omitempty"`
	Mode              *string       `json:"mode,omitempty"`
	TinyMode          *bool         `json:"tiny_mode,omitempty"`
	PasswordlessLogin *bool         `json:"passwordless_login,omitempty"`
	AutoStart         *bool         `json:"auto_start,omitempty"`
	Ephemeral         *bool         `json:"ephemeral,omitempty"`
	Headless          *bool         `json:"headless,omitempty"`
	GPUAccel          *bool         `json:"gpu_accel,omitempty"`
	Windows           *bool         `json:"windows,omitempty"`
	TPM               *bool         `json:"tpm,omitempty"`
	SecureBoot        *bool         `json:"secure_boot,omitempty"`
	VirtIOWinISO      *string       `json:"virtio_win_iso,omitempty"`
	PCIDevices        []string      `json:"pci_devices,omitempty"`
	LookingGlassMB    *int          `json:"looking_glass_mb,omitempty"`
	ISO               *string       `json:"iso,omitempty"`
	Notes             *string       `json:"notes,omitempty"`
	PortForwards      []PortForward `json:"port_forwards,omitempty"`
	Shares            []ShareMount  `json:"shares,omitempty"`
}

// AuthorizedSSHKey represents a user-managed SSH public key injected into all newly created VMs.
type AuthorizedSSHKey struct {
	ID          string    `json:"id"`
	Label       string    `json:"label"`
	KeyType     string    `json:"key_type"`
	PublicKey   string    `json:"public_key"`
	Fingerprint string    `json:"fingerprint"`
	AddedAt     time.Time `json:"added_at"`
}

// AddSSHKeyRequest adds one or more newline-separated SSH public keys to Omamox's authorized list.
type AddSSHKeyRequest struct {
	Label     string `json:"label"`
	PublicKey string `json:"public_key"`
}

// SSHKeyInfo describes Omamox's managed Ed25519 SSH identity, SSH config path,
// user-managed authorized public keys, and optional detected host SSH public key.
type SSHKeyInfo struct {
	PublicKey      string             `json:"public_key"`
	Fingerprint    string             `json:"fingerprint"`
	PrivateKeyPath string             `json:"private_key_path"`
	SSHConfigPath  string             `json:"ssh_config_path"`
	AuthorizedKeys []AuthorizedSSHKey `json:"authorized_keys"`
	HostSSHKey     string             `json:"host_ssh_key,omitempty"`
}

// TailscaleConfig describes Omamox's automatic Tailnet enrollment settings and host Tailscale status.
type TailscaleConfig struct {
	Configured        bool   `json:"configured"`
	KeyHint           string `json:"key_hint,omitempty"`
	EnvOverride       bool   `json:"env_override"`
	OAuthConfigured   bool   `json:"oauth_configured"`
	OAuthClientIDHint string `json:"oauth_client_id_hint,omitempty"`
	HostnamePrefix    string `json:"hostname_prefix,omitempty"`
	ServeEnabled      bool   `json:"serve_enabled"`
	ServeURL          string `json:"serve_url,omitempty"`
	DefaultTags       string `json:"default_tags,omitempty"`
	TailscaleSSH      bool   `json:"tailscale_ssh"`
	HostTailnet       string `json:"host_tailnet,omitempty"`
	HostTailscaleIP   string `json:"host_tailscale_ip,omitempty"`
	HostConnected     bool   `json:"host_connected"`
}

// UpdateTailscaleRequest updates Omamox's saved Tailscale auth key, OAuth client, and default enrollment options.
type UpdateTailscaleRequest struct {
	AuthKey           string  `json:"auth_key,omitempty"`
	OAuthClientID     string  `json:"oauth_client_id,omitempty"`
	OAuthClientSecret string  `json:"oauth_client_secret,omitempty"`
	HostnamePrefix    *string `json:"hostname_prefix,omitempty"`
	DefaultTags       string  `json:"default_tags"`
	TailscaleSSH      *bool   `json:"tailscale_ssh,omitempty"`
}

// GliffInfo describes one-click Gliff and SSH connection details for a VM.
type GliffInfo struct {
	GliffAvailable   bool   `json:"gliff_available"`
	Launched         bool   `json:"launched"`
	SSHAlias         string `json:"ssh_alias"`
	Host             string `json:"host"`
	Port             int    `json:"port"`
	User             string `json:"user"`
	Command          string `json:"command"`
	HeadlessCommand  string `json:"headless_command"`
	TailscaleCommand string `json:"tailscale_command,omitempty"`
	SSHCommand       string `json:"ssh_command"`
	SSHConfig        string `json:"ssh_config"`
}

// ImportImageRequest imports a local disk image or ISO into Omamox.
type ImportImageRequest struct {
	Name        string    `json:"name"`
	SourcePath  string    `json:"source_path"`
	Kind        ImageKind `json:"kind,omitempty"`
	Description string    `json:"description,omitempty"`
	TinyReady   bool      `json:"tiny_ready"`
	Copy        bool      `json:"copy"` // copy into Omamox data dir (default true)
	KernelPath  string    `json:"kernel_path,omitempty"`
	InitrdPath  string    `json:"initrd_path,omitempty"`
	KernelArgs  string    `json:"kernel_args,omitempty"`
}

// CloneVMRequest clones an existing VM into a new VM, optionally branching from a snapshot.
type CloneVMRequest struct {
	TargetName string `json:"target_name"`
	Snapshot   string `json:"snapshot,omitempty"`
	StartNow   bool   `json:"start_now,omitempty"`
}

// PullImageRequest requests downloading an image or ISO from an HTTPS URL (or built-in shortcut).
type PullImageRequest struct {
	URL         string    `json:"url"`
	Name        string    `json:"name,omitempty"`
	Kind        ImageKind `json:"kind,omitempty"`
	Description string    `json:"description,omitempty"`
	TinyReady   bool      `json:"tiny_ready,omitempty"`
	SHA256      string    `json:"sha256,omitempty"`
}

// PullJob tracks the progress of an asynchronous image download job.
type PullJob struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	URL        string     `json:"url"`
	Status     string     `json:"status"` // "running", "done", "error", "canceled"
	BytesDone  int64      `json:"bytes_done"`
	BytesTotal int64      `json:"bytes_total"`
	Percent    float64    `json:"percent"`
	Error      string     `json:"error,omitempty"`
	StartedAt  time.Time  `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
}

// ImageUpdateInfo reports whether a newer Omarchy Cloud base image is available upstream.
type ImageUpdateInfo struct {
	Available     bool   `json:"available"`
	CurrentName   string `json:"current_name"`
	LatestVersion string `json:"latest_version"`
	LatestName    string `json:"latest_name"`
	SizeBytes     int64  `json:"size_bytes"`
	URL           string `json:"url"`
	Channel       string `json:"channel,omitempty"`
	HostChannel   string `json:"host_channel,omitempty"`
}

// ExecRequest asks qemu-guest-agent to execute a command inside a running VM.
type ExecRequest struct {
	Command    []string `json:"command"`
	TimeoutSec int      `json:"timeout_sec,omitempty"`
}

// ExecResult reports the exit code and captured output from a guest command execution.
type ExecResult struct {
	ExitCode int    `json:"exit_code"`
	Stdout   string `json:"stdout"`
	Stderr   string `json:"stderr"`
}

// ImportVMRequest imports a previously exported .tar.gz VM archive.
type ImportVMRequest struct {
	ArchivePath string `json:"archive_path"`
	Name        string `json:"name,omitempty"`
}

// SealVMRequest turns a stopped VM's disk into a reusable base template image.
type SealVMRequest struct {
	ImageName   string `json:"image_name"`
	Description string `json:"description,omitempty"`
	TinyReady   bool   `json:"tiny_ready"`
	Sysprep     bool   `json:"sysprep,omitempty"`
}

// Event is broadcast over /api/v1/ws/events for live UI updates.
type Event struct {
	Type      string    `json:"type"` // vm.updated, vm.deleted, image.updated, host.stats, pool.updated
	VM        string    `json:"vm,omitempty"`
	Timestamp time.Time `json:"timestamp"`
	Payload   any       `json:"payload,omitempty"`
}

// Recipe describes a shareable single-file Markdown VM blueprint.
type Recipe struct {
	Name        string        `json:"name"`
	Title       string        `json:"title"`
	Description string        `json:"description"`
	Category    string        `json:"category,omitempty"`
	Preset      string        `json:"preset,omitempty"`
	Mode        string        `json:"mode,omitempty"`
	Image       string        `json:"image,omitempty"`
	Ports       []PortForward `json:"ports,omitempty"`
	CloudInit   string        `json:"cloud_init"`
	BuiltIn     bool          `json:"built_in"`
	Raw         string        `json:"raw,omitempty"`
}

// RecordingStatus reports the state and metadata of a VM video recording.
type RecordingStatus struct {
	VM         string     `json:"vm"`
	Active     bool       `json:"active"`
	Path       string     `json:"path,omitempty"`
	FPS        int        `json:"fps,omitempty"`
	Frames     int        `json:"frames,omitempty"`
	SizeBytes  int64      `json:"size_bytes,omitempty"`
	StartedAt  *time.Time `json:"started_at,omitempty"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	Error      string     `json:"error,omitempty"`
}

// RemoteHost describes a saved remote Omamox daemon endpoint for the CLI and native app.
type RemoteHost struct {
	ID              string `json:"id,omitempty"`
	Name            string `json:"name"`
	URL             string `json:"url"`
	Token           string `json:"token,omitempty"`
	UseTailscaleSSH bool   `json:"use_tailscale_ssh,omitempty"`
	Default         bool   `json:"default,omitempty"`
}

// MouseRequest injects absolute pointer and mouse button events into a running VM via QMP.
type MouseRequest struct {
	Action     string  `json:"action"`               // click, double_click, move, down, up, scroll, drag
	X          float64 `json:"x"`                    // pixel X (or 0..1 when Normalized is true)
	Y          float64 `json:"y"`                    // pixel Y (or 0..1 when Normalized is true)
	ToX        float64 `json:"to_x,omitempty"`       // drag destination X
	ToY        float64 `json:"to_y,omitempty"`       // drag destination Y
	Normalized bool    `json:"normalized,omitempty"` // interpret coordinates in [0, 1] range
	Button     string  `json:"button,omitempty"`     // left (default), middle, right
	ScrollY    int     `json:"scroll_y,omitempty"`   // vertical scroll notches (positive=up, negative=down)
}

// WaitRequest polls until a VM reaches a target readiness condition.
type WaitRequest struct {
	For        string `json:"for,omitempty"`         // agent (default), running, ssh
	TimeoutSec int    `json:"timeout_sec,omitempty"` // default 60, max 600
}

// WaitResult reports the outcome of waiting for a VM readiness condition.
type WaitResult struct {
	VM        string  `json:"vm"`
	For       string  `json:"for"`
	Ready     bool    `json:"ready"`
	ElapsedMs int64   `json:"elapsed_ms"`
	State     VMState `json:"state"`
}

// GuestFileRequest reads or writes a file inside a running VM via QEMU Guest Agent.
type GuestFileRequest struct {
	Path    string `json:"path"`
	Content string `json:"content,omitempty"` // UTF-8 text or base64 when Base64 is true
	Base64  bool   `json:"base64,omitempty"`  // content is base64-encoded binary data
	Append  bool   `json:"append,omitempty"`  // append instead of truncating on write
}

// GuestFileResponse returns file content or write status from QEMU Guest Agent.
type GuestFileResponse struct {
	Path      string `json:"path"`
	Content   string `json:"content,omitempty"`
	Base64    bool   `json:"base64,omitempty"`
	SizeBytes int    `json:"size_bytes"`
}
