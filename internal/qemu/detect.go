package qemu

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"omamox/internal/model"
)

// Capabilities describes the QEMU/KVM/OVMF binaries available on this host.
type Capabilities struct {
	Arch                string
	QEMUBinary          string
	QEMUVersion         string
	DefaultMachine      string
	QEMUImgBinary       string
	OVMFCodePath        string
	OVMFVarsPath        string
	OVMFSecbootCodePath string
	OVMFSecbootVarsPath string
	GliffBinary         string
	KVM                 bool
	KVMError            string
	GPUAccelAvailable   bool
	VirtioVGAAvailable  bool
	VirtioVGAError      string
}

// HostTailscaleStatus describes the host machine's Tailscale connection status.
type HostTailscaleStatus struct {
	Binary       string
	Connected    bool
	Tailnet      string // MagicDNS suffix, e.g. "tail32f559.ts.net"
	IP           string // Primary 100.64.0.0/10 IPv4 address
	BackendState string
}

var (
	detectCacheMu  sync.Mutex
	detectCachedAt time.Time
	detectCached   Capabilities

	tailscaleCacheMu  sync.Mutex
	tailscaleCachedAt time.Time
	tailscaleCached   HostTailscaleStatus
)

const detectCacheTTL = 60 * time.Second

// DetectHostTailscale inspects the local host's Tailscale status (`tailscale status --self --peers=false --json`)
// with a 1.5s timeout and 60s cache.
func DetectHostTailscale() HostTailscaleStatus {
	tailscaleCacheMu.Lock()
	if !tailscaleCachedAt.IsZero() && time.Since(tailscaleCachedAt) < detectCacheTTL {
		st := tailscaleCached
		tailscaleCacheMu.Unlock()
		return st
	}
	tailscaleCacheMu.Unlock()

	var st HostTailscaleStatus
	if p, err := exec.LookPath("tailscale"); err == nil {
		st.Binary = p
		ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
		defer cancel()
		out, err := exec.CommandContext(ctx, p, "status", "--self", "--peers=false", "--json").Output()
		if err != nil {
			// Fallback for older tailscale builds without --peers=false
			ctx2, cancel2 := context.WithTimeout(context.Background(), 1500*time.Millisecond)
			defer cancel2()
			out, err = exec.CommandContext(ctx2, p, "status", "--self", "--json").Output()
		}
		if err == nil && len(out) > 0 {
			parsed := parseTailscaleStatusJSON(out)
			parsed.Binary = p
			st = parsed
		}
	}

	tailscaleCacheMu.Lock()
	tailscaleCached = st
	tailscaleCachedAt = time.Now()
	tailscaleCacheMu.Unlock()
	return st
}

func parseTailscaleStatusJSON(data []byte) HostTailscaleStatus {
	var raw struct {
		BackendState   string   `json:"BackendState"`
		TailscaleIPs   []string `json:"TailscaleIPs"`
		MagicDNSSuffix string   `json:"MagicDNSSuffix"`
		CurrentTailnet *struct {
			Name           string `json:"Name"`
			MagicDNSSuffix string `json:"MagicDNSSuffix"`
		} `json:"CurrentTailnet"`
		Self *struct {
			DNSName      string   `json:"DNSName"`
			TailscaleIPs []string `json:"TailscaleIPs"`
			Online       bool     `json:"Online"`
		} `json:"Self"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return HostTailscaleStatus{}
	}

	st := HostTailscaleStatus{
		BackendState: strings.TrimSpace(raw.BackendState),
	}

	ips := raw.TailscaleIPs
	if len(ips) == 0 && raw.Self != nil {
		ips = raw.Self.TailscaleIPs
	}
	if tsIP := FindTailscaleIP(ips); tsIP != "" {
		st.IP = tsIP
	} else {
		for _, ipStr := range ips {
			if ip := net.ParseIP(strings.TrimSpace(ipStr)); ip != nil && ip.To4() != nil {
				st.IP = ip.To4().String()
				break
			}
		}
	}

	tailnet := strings.TrimSuffix(strings.TrimSpace(raw.MagicDNSSuffix), ".")
	if tailnet == "" && raw.CurrentTailnet != nil {
		tailnet = strings.TrimSuffix(strings.TrimSpace(raw.CurrentTailnet.MagicDNSSuffix), ".")
	}
	if tailnet == "" && raw.Self != nil && raw.Self.DNSName != "" {
		dns := strings.TrimSuffix(strings.TrimSpace(raw.Self.DNSName), ".")
		if idx := strings.IndexByte(dns, '.'); idx >= 0 && idx+1 < len(dns) {
			tailnet = dns[idx+1:]
		}
	}
	st.Tailnet = tailnet
	st.Connected = strings.EqualFold(st.BackendState, "Running") && (st.IP != "" || (raw.Self != nil && raw.Self.Online))
	return st
}

// Detect inspects the local host for QEMU, qemu-img, UEFI firmware, Gliff, 3D GPU support, and KVM.
// Static binary/version/firmware/device probes are cached for 60s to avoid repeatedly spawning
// QEMU binaries on periodic host telemetry polls.
func Detect() Capabilities {
	arch := runtime.GOARCH
	detectCacheMu.Lock()
	var c Capabilities
	if !detectCachedAt.IsZero() && time.Since(detectCachedAt) < detectCacheTTL {
		c = detectCached
		detectCacheMu.Unlock()
	} else {
		detectCacheMu.Unlock()

		c.Arch = arch
		qemuBin := qemuBinaryNameForArch(arch)
		if p, err := exec.LookPath(qemuBin); err == nil {
			c.QEMUBinary = p
			if out, err := exec.Command(p, "--version").Output(); err == nil {
				line := strings.SplitN(strings.TrimSpace(string(out)), "\n", 2)[0]
				c.QEMUVersion = line
			}
			if arch == "arm64" {
				c.DefaultMachine = "virt"
			} else if out, err := exec.Command(p, "-machine", "help").Output(); err == nil {
				c.DefaultMachine = parseDefaultQ35Machine(string(out))
			}
			if out, err := exec.Command(p, "-device", "help").Output(); err == nil {
				c.GPUAccelAvailable = parseGPUAccelSupport(string(out))
			}
			c.VirtioVGAAvailable, c.VirtioVGAError = probeDisplayDevice(p, arch)
		}
		if c.DefaultMachine == "" {
			if arch == "arm64" {
				c.DefaultMachine = "virt"
			} else {
				c.DefaultMachine = "q35"
			}
		}
		if p, err := exec.LookPath("qemu-img"); err == nil {
			c.QEMUImgBinary = p
		}
		if p, err := exec.LookPath("gliff"); err == nil {
			c.GliffBinary = p
		}
		c.OVMFCodePath, c.OVMFVarsPath = findOVMFForArch(arch)
		c.OVMFSecbootCodePath, c.OVMFSecbootVarsPath = findOVMFSecbootForArch(arch)

		detectCacheMu.Lock()
		detectCached = c
		detectCachedAt = time.Now()
		detectCacheMu.Unlock()
	}

	// KVM hardware acceleration is supported on native amd64 and arm64 hosts.
	if arch != "amd64" && arch != "arm64" {
		c.KVM = false
		c.KVMError = fmt.Sprintf("KVM hardware acceleration requires amd64 or arm64 host (current arch: %s)", arch)
		return c
	}

	// KVM accessibility check is a fast open/close syscall, always probed live.
	f, err := os.OpenFile("/dev/kvm", os.O_RDWR, 0)
	if err == nil {
		f.Close()
		c.KVM = true
		c.KVMError = ""
	} else {
		c.KVM = false
		c.KVMError = err.Error()
	}

	return c
}

func normalizeArch(arch string) string {
	switch strings.ToLower(strings.TrimSpace(arch)) {
	case "arm64", "aarch64":
		return "arm64"
	case "amd64", "x86_64":
		return "amd64"
	default:
		return strings.ToLower(strings.TrimSpace(arch))
	}
}

func qemuBinaryNameForArch(arch string) string {
	if normalizeArch(arch) == "arm64" {
		return "qemu-system-aarch64"
	}
	return "qemu-system-x86_64"
}

func efiFirmwareForArch(arch string) (name, pkg string) {
	if normalizeArch(arch) == "arm64" {
		return "ARM64 EFI firmware", "edk2-aarch64"
	}
	return "OVMF UEFI firmware", "edk2-ovmf"
}

func parseGPUAccelSupport(deviceHelp string) bool {
	return strings.Contains(deviceHelp, "virtio-gpu-gl-pci") || strings.Contains(deviceHelp, "egl-headless")
}

// parseDefaultQ35Machine extracts the concrete versioned q35 machine type
// (e.g. "pc-q35-11.2") from `qemu-system-x86_64 -machine help` output,
// falling back to "q35" when unavailable.
func parseDefaultQ35Machine(helpOutput string) string {
	for _, line := range strings.Split(helpOutput, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[0] != "q35" {
			continue
		}
		const marker = "(alias of "
		if idx := strings.Index(line, marker); idx >= 0 {
			rest := line[idx+len(marker):]
			if end := strings.IndexByte(rest, ')'); end > 0 {
				target := strings.TrimSpace(rest[:end])
				if strings.HasPrefix(target, "pc-q35-") && !strings.ContainsAny(target, " \t,") {
					return target
				}
			}
		}
	}
	return "q35"
}

func findOVMF() (string, string) {
	return findOVMFForArch(runtime.GOARCH)
}

func findOVMFForArch(arch string) (string, string) {
	if normalizeArch(arch) == "arm64" {
		pairs := [][2]string{
			{"/usr/share/edk2/aarch64/QEMU_EFI.fd", "/usr/share/edk2/aarch64/QEMU_VARS.fd"},
			{"/usr/share/AAVMF/AAVMF_CODE.fd", "/usr/share/AAVMF/AAVMF_VARS.fd"},
		}
		for _, p := range pairs {
			if fileExists(p[0]) && fileExists(p[1]) {
				return p[0], p[1]
			}
		}
		for _, single := range []string{
			"/usr/share/edk2/aarch64/QEMU_EFI.fd",
			"/usr/share/AAVMF/AAVMF_CODE.fd",
			"/usr/share/qemu-efi-aarch64/QEMU_EFI.fd",
		} {
			if fileExists(single) {
				return single, ""
			}
		}
		return "", ""
	}

	pairs := [][2]string{
		// Arch Linux / Omarchy (edk2-ovmf)
		{"/usr/share/edk2/x64/OVMF_CODE.4m.fd", "/usr/share/edk2/x64/OVMF_VARS.4m.fd"},
		{"/usr/share/edk2/x64/OVMF_CODE.fd", "/usr/share/edk2/x64/OVMF_VARS.fd"},
		{"/usr/share/edk2-ovmf/x64/OVMF_CODE.4m.fd", "/usr/share/edk2-ovmf/x64/OVMF_VARS.4m.fd"},
		{"/usr/share/edk2-ovmf/x64/OVMF_CODE.fd", "/usr/share/edk2-ovmf/x64/OVMF_VARS.fd"},
		// Debian / Ubuntu / Fedora fallbacks
		{"/usr/share/OVMF/OVMF_CODE_4M.fd", "/usr/share/OVMF/OVMF_VARS_4M.fd"},
		{"/usr/share/OVMF/OVMF_CODE.fd", "/usr/share/OVMF/OVMF_VARS.fd"},
		{"/usr/share/qemu/OVMF_CODE.fd", "/usr/share/qemu/OVMF_VARS.fd"},
	}
	for _, p := range pairs {
		if fileExists(p[0]) && fileExists(p[1]) {
			return p[0], p[1]
		}
	}
	return "", ""
}

func findOVMFSecbootForArch(arch string) (string, string) {
	if normalizeArch(arch) == "arm64" {
		return "", ""
	}
	pairs := [][2]string{
		// Arch Linux / Omarchy (edk2-ovmf)
		{"/usr/share/edk2/x64/OVMF_CODE.secboot.4m.fd", "/usr/share/edk2/x64/OVMF_VARS.ms.4m.fd"},
		{"/usr/share/edk2/x64/OVMF_CODE.secboot.4m.fd", "/usr/share/edk2/x64/OVMF_VARS.4m.fd"},
		{"/usr/share/edk2/x64/OVMF_CODE.secboot.fd", "/usr/share/edk2/x64/OVMF_VARS.ms.fd"},
		{"/usr/share/edk2/x64/OVMF_CODE.secboot.fd", "/usr/share/edk2/x64/OVMF_VARS.fd"},
		{"/usr/share/edk2-ovmf/x64/OVMF_CODE.secboot.4m.fd", "/usr/share/edk2-ovmf/x64/OVMF_VARS.ms.4m.fd"},
		{"/usr/share/edk2-ovmf/x64/OVMF_CODE.secboot.4m.fd", "/usr/share/edk2-ovmf/x64/OVMF_VARS.4m.fd"},
		{"/usr/share/edk2-ovmf/x64/OVMF_CODE.secboot.fd", "/usr/share/edk2-ovmf/x64/OVMF_VARS.ms.fd"},
		{"/usr/share/edk2-ovmf/x64/OVMF_CODE.secboot.fd", "/usr/share/edk2-ovmf/x64/OVMF_VARS.fd"},
		// Debian / Ubuntu / Fedora fallbacks
		{"/usr/share/OVMF/OVMF_CODE_4M.ms.fd", "/usr/share/OVMF/OVMF_VARS_4M.ms.fd"},
		{"/usr/share/OVMF/OVMF_CODE_4M.secboot.fd", "/usr/share/OVMF/OVMF_VARS_4M.ms.fd"},
		{"/usr/share/OVMF/OVMF_CODE_4M.secboot.fd", "/usr/share/OVMF/OVMF_VARS_4M.fd"},
		{"/usr/share/edk2/ovmf/OVMF_CODE.secboot.fd", "/usr/share/edk2/ovmf/OVMF_VARS.secboot.fd"},
		{"/usr/share/edk2/ovmf/OVMF_CODE.secboot.fd", "/usr/share/edk2/ovmf/OVMF_VARS.fd"},
	}
	for _, p := range pairs {
		if fileExists(p[0]) && fileExists(p[1]) {
			return p[0], p[1]
		}
	}
	return "", ""
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

// HostStats collects live host information for the dashboard and doctor checks.
func HostStats(dataDir string, totalVMs, runningVMs, totalImages int) model.HostInfo {
	caps := Detect()
	hostname, _ := os.Hostname()

	info := model.HostInfo{
		Hostname:          hostname,
		Arch:              cmp.Or(caps.Arch, runtime.GOARCH),
		Kernel:            readKernelRelease(),
		OmarchyTinyHost:   isOmarchyTinyHost(),
		KVM:               caps.KVM,
		KVMError:          caps.KVMError,
		GPUAccelAvailable: caps.GPUAccelAvailable,
		QEMUBinary:        caps.QEMUBinary,
		QEMUVersion:       caps.QEMUVersion,
		QEMUImgBinary:     caps.QEMUImgBinary,
		OVMFCodePath:      caps.OVMFCodePath,
		OVMFVarsPath:      caps.OVMFVarsPath,
		CPUCores:          runtime.NumCPU(),
		LoadAvg1:          readLoadAvg1(),
		DataDir:           dataDir,
		TotalVMs:          totalVMs,
		RunningVMs:        runningVMs,
		TotalImages:       totalImages,
	}

	info.MemTotalBytes, info.MemAvailBytes = readMemInfo()
	if info.MemTotalBytes >= info.MemAvailBytes {
		info.MemUsedBytes = info.MemTotalBytes - info.MemAvailBytes
	}

	var stat syscall.Statfs_t
	if err := syscall.Statfs(dataDir, &stat); err == nil {
		info.DiskTotalBytes = stat.Blocks * uint64(stat.Bsize)
		info.DiskFreeBytes = stat.Bavail * uint64(stat.Bsize)
	}

	return info
}

// Doctor returns actionable host readiness checks.
func Doctor(dataDir string) []model.DoctorCheck {
	caps := Detect()
	arch := cmp.Or(caps.Arch, runtime.GOARCH)
	qemuName := qemuBinaryNameForArch(arch)
	fwName, fwPackage := efiFirmwareForArch(arch)
	checks := []model.DoctorCheck{
		{
			Name:    qemuName,
			OK:      caps.QEMUBinary != "",
			Detail:  cmp.Or(caps.QEMUVersion, "not found in PATH"),
			FixHint: "sudo pacman -S qemu-full",
		},
		{
			Name:    "qemu-img",
			OK:      caps.QEMUImgBinary != "",
			Detail:  cmp.Or(caps.QEMUImgBinary, "not found in PATH"),
			FixHint: "sudo pacman -S qemu-img (included in qemu-full)",
		},
		{
			Name:    "KVM hardware acceleration",
			OK:      caps.KVM,
			Detail:  kvmDetail(caps),
			FixHint: "Enable virtualization in BIOS and add user to kvm group: sudo usermod -aG kvm $USER",
		},
		{
			Name:    fwName,
			OK:      caps.OVMFCodePath != "",
			Detail:  cmp.Or(caps.OVMFCodePath, "not found (UEFI VMs need "+fwPackage+")"),
			FixHint: "sudo pacman -S " + fwPackage,
		},
		{
			Name:     "Display device",
			OK:       caps.QEMUBinary != "" && caps.VirtioVGAAvailable,
			Optional: true,
			Detail:   virtioVGADetail(caps, arch),
			FixHint:  virtioVGAFixHint(arch),
		},
		{
			Name:     "Gliff remote desktop",
			OK:       caps.GliffBinary != "",
			Optional: true,
			Detail:   cmp.Or(caps.GliffBinary, "not found in PATH (optional for one-click native Hyprland remote desktop)"),
			FixHint:  "Install gliff on Omarchy for one-click remote desktop sessions",
		},
	}

	if _, err := os.Stat(dataDir); err == nil {
		checks = append(checks, model.DoctorCheck{
			Name:   "Data directory",
			OK:     true,
			Detail: dataDir,
		})
	} else {
		checks = append(checks, model.DoctorCheck{
			Name:    "Data directory",
			OK:      false,
			Detail:  fmt.Sprintf("%s (%v)", dataDir, err),
			FixHint: "mkdir -p " + dataDir,
		})
	}

	checks = append(checks, systemdBPFIsolationCheck())
	checks = append(checks, CheckIsolatedDNS("/etc/resolv.conf"))

	return checks
}

func displayDeviceNameForArch(arch string) string {
	if normalizeArch(arch) == "arm64" {
		return "virtio-gpu-pci"
	}
	return "virtio-vga"
}

// probeDisplayDevice verifies that QEMU's default display device module actually
// loads without crashing (e.g. Arch Linux segfaults when qemu-hw-display-virtio-vga
// is installed without qemu-hw-display-virtio-gpu and qemu-hw-display-virtio-gpu-pci).
func probeDisplayDevice(qemuBin, arch string) (bool, string) {
	dev := displayDeviceNameForArch(arch)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, qemuBin, "-device", dev+",help").CombinedOutput()
	if err != nil {
		detail := strings.TrimSpace(string(out))
		if detail == "" {
			detail = err.Error()
		}
		return false, fmt.Sprintf("%s failed to load (%s)", dev, detail)
	}
	return true, ""
}

func virtioVGADetail(c Capabilities, arch string) string {
	dev := displayDeviceNameForArch(arch)
	if c.QEMUBinary == "" {
		return "QEMU not installed"
	}
	if c.VirtioVGAAvailable {
		return dev + " ready (required only for non-headless VMs)"
	}
	if c.VirtioVGAError != "" {
		return c.VirtioVGAError + " (headless VMs with --headless still work)"
	}
	return dev + " unavailable (headless VMs with --headless still work)"
}

func virtioVGAFixHint(arch string) string {
	if normalizeArch(arch) == "arm64" {
		return "sudo pacman -S qemu-hw-display-virtio-gpu qemu-hw-display-virtio-gpu-pci (or pass --headless)"
	}
	return "sudo pacman -S qemu-hw-display-virtio-vga qemu-hw-display-virtio-gpu qemu-hw-display-virtio-gpu-pci (or pass --headless)"
}

// CheckIsolatedDNS verifies whether /etc/resolv.conf has at least one nameserver
// reachable from an --isolate-network VM (i.e. not blocked by IPAddressDeny, or 127.0.0.53).
func CheckIsolatedDNS(resolvConfPath string) model.DoctorCheck {
	const name = "Isolated guest DNS"
	b, err := os.ReadFile(resolvConfPath)
	if err != nil {
		return model.DoctorCheck{
			Name:     name,
			OK:       true,
			Optional: true,
			Detail:   fmt.Sprintf("could not read %s (%v)", resolvConfPath, err),
		}
	}
	var allowed, blocked []string
	for _, line := range strings.Split(string(b), "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) < 2 || fields[0] != "nameserver" {
			continue
		}
		ns := fields[1]
		ip := net.ParseIP(ns)
		if ip == nil {
			continue
		}
		if IsIPAllowedByIsolation(ip) {
			allowed = append(allowed, ns)
		} else {
			blocked = append(blocked, ns)
		}
	}
	if len(allowed) == 0 && len(blocked) > 0 {
		return model.DoctorCheck{
			Name:     name,
			OK:       false,
			Optional: true,
			Detail:   fmt.Sprintf("all nameservers in %s (%s) are blocked by --isolate-network IPAddressDeny", resolvConfPath, strings.Join(blocked, ", ")),
			FixHint:  "Point /etc/resolv.conf at systemd-resolved (127.0.0.53) or a public resolver so slirp DNS works under --isolate-network",
		}
	}
	if len(allowed) == 0 {
		return model.DoctorCheck{
			Name:     name,
			OK:       true,
			Optional: true,
			Detail:   fmt.Sprintf("no nameservers listed in %s", resolvConfPath),
		}
	}
	return model.DoctorCheck{
		Name:     name,
		OK:       true,
		Optional: true,
		Detail:   fmt.Sprintf("%s reachable under --isolate-network (%s)", strings.Join(allowed, ", "), resolvConfPath),
	}
}

func systemdBPFIsolationCheck() model.DoctorCheck {
	const name = "Network isolation (systemd BPF)"
	systemdRun, err := exec.LookPath("systemd-run")
	if err != nil {
		return model.DoctorCheck{
			Name:    name,
			OK:      false,
			Detail:  "systemd-run not found in PATH",
			FixHint: "Install systemd to enforce --isolate-network via cgroup BPF IPAddressDeny",
		}
	}
	if os.Geteuid() != 0 {
		return model.DoctorCheck{
			Name:    name,
			OK:      false,
			Detail:  fmt.Sprintf("running as non-root (euid=%d); systemd BPF IPAddressDeny requires running omamoxd as root (system systemd manager)", os.Geteuid()),
			FixHint: "Run omamoxd as a root system service to enable --isolate-network",
		}
	}
	if !fileExists("/sys/fs/cgroup/cgroup.controllers") {
		return model.DoctorCheck{
			Name:    name,
			OK:      false,
			Detail:  "cgroup v2 unified hierarchy not detected at /sys/fs/cgroup/cgroup.controllers",
			FixHint: "Boot with cgroup v2 enabled for systemd BPF IPAddressDeny",
		}
	}
	return model.DoctorCheck{
		Name:   name,
		OK:     true,
		Detail: fmt.Sprintf("%s ready under root system systemd manager (cgroup v2)", systemdRun),
	}
}

func kvmDetail(c Capabilities) string {
	if c.KVM {
		return "/dev/kvm accessible"
	}
	return fmt.Sprintf("unavailable (%s) — will fall back to slower software emulation (TCG)", c.KVMError)
}

func readKernelRelease() string {
	b, err := os.ReadFile("/proc/sys/kernel/osrelease")
	if err != nil {
		return runtime.GOOS
	}
	return strings.TrimSpace(string(b))
}

func isOmarchyTinyHost() bool {
	if os.Getenv("OMARCHY_TINY") == "1" {
		return true
	}
	if b, err := os.ReadFile("/proc/cmdline"); err == nil {
		if strings.Contains(" "+string(b)+" ", " omarchy.tiny ") {
			return true
		}
	}
	if xdg := os.Getenv("XDG_RUNTIME_DIR"); xdg != "" {
		if fileExists(xdg + "/omarchy-tiny") {
			return true
		}
	}
	return false
}

func readLoadAvg1() float64 {
	b, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return 0
	}
	fields := strings.Fields(string(b))
	if len(fields) == 0 {
		return 0
	}
	v, _ := strconv.ParseFloat(fields[0], 64)
	return v
}

func readMemInfo() (total, avail uint64) {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return 0, 0
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "MemTotal:") {
			total = parseMemKB(line) * 1024
		} else if strings.HasPrefix(line, "MemAvailable:") {
			avail = parseMemKB(line) * 1024
		}
	}
	return total, avail
}

func parseMemKB(line string) uint64 {
	fields := strings.Fields(line)
	if len(fields) < 2 {
		return 0
	}
	v, _ := strconv.ParseUint(fields[1], 10, 64)
	return v
}
