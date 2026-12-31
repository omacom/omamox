package qemu

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"omamox/internal/iso9660"
	"omamox/internal/model"
	"omamox/internal/sshkeys"
)

const (
	ioctlFICLONE = 0x40049409

	// SeedCDROMDeviceID is the QEMU qdev ID of the removable virtio-scsi CD-ROM
	// holding seed.iso, used for live QMP ejection after first-boot provisioning.
	SeedCDROMDeviceID = "omamox-seed-dev"

	// PrimaryDiskDeviceID is the QMP block device ID for the primary VM disk,
	// used for live disk-only internal snapshots (blockdev-snapshot-internal-sync).
	PrimaryDiskDeviceID = "disk0"

	maxCustomCloudInitBytes = 256 * 1024
)

// ErrQMPTimeout is returned by LaunchWithBoot when QEMU started and is still
// alive, but its QMP monitor socket did not become ready within the startup window.
var ErrQMPTimeout = errors.New("qemu started but QMP socket did not become ready in time")

var ovmfCacheMu sync.Mutex

// BootOptions configures optional direct-kernel fast-boot, installer overrides,
// and host directory metadata used for isolated VM sandboxing.
type BootOptions struct {
	ISOPath          string
	VirtIOWinISOPath string
	KernelPath       string
	InitrdPath       string
	KernelArgs       string
	CacheDir         string
	ImagesDir        string
	KeysDir          string
	DaemonSock       string
}

// VMPaths groups all filesystem and socket paths for a single VM instance.
type VMPaths struct {
	DataDir       string
	RunDir        string
	Disk          string
	SeedISO       string
	BootstrapFile string
	OVMFVars      string
	OVMFVarsQCOW2 string
	TPMDir        string
	TPMSock       string
	TPMPIDFile    string
	QMPSock       string
	VNCSock       string
	SerialSock    string
	QGASock       string
	PIDFile       string
	LogFile       string
}

// ResolveVMPaths computes deterministic disk and runtime socket paths for a VM.
func ResolveVMPaths(dataDir, runDir string) VMPaths {
	return VMPaths{
		DataDir:       dataDir,
		RunDir:        runDir,
		Disk:          filepath.Join(dataDir, "disk.qcow2"),
		SeedISO:       filepath.Join(runDir, "seed.iso"),
		BootstrapFile: filepath.Join(runDir, "bootstrap.json"),
		OVMFVars:      filepath.Join(dataDir, "OVMF_VARS.fd"),
		OVMFVarsQCOW2: filepath.Join(dataDir, "OVMF_VARS.qcow2"),
		TPMDir:        filepath.Join(dataDir, "tpm"),
		TPMSock:       filepath.Join(runDir, "swtpm.sock"),
		TPMPIDFile:    filepath.Join(runDir, "swtpm.pid"),
		QMPSock:       filepath.Join(runDir, "qmp.sock"),
		VNCSock:       filepath.Join(runDir, "vnc.sock"),
		SerialSock:    filepath.Join(runDir, "serial.sock"),
		QGASock:       filepath.Join(runDir, "qga.sock"),
		PIDFile:       filepath.Join(runDir, "qemu.pid"),
		LogFile:       filepath.Join(dataDir, "qemu.log"),
	}
}

var validTailscaleTagsRe = regexp.MustCompile(`^tag:[a-zA-Z0-9][a-zA-Z0-9._-]*(,tag:[a-zA-Z0-9][a-zA-Z0-9._-]*)*$`)

// ValidateTailscaleTags validates a comma-separated list of Tailscale ACL tags (e.g. "tag:omarchy,tag:dev").
// An empty string is valid and represents no tags.
func ValidateTailscaleTags(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	if !validTailscaleTagsRe.MatchString(trimmed) {
		return "", fmt.Errorf("invalid tailscale tags %q (expected comma-separated tag:<name>, e.g. tag:omarchy,tag:dev)", raw)
	}
	return trimmed, nil
}

// ValidateCustomCloudInit validates an optional user-supplied cloud-init payload.
// It returns kind ("cloud-config", "script", or ""), normalized LF text, or an error
// if the payload exceeds 256 KiB, contains NUL bytes, or has an unsupported header.
func ValidateCustomCloudInit(raw string) (kind string, normalized string, err error) {
	if len(raw) > maxCustomCloudInitBytes {
		return "", "", fmt.Errorf("custom cloud-init payload exceeds %d KiB limit", maxCustomCloudInitBytes/1024)
	}
	if strings.ContainsRune(raw, 0) {
		return "", "", errors.New("custom cloud-init payload must be valid text (contains NUL byte)")
	}
	normalized = strings.TrimPrefix(raw, "\xef\xbb\xbf")
	normalized = strings.ReplaceAll(normalized, "\r\n", "\n")
	if strings.TrimSpace(normalized) == "" {
		return "", "", nil
	}
	firstLine, _, _ := strings.Cut(normalized, "\n")
	switch {
	case strings.TrimRight(firstLine, " \t") == "#cloud-config":
		kind = "cloud-config"
	case strings.HasPrefix(firstLine, "#!") && strings.TrimSpace(firstLine[2:]) != "":
		kind = "script"
	default:
		return "", "", errors.New("custom cloud-init must start with #cloud-config or a #! shebang")
	}
	if !strings.HasSuffix(normalized, "\n") {
		normalized += "\n"
	}
	return kind, normalized, nil
}

// ProvisionOptions controls the NoCloud CIDATA seed image built for a VM.
type ProvisionOptions struct {
	InstanceID            string
	Hostname              string
	Username              string
	Password              string
	SSHPublicKey          string
	SSHPublicKeys         []string
	Mode                  string // "tiny" or "full"
	TinyMode              bool
	PasswordlessLogin     bool
	Shares                []model.ShareMount
	Tailscale             bool
	TailscaleAuthKey      string
	TailscaleHostname     string
	TailscaleSSH          bool
	TailscaleTags         string
	PureTailscaleSSH      bool
	TailscaleAcceptRoutes *bool
	CustomCloudInit       string
}

func effectiveTailscaleAcceptRoutes(opts ProvisionOptions) bool {
	if opts.TailscaleAcceptRoutes == nil {
		return true
	}
	return *opts.TailscaleAcceptRoutes
}

func effectiveTinyMode(opts ProvisionOptions) bool {
	if opts.Mode != "" {
		return strings.EqualFold(strings.TrimSpace(opts.Mode), model.ModeTiny)
	}
	return opts.TinyMode
}

func collectSSHKeys(opts ProvisionOptions) []string {
	all := make([]string, 0, len(opts.SSHPublicKeys)+1)
	all = append(all, opts.SSHPublicKeys...)
	all = append(all, opts.SSHPublicKey)
	return sshkeys.MergeAuthorizedKeys(all...)
}

func shellSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// escapeQEMUOpt escapes commas in QEMU comma-delimited option values (`file=...`, `path=...`).
func escapeQEMUOpt(s string) string {
	return strings.ReplaceAll(s, ",", ",,")
}

// WriteSeedISO generates a pure-Go NoCloud CIDATA ISO containing both standard
// cloud-init files (meta-data, user-data) and an omamox-provision.sh fallback
// for golden Omarchy images without cloud-init installed.
func WriteSeedISO(destPath string, opts ProvisionOptions) error {
	if opts.Username == "" {
		opts.Username = "omarchy"
	}
	tags, err := ValidateTailscaleTags(opts.TailscaleTags)
	if err != nil {
		return err
	}
	opts.TailscaleTags = tags

	ciKind, ciNorm, err := ValidateCustomCloudInit(opts.CustomCloudInit)
	if err != nil {
		return err
	}
	opts.CustomCloudInit = ciNorm

	instanceID := strings.TrimSpace(opts.InstanceID)
	if instanceID == "" {
		instanceID = "omamox-" + opts.Hostname
	}
	metaData := fmt.Sprintf("instance-id: %s\nlocal-hostname: %s\n", instanceID, opts.Hostname)
	userData := buildCloudInitUserData(opts)
	script := buildProvisionScriptWithEmbed(opts, false)

	files := []iso9660.File{
		{Name: "meta-data", Data: []byte(metaData)},
		{Name: "user-data", Data: []byte(userData)},
		{Name: "omamox-provision.sh", Data: []byte(script)},
	}
	if ciKind == "script" {
		files = append(files, iso9660.File{Name: "omamox-user-init.sh", Data: []byte(ciNorm)})
	}

	return iso9660.WriteFile(destPath, "CIDATA", files)
}

func buildCloudInitUserData(opts ProvisionOptions) string {
	var b strings.Builder
	b.WriteString("#cloud-config\n")
	b.WriteString(fmt.Sprintf("hostname: %q\n", opts.Hostname))
	b.WriteString("manage_etc_hosts: true\n")
	if opts.Password != "" && !opts.PureTailscaleSSH {
		b.WriteString("ssh_pwauth: true\n")
	} else {
		b.WriteString("ssh_pwauth: false\n")
	}
	b.WriteString("users:\n")
	b.WriteString(fmt.Sprintf("  - name: %q\n", opts.Username))
	b.WriteString("    groups: [wheel, video, render]\n")
	b.WriteString("    shell: /bin/bash\n")
	b.WriteString("    sudo: ALL=(ALL) NOPASSWD:ALL\n")
	if opts.Password != "" {
		b.WriteString("    lock_passwd: false\n")
	} else {
		b.WriteString("    lock_passwd: true\n")
	}
	if !opts.PureTailscaleSSH {
		if keys := collectSSHKeys(opts); len(keys) > 0 {
			b.WriteString("    ssh_authorized_keys:\n")
			for _, key := range keys {
				b.WriteString(fmt.Sprintf("      - %q\n", key))
			}
		}
	}
	if opts.Password != "" {
		b.WriteString("chpasswd:\n")
		b.WriteString("  expire: false\n")
		b.WriteString("  users:\n")
		b.WriteString(fmt.Sprintf("    - name: %q\n", opts.Username))
		b.WriteString(fmt.Sprintf("      password: %q\n", opts.Password))
		b.WriteString("      type: text\n")
	}
	b.WriteString("runcmd:\n")
	b.WriteString("  - [bash, -c, \"mkdir -p /mnt/cidata && mount -o ro LABEL=CIDATA /mnt/cidata 2>/dev/null || true; if [ -f /mnt/cidata/omamox-provision.sh ]; then bash /mnt/cidata/omamox-provision.sh; fi; umount /mnt/cidata 2>/dev/null || true\"]\n")
	base := b.String()

	if kind, custom, err := ValidateCustomCloudInit(opts.CustomCloudInit); err == nil && kind == "cloud-config" {
		return mergeCloudInitMultipart(base, custom)
	}
	return base
}

func mergeCloudInitMultipart(baseConfig, userConfig string) string {
	boundary := generateUniqueBoundary(baseConfig, userConfig)
	var b strings.Builder
	b.WriteString(fmt.Sprintf("Content-Type: multipart/mixed; boundary=%q\n", boundary))
	b.WriteString("MIME-Version: 1.0\n\n")
	writeMultipartCloudConfig(&b, boundary, "omamox-base.yaml", baseConfig)
	writeMultipartCloudConfig(&b, boundary, "omamox-user.yaml", userConfig)
	b.WriteString("--" + boundary + "--\n")
	return b.String()
}

func writeMultipartCloudConfig(b *strings.Builder, boundary, filename, body string) {
	b.WriteString("--" + boundary + "\n")
	b.WriteString("Content-Type: text/cloud-config; charset=\"utf-8\"\n")
	b.WriteString("MIME-Version: 1.0\n")
	b.WriteString(fmt.Sprintf("Content-Disposition: attachment; filename=%q\n\n", filename))
	b.WriteString(body)
	if !strings.HasSuffix(body, "\n") {
		b.WriteByte('\n')
	}
}

func generateUniqueBoundary(parts ...string) string {
	for i := 0; ; i++ {
		var rnd [12]byte
		var cand string
		if _, err := rand.Read(rnd[:]); err == nil {
			cand = "==OMAMOX-" + hex.EncodeToString(rnd[:]) + "=="
		} else {
			cand = fmt.Sprintf("==OMAMOX-BOUNDARY-%d-%d==", time.Now().UnixNano(), i)
		}
		collides := false
		for _, p := range parts {
			if strings.Contains(p, cand) {
				collides = true
				break
			}
		}
		if !collides {
			return cand
		}
	}
}

// BuildProvisionScript renders the Omamox provisioning bash script for opts.
// Used both inside CIDATA seed ISOs and piped directly into qemu-guest-agent
// guest-exec with OMAMOX_FORCE_PROVISION=1 when claiming a warm standby VM.
func BuildProvisionScript(opts ProvisionOptions) string {
	if opts.Username == "" {
		opts.Username = "omarchy"
	}
	if tags, err := ValidateTailscaleTags(opts.TailscaleTags); err == nil {
		opts.TailscaleTags = tags
	} else {
		opts.TailscaleTags = ""
	}
	return buildProvisionScriptWithEmbed(opts, true)
}

func buildProvisionScript(opts ProvisionOptions) string {
	return buildProvisionScriptWithEmbed(opts, false)
}

func buildProvisionScriptWithEmbed(opts ProvisionOptions, embedUserScript bool) string {
	tiny := effectiveTinyMode(opts)
	keys := collectSSHKeys(opts)
	tsAcceptRoutes := effectiveTailscaleAcceptRoutes(opts)
	ciKind, ciNorm, _ := ValidateCustomCloudInit(opts.CustomCloudInit)

	var b strings.Builder
	b.WriteString("#!/bin/bash\n")
	b.WriteString("set -euo pipefail\n\n")
	b.WriteString("# Serialize provisioning against concurrent first-boot and warm-pool claim runs\n")
	b.WriteString("mkdir -p /run/lock\n")
	b.WriteString("exec 9>/run/lock/omamox-provision.lock\n")
	b.WriteString("flock -w 60 9\n\n")
	b.WriteString("# Omamox first-boot provisioning for Omarchy Tiny / Full Omarchy\n")
	tsEnable := opts.Tailscale && strings.TrimSpace(opts.TailscaleAuthKey) != ""
	tsKey := ""
	tsTags := ""
	tsSSH := opts.PureTailscaleSSH
	if tsEnable {
		tsKey = strings.TrimSpace(opts.TailscaleAuthKey)
		if opts.TailscaleSSH || opts.PureTailscaleSSH {
			tsSSH = true
		}
		if validated, err := ValidateTailscaleTags(opts.TailscaleTags); err == nil {
			tsTags = validated
		}
	}

	tsHost := strings.TrimSpace(opts.TailscaleHostname)
	if tsHost == "" {
		tsHost = opts.Hostname
	}

	b.WriteString(fmt.Sprintf("VM_INSTANCE_ID=%s\n", shellSingleQuote(strings.TrimSpace(opts.InstanceID))))
	b.WriteString(fmt.Sprintf("VM_HOST=%s\n", shellSingleQuote(opts.Hostname)))
	b.WriteString(fmt.Sprintf("VM_USER=%s\n", shellSingleQuote(opts.Username)))
	b.WriteString(fmt.Sprintf("VM_PASS=%s\n", shellSingleQuote(opts.Password)))
	b.WriteString(fmt.Sprintf("VM_TINY=%t\n", tiny))
	b.WriteString(fmt.Sprintf("VM_AUTOLOGIN=%t\n", opts.PasswordlessLogin))
	b.WriteString(fmt.Sprintf("VM_PURE_TS_SSH=%t\n", opts.PureTailscaleSSH))
	b.WriteString(fmt.Sprintf("VM_TS_ENABLE=%t\n", tsEnable))
	b.WriteString(fmt.Sprintf("VM_TS_AUTHKEY=%s\n", shellSingleQuote(tsKey)))
	b.WriteString(fmt.Sprintf("VM_TS_HOST=%s\n", shellSingleQuote(tsHost)))
	b.WriteString(fmt.Sprintf("VM_TS_SSH=%t\n", tsSSH))
	b.WriteString(fmt.Sprintf("VM_TS_ACCEPT_ROUTES=%t\n", tsAcceptRoutes))
	b.WriteString(fmt.Sprintf("VM_TS_TAGS=%s\n\n", shellSingleQuote(tsTags)))

	b.WriteString(`# Skip re-provisioning on subsequent reboots unless forced (warm pool claim), instance identity changed (clone/new VM), or seed ISO changed
SEED_HASH=""
if [ -f "$0" ]; then
  SEED_HASH=$(sha256sum "$0" 2>/dev/null | awk '{print $1}' || true)
fi
FORCE_PROVISION="${OMAMOX_FORCE_PROVISION:-0}"
CURRENT_INSTANCE_ID=$(cat /var/lib/omamox-instance-id 2>/dev/null || true)
IDENTITY_CHANGED=false
if [ -n "$VM_INSTANCE_ID" ] && [ "$CURRENT_INSTANCE_ID" != "$VM_INSTANCE_ID" ]; then
  IDENTITY_CHANGED=true
fi
FIRST_BOOT=false
if [ "$FORCE_PROVISION" = "1" ] || [ "$IDENTITY_CHANGED" = "true" ] || [ ! -f /var/lib/omamox-provisioned ]; then
  FIRST_BOOT=true
elif [ -n "$SEED_HASH" ] && [ -f /var/lib/omamox-seed.sha256 ] && [ "$(cat /var/lib/omamox-seed.sha256 2>/dev/null || true)" = "$SEED_HASH" ]; then
  touch /run/omamox-ready
  exit 0
fi

# Detect native Omarchy Cloud guest image (cloud-init + vkms headless Hyprland + gliff)
IS_OMARCHY_CLOUD=false
if [ -x /usr/local/bin/omarchy-cloud-setup ] ||
   grep -qx 'profile=cloud' /var/lib/omarchy/image/target /var/lib/omarchy/image/target.booted 2>/dev/null ||
   grep -qx 'cloud' /etc/omarchy/profile 2>/dev/null; then
  IS_OMARCHY_CLOUD=true
fi

# 0. Reset per-instance machine-id, SSH host keys, and Tailscale node state on clone or warm-pool claim.
# On fresh first boot of an Omarchy Cloud image (CURRENT_INSTANCE_ID empty), cloud-init has already
# generated fresh per-instance machine-id and ed25519+rsa SSH host keys, so preserve them.
if [ "$IDENTITY_CHANGED" = "true" ]; then
  if [ -n "$CURRENT_INSTANCE_ID" ] || [ ! -s /etc/machine-id ]; then
    rm -f /etc/machine-id
    systemd-machine-id-setup 2>/dev/null || dbus-uuidgen --ensure=/etc/machine-id 2>/dev/null || true
  fi
  if [ -n "$CURRENT_INSTANCE_ID" ] || [ ! -f /etc/ssh/ssh_host_ed25519_key ]; then
    rm -f /etc/ssh/ssh_host_*
    if [ "$IS_OMARCHY_CLOUD" = "true" ]; then
      ssh-keygen -q -t ed25519 -N "" -f /etc/ssh/ssh_host_ed25519_key >/dev/null 2>&1 || true
      ssh-keygen -q -t rsa -N "" -f /etc/ssh/ssh_host_rsa_key >/dev/null 2>&1 || true
    else
      ssh-keygen -A >/dev/null 2>&1 || true
    fi
    systemctl is-active -q sshd.service 2>/dev/null && systemctl reload sshd.service 2>/dev/null || true
  fi
  if [ -n "$CURRENT_INSTANCE_ID" ] || [ -f /var/lib/tailscale/tailscaled.state ]; then
    systemctl stop tailscaled.service 2>/dev/null || true
    rm -f /var/lib/tailscale/tailscaled.state /var/lib/omamox-tailscale-joined /etc/omamox/tailscale.env /etc/omamox/ts.key
  fi
fi

# 1. Hostname
hostnamectl set-hostname "$VM_HOST" 2>/dev/null || echo "$VM_HOST" > /etc/hostname
if [ -f /etc/hosts ] && grep -q '^127\.0\.1\.1' /etc/hosts; then
  sed -i -E "s/^127\.0\.1\.1.*/127.0.1.1\t$VM_HOST/" /etc/hosts 2>/dev/null || true
fi

# 2. Ensure user exists with sudo + Omarchy Cloud / desktop groups (initial password applied only on first boot)
if ! id "$VM_USER" >/dev/null 2>&1; then
  useradd -m -G wheel,video,render -s /bin/bash "$VM_USER"
fi
for grp in wheel video render seat docker; do
  if getent group "$grp" >/dev/null 2>&1; then
    usermod -aG "$grp" "$VM_USER" 2>/dev/null || true
  fi
done
if [ "$FIRST_BOOT" = "true" ] && [ -n "$VM_PASS" ]; then
  printf '%s:%s\n' "$VM_USER" "$VM_PASS" | chpasswd
  passwd -u "$VM_USER" 2>/dev/null || true
fi
mkdir -p /etc/sudoers.d
VM_UID=$(id -u "$VM_USER" 2>/dev/null || true)
if [ -n "$VM_UID" ]; then
  printf '%s ALL=(ALL) NOPASSWD: ALL\n' "$VM_USER" > "/etc/sudoers.d/99-omarchy-permanent-nopasswd-$VM_UID"
  chown root:root "/etc/sudoers.d/99-omarchy-permanent-nopasswd-$VM_UID"
  chmod 0440 "/etc/sudoers.d/99-omarchy-permanent-nopasswd-$VM_UID"
  rm -f "/etc/sudoers.d/90-omamox-$VM_USER"
else
  printf '%s ALL=(ALL) NOPASSWD: ALL\n' "$VM_USER" > "/etc/sudoers.d/90-omamox-$VM_USER"
  chmod 0440 "/etc/sudoers.d/90-omamox-$VM_USER"
fi

# 3. SSH keys & sshd (never use synchronous --now inside omamox-firstboot.service to avoid Before=sshd.service deadlock)
USER_HOME=$(getent passwd "$VM_USER" | cut -d: -f6)
`)
	if opts.PureTailscaleSSH {
		b.WriteString(`systemctl disable sshd.service sshd.socket 2>/dev/null || true
systemctl mask sshd.service sshd.socket 2>/dev/null || true
systemctl stop --no-block sshd.service sshd.socket 2>/dev/null || true
`)
	} else {
		if len(keys) > 0 {
			b.WriteString(`if [ -n "$USER_HOME" ]; then
  mkdir -p "$USER_HOME/.ssh"
`)
			for _, key := range keys {
				qk := shellSingleQuote(key)
				b.WriteString(fmt.Sprintf("  grep -qxF %s \"$USER_HOME/.ssh/authorized_keys\" 2>/dev/null || printf '%%s\\n' %s >> \"$USER_HOME/.ssh/authorized_keys\"\n", qk, qk))
			}
			b.WriteString(`  chown -R "$VM_USER:$VM_USER" "$USER_HOME/.ssh"
  chmod 700 "$USER_HOME/.ssh"
  chmod 600 "$USER_HOME/.ssh/authorized_keys"
fi
`)
		}
		b.WriteString(`systemctl enable sshd.service 2>/dev/null || true
systemctl is-active -q sshd.service 2>/dev/null || systemctl start --no-block sshd.service 2>/dev/null || true
`)
	}
	b.WriteString(`systemctl enable qemu-guest-agent.service 2>/dev/null || true
systemctl is-active -q qemu-guest-agent.service 2>/dev/null || systemctl start --no-block qemu-guest-agent.service 2>/dev/null || true

# Include Omarchy bin directories in PATH when invoked from systemd
export PATH="$PATH:/usr/local/bin"
if [ -n "$USER_HOME" ] && [ -d "$USER_HOME/.local/share/omarchy/bin" ]; then
  export PATH="$USER_HOME/.local/share/omarchy/bin:$PATH"
fi

# 4. Configure Omarchy Cloud / Tiny / Full mode
if [ "$IS_OMARCHY_CLOUD" = "true" ]; then
  if [ -n "$USER_HOME" ]; then
    mkdir -p "$USER_HOME/.local/state/omarchy"
    if [ "$VM_TINY" = "true" ]; then
      rm -f "$USER_HOME/.local/state/omarchy/cloud-full"
    else
      : > "$USER_HOME/.local/state/omarchy/cloud-full"
      rm -f "$USER_HOME/.local/state/omarchy/tiny"
    fi
    chown -R "$VM_USER:$VM_USER" "$USER_HOME/.local"
  fi
  if [ -x /usr/local/bin/omarchy-cloud-setup ]; then
    /usr/local/bin/omarchy-cloud-setup || true
  fi
  VM_UID=$(id -u "$VM_USER" 2>/dev/null || true)
  if [ -n "$VM_UID" ] && [ -d "/run/user/$VM_UID" ]; then
    if [ "$VM_TINY" != "true" ] && [ -f "/run/user/$VM_UID/omarchy-tiny" ]; then
      runuser -u "$VM_USER" -- env XDG_RUNTIME_DIR="/run/user/$VM_UID" \
        systemctl --user restart omarchy-cloud-headless.service 2>/dev/null || true
    elif [ "$VM_TINY" = "true" ] && [ -f "/run/user/$VM_UID/omarchy-cloud-headless" ] && [ ! -f "/run/user/$VM_UID/omarchy-tiny" ]; then
      runuser -u "$VM_USER" -- env XDG_RUNTIME_DIR="/run/user/$VM_UID" \
        systemctl --user restart omarchy-cloud-headless.service 2>/dev/null || true
    fi
  fi
elif [ "$VM_TINY" = "true" ] && [ -n "$USER_HOME" ]; then
  mkdir -p "$USER_HOME/.local/state/omarchy"
  : > "$USER_HOME/.local/state/omarchy/tiny"
  chown -R "$VM_USER:$VM_USER" "$USER_HOME/.local"
elif [ -n "$USER_HOME" ]; then
  rm -f "$USER_HOME/.local/state/omarchy/tiny"
fi

# 5. Passwordless login (default ON for Omamox instances; serial autologin on Cloud + greetd on Full/legacy)
SERIAL_DROPIN=/etc/systemd/system/serial-getty@ttyS0.service.d/autologin.conf
if [ "$VM_AUTOLOGIN" = "true" ]; then
  if [ "$IS_OMARCHY_CLOUD" != "true" ]; then
    if command -v omarchy-system-login >/dev/null 2>&1; then
      omarchy-system-login "$VM_USER" --autologin || true
    elif [ -d /etc/greetd ]; then
      cat > /etc/greetd/config.toml <<EOF
[terminal]
vt = 1

[initial_session]
command = "uwsm start hyprland-uwsm.desktop"
user = "$VM_USER"

[default_session]
command = "agreety --cmd 'uwsm start hyprland-uwsm.desktop'"
user = "greeter"
EOF
    fi
  fi
  # Also allow passwordless serial console login for omamox console / Web Terminal
  mkdir -p /etc/systemd/system/serial-getty@ttyS0.service.d
  NEW_DROPIN="[Service]
ExecStart=
ExecStart=-/sbin/agetty -o '-p -f -- \\u' --keep-baud 115200,57600,38400,9600 --autologin $VM_USER - \$TERM"
  if [ ! -f "$SERIAL_DROPIN" ] || [ "$(cat "$SERIAL_DROPIN" 2>/dev/null || true)" != "$NEW_DROPIN" ]; then
    printf '%s\n' "$NEW_DROPIN" > "$SERIAL_DROPIN"
    systemctl daemon-reload 2>/dev/null || true
  fi
else
  if [ "$IS_OMARCHY_CLOUD" != "true" ] && command -v omarchy-system-login >/dev/null 2>&1; then
    omarchy-system-login "$VM_USER" || true
  fi
  if [ -f "$SERIAL_DROPIN" ]; then
    rm -f "$SERIAL_DROPIN"
    systemctl daemon-reload 2>/dev/null || true
  fi
fi
`)

	if len(opts.Shares) > 0 {
		b.WriteString("\n# 6. Mount 9p shared host folders\n")
		for _, sh := range opts.Shares {
			mountPoint := "/mnt/" + sh.Tag
			qMount := shellSingleQuote(mountPoint)
			matchPrefix := sh.Tag + " " + mountPoint + " 9p"
			fstabEntry := matchPrefix + " trans=virtio,version=9p2000.L,nofail 0 0"
			b.WriteString(fmt.Sprintf("mkdir -p %s\n", qMount))
			b.WriteString(fmt.Sprintf("grep -qF %s /etc/fstab || printf '%%s\\n' %s >> /etc/fstab\n", shellSingleQuote(matchPrefix), shellSingleQuote(fstabEntry)))
			b.WriteString(fmt.Sprintf("mount %s 2>/dev/null || true\n", qMount))
		}
	}

	b.WriteString(`
# 7. Tailscale non-blocking retryable Tailnet enrollment (independent of /var/lib/omamox-instance-id)
if [ "$VM_TS_ENABLE" = "true" ] && [ -n "$VM_TS_AUTHKEY" ] && [ ! -f /var/lib/omamox-tailscale-joined ]; then
  mkdir -p /etc/omamox
  chmod 0700 /etc/omamox
  umask 077
  {
    printf 'VM_HOST=%q\n' "$VM_HOST"
    printf 'VM_USER=%q\n' "$VM_USER"
    printf 'VM_TS_AUTHKEY=%q\n' "$VM_TS_AUTHKEY"
    printf 'VM_TS_HOST=%q\n' "$VM_TS_HOST"
    printf 'VM_TS_SSH=%q\n' "$VM_TS_SSH"
    printf 'VM_TS_ACCEPT_ROUTES=%q\n' "$VM_TS_ACCEPT_ROUTES"
    printf 'VM_TS_TAGS=%q\n' "$VM_TS_TAGS"
  } > /etc/omamox/tailscale.env
  chmod 0600 /etc/omamox/tailscale.env
  if [ ! -x /usr/local/bin/omamox-tailscale-enroll ] || ! grep -q 'file:/etc/omamox/ts.key' /usr/local/bin/omamox-tailscale-enroll 2>/dev/null; then
    cat <<'OMAMOX_TS_EOF' > /usr/local/bin/omamox-tailscale-enroll
` + tailscaleEnrollHelperScript() + `OMAMOX_TS_EOF
    chmod 0755 /usr/local/bin/omamox-tailscale-enroll
  fi
  if systemctl list-unit-files omamox-tailscale.service >/dev/null 2>&1; then
    systemctl start --no-block omamox-tailscale.service 2>/dev/null || /usr/local/bin/omamox-tailscale-enroll >/var/log/omamox-tailscale.log 2>&1 </dev/null &
  else
    /usr/local/bin/omamox-tailscale-enroll >/var/log/omamox-tailscale.log 2>&1 </dev/null &
  fi
fi
`)
	if ciKind == "script" {
		b.WriteString(`
# 8. Custom user-init script (runs on first boot or forced re-provision; errors are logged without blocking readiness)
if [ "$FIRST_BOOT" = "true" ] || [ "$FORCE_PROVISION" = "1" ]; then
  USER_INIT_SRC=""
  if [ -f "$0" ] && [ -f "$(dirname "$0")/omamox-user-init.sh" ]; then
    USER_INIT_SRC="$(dirname "$0")/omamox-user-init.sh"
  elif [ -f /mnt/cidata/omamox-user-init.sh ]; then
    USER_INIT_SRC="/mnt/cidata/omamox-user-init.sh"
  fi
  if [ -n "$USER_INIT_SRC" ]; then
    install -m 0700 "$USER_INIT_SRC" /run/omamox-user-init.sh
  fi
`)
		if embedUserScript {
			b.WriteString(`  if [ ! -x /run/omamox-user-init.sh ]; then
    base64 -d <<'OMAMOX_USER_INIT_B64' > /run/omamox-user-init.sh
` + base64.StdEncoding.EncodeToString([]byte(ciNorm)) + `
OMAMOX_USER_INIT_B64
    chmod 0700 /run/omamox-user-init.sh
  fi
`)
		}
		b.WriteString(`  if [ -x /run/omamox-user-init.sh ]; then
    USER_INIT_RC=0
    /run/omamox-user-init.sh >>/var/log/omamox-user-init.log 2>&1 || USER_INIT_RC=$?
    rm -f /run/omamox-user-init.sh
    if [ "$USER_INIT_RC" -ne 0 ]; then
      printf 'omamox-user-init.sh exited with status %d\n' "$USER_INIT_RC" >>/var/log/omamox-user-init.log
    fi
  fi
fi
`)
	}
	b.WriteString(`
# Record provisioning marker, instance ID & seed hash, restart greetd if needed, and mark guest ready
`)
	b.WriteString("mkdir -p /var/lib\n")
	b.WriteString("if [ -n \"$SEED_HASH\" ]; then printf '%s\\n' \"$SEED_HASH\" > /var/lib/omamox-seed.sha256; fi\n")
	b.WriteString("if [ -n \"$VM_INSTANCE_ID\" ]; then printf '%s\\n' \"$VM_INSTANCE_ID\" > /var/lib/omamox-instance-id; fi\n")
	b.WriteString("if [ \"$FIRST_BOOT\" = \"true\" ]; then\n")
	b.WriteString("  touch /var/lib/omamox-provisioned\n")
	b.WriteString("  if [ \"$IS_OMARCHY_CLOUD\" != \"true\" ] && { [ \"$VM_AUTOLOGIN\" = \"true\" ] || [ \"$FORCE_PROVISION\" = \"1\" ]; }; then\n")
	b.WriteString("    systemctl restart --no-block greetd.service 2>/dev/null || true\n")
	b.WriteString("  fi\n")
	b.WriteString("fi\n")
	b.WriteString("touch /run/omamox-ready\n")
	return b.String()
}

func tailscaleEnrollHelperScript() string {
	return `#!/bin/bash
set -euo pipefail
mkdir -p /run/lock
exec 8>/run/lock/omamox-tailscale.lock
flock -n 8 || exit 0

[ ! -f /var/lib/omamox-tailscale-joined ] || exit 0
[ -f /etc/omamox/tailscale.env ] || exit 0

# shellcheck disable=SC1091
source /etc/omamox/tailscale.env
[ -n "${VM_TS_AUTHKEY:-}" ] || exit 0

if ! command -v tailscale >/dev/null 2>&1; then
  pacman -S --needed --noconfirm tailscale || true
fi
command -v tailscale >/dev/null 2>&1 || exit 1

systemctl enable tailscaled.service 2>/dev/null || true
systemctl is-active -q tailscaled.service 2>/dev/null || systemctl start --no-block tailscaled.service 2>/dev/null || true
for _ in $(seq 1 20); do
  [ -S /run/tailscale/tailscaled.sock ] && break
  sleep 0.5
done

VM_TS_HOST="${VM_TS_HOST:-$VM_HOST}"
umask 077
printf '%s\n' "$VM_TS_AUTHKEY" > /etc/omamox/ts.key
chmod 0600 /etc/omamox/ts.key
trap 'rm -f /etc/omamox/ts.key' EXIT

TS_ARGS=(--timeout=30s --auth-key=file:/etc/omamox/ts.key --hostname="$VM_TS_HOST" --operator="$VM_USER")
if [ "${VM_TS_ACCEPT_ROUTES:-true}" = "true" ]; then
  TS_ARGS+=(--accept-routes)
fi
if [ "${VM_TS_SSH:-false}" = "true" ]; then
  TS_ARGS+=(--ssh)
fi
if [ -n "${VM_TS_TAGS:-}" ]; then
  TS_ARGS+=(--advertise-tags="$VM_TS_TAGS")
fi

for delay in 5 10 15 20 30; do
  if tailscale up "${TS_ARGS[@]}"; then
    mkdir -p /var/lib
    touch /var/lib/omamox-tailscale-joined
    rm -f /etc/omamox/ts.key /etc/omamox/tailscale.env
    exit 0
  fi
  sleep "$delay"
done
exit 1
`
}

// BuildArgs constructs the QEMU command line tailored for fast-booting Omarchy instances.
func BuildArgs(vm *model.VM, paths VMPaths, isoPath string, caps Capabilities) []string {
	return BuildArgsWithBoot(vm, paths, BootOptions{
		ISOPath: isoPath,
	}, caps)
}

func effectiveArch(vm *model.VM, caps Capabilities) string {
	if vm != nil && strings.TrimSpace(vm.Arch) != "" {
		return normalizeArch(vm.Arch)
	}
	if strings.TrimSpace(caps.Arch) != "" {
		return normalizeArch(caps.Arch)
	}
	if strings.Contains(caps.QEMUBinary, "aarch64") {
		return "arm64"
	}
	return normalizeArch(runtime.GOARCH)
}

// BuildArgsWithBoot constructs the QEMU command line with optional direct-kernel fast boot flags.
func BuildArgsWithBoot(vm *model.VM, paths VMPaths, boot BootOptions, caps Capabilities) []string {
	arch := effectiveArch(vm, caps)
	isARM64 := arch == "arm64"

	machine := strings.TrimSpace(vm.MachineType)
	if machine == "" {
		if isARM64 {
			machine = "virt"
		} else {
			machine = "q35"
		}
	}
	if vm.SecureBoot && !isARM64 && !strings.Contains(machine, "smm=") {
		machine += ",smm=on"
	}
	rtcOpt := "base=utc,clock=host"
	if vm.Windows {
		rtcOpt = "base=localtime,clock=host"
	}
	args := []string{
		"-name", "omamox-" + vm.EffectiveRuntimeName(),
		"-no-user-config",
		"-machine", machine,
		"-smp", fmt.Sprintf("%d", max(vm.VCPUs, 1)),
		"-m", fmt.Sprintf("%dM", max(vm.MemoryMB, 512)),
		"-rtc", rtcOpt,
		"-device", "virtio-rng-pci",
		"-device", "virtio-balloon-pci",
	}

	cpuModel := "max"
	if caps.KVM {
		cpuModel = "host"
	}
	if vm.Windows && !isARM64 {
		cpuModel += ",hv_relaxed,hv_vapic,hv_spinlocks=0x1fff,hv_vpindex,hv_runtime,hv_synic,hv_stimer,hv_time,hv_vendor_id=omamox,kvm=off"
	}
	if caps.KVM {
		args = append(args, "-enable-kvm", "-cpu", cpuModel)
	} else {
		args = append(args, "-accel", "tcg", "-cpu", cpuModel)
	}

	// Enable QEMU seccomp sandboxing for isolated Linux VMs.
	if vm.IsolateNetwork && !vm.Windows {
		args = append(args, "-sandbox", "on,obsolete=deny,elevateprivileges=deny,spawn=deny,resourcecontrol=deny")
	}

	// UEFI firmware (OVMF / AAVMF) if requested and available.
	// Prefer qcow2 OVMF_VARS so QEMU live snapshots (savevm) succeed on UEFI VMs.
	ovmfCode := caps.OVMFCodePath
	if vm.SecureBoot && !isARM64 && caps.OVMFSecbootCodePath != "" {
		ovmfCode = caps.OVMFSecbootCodePath
	}
	if vm.UEFI && ovmfCode != "" {
		if vm.SecureBoot && !isARM64 {
			args = append(args, "-global", "driver=cfi.pflash01,property=secure,value=on")
		}
		varsFormat, varsPath := "", ""
		switch {
		case paths.OVMFVarsQCOW2 != "" && fileExists(paths.OVMFVarsQCOW2):
			varsFormat, varsPath = "qcow2", paths.OVMFVarsQCOW2
		case fileExists(paths.OVMFVars):
			varsFormat, varsPath = "raw", paths.OVMFVars
		}
		if varsPath != "" {
			args = append(args,
				"-drive", fmt.Sprintf("if=pflash,format=raw,readonly=on,file=%s", escapeQEMUOpt(ovmfCode)),
				"-drive", fmt.Sprintf("if=pflash,format=%s,file=%s", varsFormat, escapeQEMUOpt(varsPath)),
			)
		} else if isARM64 {
			args = append(args,
				"-drive", fmt.Sprintf("if=pflash,format=raw,readonly=on,file=%s", escapeQEMUOpt(ovmfCode)),
			)
		}
	}

	// Optional TPM 2.0 emulator via swtpm
	if vm.TPM && paths.TPMSock != "" {
		tpmDev := "tpm-tis,tpmdev=tpm0"
		if isARM64 {
			tpmDev = "tpm-tis-device,tpmdev=tpm0"
		}
		args = append(args,
			"-chardev", fmt.Sprintf("socket,id=chrtpm,path=%s", escapeQEMUOpt(paths.TPMSock)),
			"-tpmdev", "emulator,id=tpm0,chardev=chrtpm",
			"-device", tpmDev,
		)
	}

	// Primary virtio disk (qcow2 with writeback cache and explicit node-name=disk0 for live QMP snapshots)
	args = append(args,
		"-drive", fmt.Sprintf("if=none,id=drive0,node-name=%s,file=%s,format=qcow2,cache=writeback,discard=unmap,detect-zeroes=unmap", PrimaryDiskDeviceID, escapeQEMUOpt(paths.Disk)),
		"-device", "virtio-blk-pci,drive=drive0",
	)

	// Optional installer ISO vs fast disk boot
	if isARM64 {
		// ARM64 virt machine uses virtio-scsi for CD-ROM media and does not support x86 -boot order=dc.
		if boot.ISOPath != "" {
			args = append(args,
				"-device", "virtio-scsi-pci,id=scsi0",
				"-drive", fmt.Sprintf("if=none,id=cdrom0,media=cdrom,readonly=on,file=%s", escapeQEMUOpt(boot.ISOPath)),
				"-device", "scsi-cd,bus=scsi0.0,drive=cdrom0",
			)
		}
	} else if boot.ISOPath != "" {
		args = append(args, "-cdrom", boot.ISOPath)
		if vm.Image == "" {
			// Boot installer first when starting from a blank disk
			args = append(args, "-boot", "order=dc,menu=on")
		} else {
			args = append(args, "-boot", "menu=off,strict=on")
		}
	} else {
		args = append(args, "-boot", "menu=off,strict=on")
	}

	// Optional direct-kernel fast boot (bypasses UEFI/bootloader delay)
	if boot.KernelPath != "" {
		args = append(args, "-kernel", boot.KernelPath)
		if boot.InitrdPath != "" {
			args = append(args, "-initrd", boot.InitrdPath)
		}
		kargs := buildKernelArgs(boot.KernelArgs, vm.Mode == model.ModeTiny || (vm.Mode == "" && vm.TinyMode))
		if kargs != "" {
			args = append(args, "-append", kargs)
		}
	}

	// NoCloud seed ISO (or Windows Autounattend ISO).
	// On Linux VMs, attach as a removable virtio-scsi CD-ROM so QMP can eject it live
	// after first-boot provisioning completes. On Windows x86_64 VMs, attach as SATA ide-cd
	// so Windows Setup (WinPE) can read Autounattend.xml before VirtIO drivers load.
	if fileExists(paths.SeedISO) {
		if vm.Windows && !isARM64 {
			args = append(args,
				"-drive", fmt.Sprintf("if=none,id=omamox-seed,media=cdrom,format=raw,readonly=on,file=%s", escapeQEMUOpt(paths.SeedISO)),
				"-device", fmt.Sprintf("ide-cd,id=%s,drive=omamox-seed", SeedCDROMDeviceID),
			)
		} else {
			args = append(args,
				"-device", "virtio-scsi-pci,id=omamox-seed-scsi",
				"-drive", fmt.Sprintf("if=none,id=omamox-seed,media=cdrom,format=raw,readonly=on,file=%s", escapeQEMUOpt(paths.SeedISO)),
				"-device", fmt.Sprintf("scsi-cd,id=%s,bus=omamox-seed-scsi.0,drive=omamox-seed", SeedCDROMDeviceID),
			)
		}
	}

	// Optional VirtIO Windows drivers ISO attached as a second read-only CD-ROM
	if boot.VirtIOWinISOPath != "" {
		if isARM64 {
			if boot.ISOPath == "" {
				args = append(args, "-device", "virtio-scsi-pci,id=scsi0")
			}
			args = append(args,
				"-drive", fmt.Sprintf("if=none,id=virtio-win,media=cdrom,readonly=on,file=%s", escapeQEMUOpt(boot.VirtIOWinISOPath)),
				"-device", "scsi-cd,bus=scsi0.0,drive=virtio-win",
			)
		} else {
			args = append(args,
				"-drive", fmt.Sprintf("if=none,id=virtio-win,media=cdrom,readonly=on,file=%s", escapeQEMUOpt(boot.VirtIOWinISOPath)),
				"-device", "ide-cd,drive=virtio-win",
			)
		}
	}

	// Display: pure headless (-vga none, zero display module deps) vs Wayland/VNC display
	if vm.Headless {
		args = append(args,
			"-vga", "none",
			"-display", "none",
		)
	} else {
		switch {
		case vm.GPUAccel:
			args = append(args,
				"-vga", "none",
				"-device", "virtio-gpu-gl-pci",
				"-display", "egl-headless",
			)
		case isARM64:
			args = append(args,
				"-device", "bochs-display",
				"-display", "none",
			)
		default:
			args = append(args,
				"-vga", "std",
				"-display", "none",
			)
		}
		args = append(args,
			"-vnc", fmt.Sprintf("unix:%s", paths.VNCSock),
			// Absolute USB pointer prevents cursor drift in browser VNC
			"-device", "qemu-xhci",
			"-device", "usb-tablet",
			"-device", "usb-kbd",
		)
	}

	// Networking (attach per-VM unique locally administered MAC when set)
	nicDev := "virtio-net-pci,netdev=net0"
	if mac := strings.TrimSpace(vm.MACAddress); mac != "" {
		nicDev += ",mac=" + mac
	}
	if vm.NetworkMode == "bridge" && vm.BridgeName != "" {
		args = append(args,
			"-netdev", fmt.Sprintf("bridge,id=net0,br=%s", vm.BridgeName),
			"-device", nicDev,
		)
	} else {
		netdev := "user,id=net0"
		if vm.SSHPort > 0 && !vm.PureTailscaleSSH && !vm.NoSSHForward && !vm.IsolateNetwork {
			netdev += fmt.Sprintf(",hostfwd=tcp:127.0.0.1:%d-:22", vm.SSHPort)
		}
		if !vm.IsolateNetwork {
			for _, pf := range vm.PortForwards {
				proto := pf.Protocol
				if proto == "" {
					proto = "tcp"
				}
				hostIP := pf.HostIP
				if hostIP == "" {
					hostIP = "127.0.0.1"
				}
				if pf.HostPort > 0 && pf.GuestPort > 0 {
					netdev += fmt.Sprintf(",hostfwd=%s:%s:%d-:%d", proto, hostIP, pf.HostPort, pf.GuestPort)
				}
			}
		}
		args = append(args,
			"-netdev", netdev,
			"-device", nicDev,
		)
	}

	// Optional 9p shared host folders
	for _, sh := range vm.Shares {
		if sh.Tag == "" || sh.HostPath == "" {
			continue
		}
		opt := fmt.Sprintf("local,path=%s,mount_tag=%s,security_model=mapped-xattr", escapeQEMUOpt(sh.HostPath), escapeQEMUOpt(sh.Tag))
		if sh.ReadOnly {
			opt += ",readonly=on"
		}
		args = append(args, "-virtfs", opt)
	}

	// Optional VFIO PCI device passthrough (e.g. dedicated GPU + HDMI audio)
	for _, bdf := range vm.PCIDevices {
		args = append(args, "-device", "vfio-pci,host="+bdf)
	}

	// Optional Looking Glass IVSHMEM shared framebuffer
	if vm.LookingGlassMB > 0 {
		shmPath := LookingGlassSHMPath(vm.EffectiveRuntimeName())
		args = append(args,
			"-object", fmt.Sprintf("memory-backend-file,id=ivshmem,share=on,mem-path=%s,size=%dM", escapeQEMUOpt(shmPath), vm.LookingGlassMB),
			"-device", "ivshmem-plain,memdev=ivshmem,bus=pcie.0",
		)
	}

	// Control, serial console, and guest agent sockets
	args = append(args,
		"-qmp", fmt.Sprintf("unix:%s,server=on,wait=off", paths.QMPSock),
		"-chardev", fmt.Sprintf("socket,id=serial0,path=%s,server=on,wait=off", paths.SerialSock),
		"-serial", "chardev:serial0",
		"-device", "virtio-serial-pci",
		"-chardev", fmt.Sprintf("socket,id=qga0,path=%s,server=on,wait=off", paths.QGASock),
		"-device", "virtserialport,chardev=qga0,name=org.qemu.guest_agent.0",
		"-pidfile", paths.PIDFile,
	)

	return args
}

func buildKernelArgs(base string, tiny bool) string {
	fields := strings.Fields(base)
	has := func(tok string) bool {
		for _, f := range fields {
			if f == tok {
				return true
			}
		}
		return false
	}
	if tiny && !has("omarchy.tiny") {
		fields = append(fields, "omarchy.tiny")
	}
	if !has("quiet") {
		fields = append(fields, "quiet")
	}
	return strings.Join(fields, " ")
}

// EnsureOVMFVars provisions per-VM OVMF_VARS.qcow2 (converting and caching the template once in
// cacheDir, then cloning via FICLONE reflink CopyFile) so UEFI VMs boot fast and support live savevm.
func EnsureOVMFVars(paths VMPaths, caps Capabilities, cacheDir string) error {
	if caps.OVMFVarsPath == "" || fileExists(paths.OVMFVarsQCOW2) || fileExists(paths.OVMFVars) {
		return nil
	}

	if caps.QEMUImgBinary != "" && paths.OVMFVarsQCOW2 != "" {
		if cacheDir != "" {
			cacheName := "OVMF_VARS.qcow2"
			lowerBase := strings.ToLower(filepath.Base(caps.OVMFVarsPath))
			if strings.Contains(lowerBase, "ms") || strings.Contains(lowerBase, "secboot") {
				cacheName = "OVMF_VARS.secboot.qcow2"
			}
			cached := filepath.Join(cacheDir, cacheName)
			ovmfCacheMu.Lock()
			if !fileExists(cached) {
				if err := os.MkdirAll(cacheDir, 0o755); err == nil {
					tmp := filepath.Join(cacheDir, fmt.Sprintf(".%s.%d.tmp", cacheName, time.Now().UnixNano()))
					if err := ConvertRawToQCOW2(caps.OVMFVarsPath, tmp); err == nil {
						if err := os.Rename(tmp, cached); err != nil {
							_ = os.Remove(tmp)
						}
					} else {
						_ = os.Remove(tmp)
					}
				}
			}
			haveCached := fileExists(cached)
			ovmfCacheMu.Unlock()

			if haveCached {
				if err := CopyFile(cached, paths.OVMFVarsQCOW2); err == nil {
					return nil
				}
			}
		}
		if err := ConvertRawToQCOW2(caps.OVMFVarsPath, paths.OVMFVarsQCOW2); err == nil {
			return nil
		}
	}

	if err := CopyFile(caps.OVMFVarsPath, paths.OVMFVars); err != nil {
		return fmt.Errorf("copy OVMF_VARS: %w", err)
	}
	return nil
}

// Launch starts a QEMU process detached from the daemon process group so VMs survive daemon restarts.
func Launch(vm *model.VM, paths VMPaths, isoPath string, caps Capabilities) (int, error) {
	return LaunchWithBoot(vm, paths, BootOptions{
		ISOPath: isoPath,
	}, caps)
}

// LaunchWithBoot starts a detached QEMU process with optional fast-boot and OVMF cache settings.
func LaunchWithBoot(vm *model.VM, paths VMPaths, boot BootOptions, caps Capabilities) (int, error) {
	arch := effectiveArch(vm, caps)
	if caps.QEMUBinary == "" {
		_, pkg := efiFirmwareForArch(arch)
		return 0, fmt.Errorf("%s not found (install with: sudo pacman -S qemu-full %s)", qemuBinaryNameForArch(arch), pkg)
	}
	if !vm.Headless && !vm.GPUAccel && caps.VirtioVGAError != "" {
		return 0, fmt.Errorf("display device unavailable for non-headless VM %q: %s (install: %s)", vm.Name, caps.VirtioVGAError, virtioVGAFixHint(arch))
	}
	if err := os.MkdirAll(paths.RunDir, 0o700); err != nil {
		return 0, err
	}
	if err := os.MkdirAll(paths.DataDir, 0o700); err != nil {
		return 0, err
	}

	if vm.UEFI {
		codePath := caps.OVMFCodePath
		varsPath := caps.OVMFVarsPath
		if vm.SecureBoot && arch != "arm64" {
			if caps.OVMFSecbootCodePath == "" || caps.OVMFSecbootVarsPath == "" {
				return 0, fmt.Errorf("Secure Boot requested for VM %q but OVMF secboot firmware was not found (install with: sudo pacman -S edk2-ovmf)", vm.Name)
			}
			codePath = caps.OVMFSecbootCodePath
			varsPath = caps.OVMFSecbootVarsPath
		}
		if codePath == "" || (arch != "arm64" && varsPath == "") {
			name, pkg := efiFirmwareForArch(arch)
			return 0, fmt.Errorf("%s was not found for VM %q (install %s)", name, vm.Name, pkg)
		}
		if varsPath != "" {
			ovmfCaps := caps
			ovmfCaps.OVMFVarsPath = varsPath
			if err := EnsureOVMFVars(paths, ovmfCaps, boot.CacheDir); err != nil {
				return 0, err
			}
			if !fileExists(paths.OVMFVarsQCOW2) && !fileExists(paths.OVMFVars) {
				return 0, fmt.Errorf("UEFI OVMF_VARS file missing for VM %q", vm.Name)
			}
		}
	}

	// Verify all passthrough PCI devices are bound to vfio-pci before starting helpers or QEMU.
	for _, bdf := range vm.PCIDevices {
		if err := CheckVFIOBound(bdf); err != nil {
			return 0, fmt.Errorf("vfio check for VM %q: %w", vm.Name, err)
		}
	}

	// Clean stale runtime sockets
	for _, s := range []string{paths.QMPSock, paths.VNCSock, paths.SerialSock, paths.QGASock, paths.PIDFile} {
		_ = os.Remove(s)
	}

	startedTPM := false
	createdSHM := false
	cleanupHelpers := func() {
		if startedTPM {
			StopTPM(paths)
		}
		if createdSHM {
			CleanupLookingGlassSHM(vm.EffectiveRuntimeName())
		}
	}

	if vm.TPM {
		if err := StartTPM(paths); err != nil {
			return 0, fmt.Errorf("TPM requested for VM %q: %w", vm.Name, err)
		}
		startedTPM = true
	}

	if vm.LookingGlassMB > 0 {
		if _, err := EnsureLookingGlassSHM(vm.EffectiveRuntimeName(), vm.LookingGlassMB); err != nil {
			cleanupHelpers()
			return 0, err
		}
		createdSHM = true
	}

	logFile, err := os.OpenFile(paths.LogFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		cleanupHelpers()
		return 0, err
	}
	defer logFile.Close()

	args := BuildArgsWithBoot(vm, paths, boot, caps)
	if vm.IsolateNetwork {
		return launchHardenedIsolatedVM(vm, paths, boot, caps, args, logFile, cleanupHelpers)
	}

	fmt.Fprintf(logFile, "\n=== omamox launch %s ===\n%s %s\n", time.Now().Format(time.RFC3339), caps.QEMUBinary, strings.Join(args, " "))

	cmd := exec.Command(caps.QEMUBinary, args...)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setsid: true, // Detach so VM survives omamox daemon restarts
	}
	if err := cmd.Start(); err != nil {
		cleanupHelpers()
		return 0, fmt.Errorf("start qemu: %w", err)
	}

	// Reap zombie asynchronously if daemon stays alive
	go func() { _ = cmd.Wait() }()

	// Fast progressive QMP readiness backoff (10ms -> 20ms -> 30ms -> 50ms cap)
	deadline := time.Now().Add(4 * time.Second)
	backoff := 10 * time.Millisecond
	for time.Now().Before(deadline) {
		if !ProcessAlive(cmd.Process.Pid) {
			cleanupHelpers()
			tail := TailFile(paths.LogFile, 12)
			return 0, fmt.Errorf("qemu exited immediately:\n%s", tail)
		}
		if c, err := DialQMP(paths.QMPSock, 200*time.Millisecond); err == nil {
			c.Close()
			if pid := ReadPIDFile(paths.PIDFile); pid > 0 {
				return pid, nil
			}
			return cmd.Process.Pid, nil
		}
		time.Sleep(backoff)
		backoff = min(backoff+10*time.Millisecond, 50*time.Millisecond)
	}

	if !ProcessAlive(cmd.Process.Pid) {
		cleanupHelpers()
		tail := TailFile(paths.LogFile, 12)
		return 0, fmt.Errorf("qemu exited during startup:\n%s", tail)
	}
	pid := ReadPIDFile(paths.PIDFile)
	if pid <= 0 {
		pid = cmd.Process.Pid
	}
	return pid, fmt.Errorf("%w (pid=%d); check %s", ErrQMPTimeout, pid, paths.LogFile)
}

func launchHardenedIsolatedVM(vm *model.VM, paths VMPaths, boot BootOptions, caps Capabilities, qemuArgs []string, logFile *os.File, cleanupHelpers func()) (int, error) {
	systemdRunBin, err := exec.LookPath("systemd-run")
	if err != nil {
		cleanupHelpers()
		return 0, fmt.Errorf("isolate_network requested for VM %q but systemd-run was not found in PATH", vm.Name)
	}
	if os.Geteuid() != 0 {
		cleanupHelpers()
		return 0, fmt.Errorf("isolate_network requested for VM %q: systemd BPF IPAddressDeny requires running omamoxd as root (system systemd manager)", vm.Name)
	}

	runtimeName := vm.EffectiveRuntimeName()
	vmUser, uid, gid, err := EnsureIsolatedVMUser(runtimeName)
	if err != nil {
		cleanupHelpers()
		return 0, fmt.Errorf("isolate_network user setup for VM %q: %w", vm.Name, err)
	}

	var extraRO []string
	for _, p := range []string{boot.ISOPath, boot.VirtIOWinISOPath, boot.KernelPath, boot.InitrdPath} {
		if p = strings.TrimSpace(p); p != "" {
			extraRO = append(extraRO, p)
		}
	}
	if err := PrepareIsolatedVMPaths(paths, uid, gid, boot.ImagesDir, extraRO...); err != nil {
		cleanupHelpers()
		return 0, fmt.Errorf("isolate_network path permissions for VM %q: %w", vm.Name, err)
	}

	unitName := IsolatedVMUnitName(runtimeName)
	if sc, scErr := exec.LookPath("systemctl"); scErr == nil {
		_ = exec.Command(sc, "reset-failed", unitName).Run()
	}

	opts := IsolatedLaunchOptions{
		IsRoot:        true,
		UnitName:      unitName,
		User:          vmUser,
		Group:         vmUser,
		Slice:         DefaultIsolatedSlice,
		MemoryMaxMB:   max(vm.MemoryMB, 512) + DefaultIsolatedMemOverheadMB,
		TasksMax:      DefaultIsolatedTasksMax,
		DataDir:       paths.DataDir,
		RunDir:        paths.RunDir,
		ImagesDir:     boot.ImagesDir,
		KeysDir:       boot.KeysDir,
		DaemonSock:    boot.DaemonSock,
		LogFile:       paths.LogFile,
		ReadOnlyPaths: extraRO,
	}
	_, isoArgs, isoErr := BuildHardenedIsolatedLaunchCommand(vm, caps.QEMUBinary, qemuArgs, CollectHostNonLoopbackIPs(), opts)
	if isoErr != nil {
		cleanupHelpers()
		return 0, fmt.Errorf("isolate_network requested for VM %q: %w", vm.Name, isoErr)
	}

	fmt.Fprintf(logFile, "\n=== omamox launch %s ===\n%s %s\n", time.Now().Format(time.RFC3339), systemdRunBin, strings.Join(isoArgs, " "))
	_ = logFile.Sync()

	out, err := exec.Command(systemdRunBin, isoArgs...).CombinedOutput()
	if err != nil {
		cleanupHelpers()
		detail := strings.TrimSpace(string(out))
		if detail == "" {
			detail = TailFile(paths.LogFile, 12)
		}
		return 0, fmt.Errorf("start isolated qemu unit %s: %w\n%s", unitName, err, detail)
	}

	// Poll QMP readiness; systemd-run starts the transient service under PID 1 directly.
	deadline := time.Now().Add(6 * time.Second)
	backoff := 10 * time.Millisecond
	scBin, _ := exec.LookPath("systemctl")
	for time.Now().Before(deadline) {
		if c, err := DialQMP(paths.QMPSock, 200*time.Millisecond); err == nil {
			c.Close()
			if pid := ReadPIDFile(paths.PIDFile); pid > 0 {
				return pid, nil
			}
			if pid := systemdUnitMainPID(scBin, unitName); pid > 0 {
				return pid, nil
			}
		}
		if scBin != "" && !systemdUnitAlive(scBin, unitName) {
			cleanupHelpers()
			tail := TailFile(paths.LogFile, 12)
			return 0, fmt.Errorf("qemu exited immediately:\n%s", tail)
		}
		time.Sleep(backoff)
		backoff = min(backoff+10*time.Millisecond, 50*time.Millisecond)
	}

	pid := ReadPIDFile(paths.PIDFile)
	if pid <= 0 && scBin != "" {
		pid = systemdUnitMainPID(scBin, unitName)
	}
	if pid <= 0 || !ProcessAlive(pid) {
		cleanupHelpers()
		tail := TailFile(paths.LogFile, 12)
		return 0, fmt.Errorf("qemu exited during startup:\n%s", tail)
	}
	return pid, fmt.Errorf("%w (pid=%d); check %s", ErrQMPTimeout, pid, paths.LogFile)
}

func systemdUnitMainPID(scBin, unitName string) int {
	if scBin == "" || unitName == "" {
		return 0
	}
	out, err := exec.Command(scBin, "show", "-p", "MainPID", "--value", unitName).Output()
	if err != nil {
		return 0
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(out)))
	return pid
}

func systemdUnitAlive(scBin, unitName string) bool {
	if scBin == "" || unitName == "" {
		return true
	}
	out, err := exec.Command(scBin, "show", "-p", "ActiveState", "--value", unitName).Output()
	if err != nil {
		return false
	}
	st := strings.TrimSpace(string(out))
	return st == "active" || st == "activating" || st == "reloading"
}

func hostIPToCIDR(ip net.IP) string {
	if ip == nil || ip.IsLoopback() || ip.IsUnspecified() || ip.IsMulticast() {
		return ""
	}
	if ip4 := ip.To4(); ip4 != nil {
		return ip4.String() + "/32"
	}
	return ip.String() + "/128"
}

func hostIPNetToCIDR(ip net.IP, mask net.IPMask) string {
	if ip == nil || ip.IsLoopback() || ip.IsUnspecified() || ip.IsMulticast() {
		return ""
	}
	if len(mask) == 0 {
		return hostIPToCIDR(ip)
	}
	if ip4 := ip.To4(); ip4 != nil {
		if len(mask) == net.IPv6len {
			mask = mask[12:16]
		}
		ones, bits := mask.Size()
		if bits != 32 || ones == 0 {
			return hostIPToCIDR(ip4)
		}
		return (&net.IPNet{IP: ip4.Mask(mask), Mask: mask}).String()
	}
	ones, bits := mask.Size()
	if bits != 128 || ones == 0 {
		return hostIPToCIDR(ip)
	}
	return (&net.IPNet{IP: ip.Mask(mask), Mask: mask}).String()
}

// CollectHostNonLoopbackIPs returns sorted on-link host interface subnet CIDRs,
// skipping loopback, unspecified, and multicast addresses.
func CollectHostNonLoopbackIPs() []string {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil
	}
	seen := make(map[string]struct{})
	var out []string
	for _, a := range addrs {
		var cidr string
		switch v := a.(type) {
		case *net.IPNet:
			cidr = hostIPNetToCIDR(v.IP, v.Mask)
		case *net.IPAddr:
			cidr = hostIPToCIDR(v.IP)
		}
		if cidr == "" {
			continue
		}
		if _, ok := seen[cidr]; !ok {
			seen[cidr] = struct{}{}
			out = append(out, cidr)
		}
	}
	sort.Strings(out)
	return out
}

// ProcessAlive checks whether a PID is currently running.
func ProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	return proc.Signal(syscall.Signal(0)) == nil
}

// VMProcessAlive checks whether pid is running AND actually belongs to the QEMU
// process for vmName (defending against PID reuse after daemon restart or crash).
func VMProcessAlive(pid int, vmName string) bool {
	if !ProcessAlive(pid) {
		return false
	}
	cmdline, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil {
		return false
	}
	args := strings.Split(string(cmdline), "\x00")
	hasQEMU := false
	hasName := false
	wantName := "omamox-" + vmName
	for _, a := range args {
		if strings.Contains(a, "qemu-system") {
			hasQEMU = true
		}
		if a == wantName {
			hasName = true
		}
	}
	return hasQEMU && hasName
}

// ReadPIDFile reads an integer PID from QEMU's pidfile, returning 0 on error.
func ReadPIDFile(path string) int {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid <= 0 {
		return 0
	}
	return pid
}

// CopyFile copies src to dst atomically, attempting an O(1) Btrfs/XFS FICLONE
// reflink first before transparently falling back to io.Copy.
func CopyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	out, err := os.CreateTemp(filepath.Dir(dst), "."+filepath.Base(dst)+".tmp-*")
	if err != nil {
		return err
	}
	tmp := out.Name()
	renamed := false
	defer func() {
		if !renamed {
			_ = os.Remove(tmp)
		}
	}()

	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, out.Fd(), ioctlFICLONE, in.Fd())
	if errno != 0 {
		if _, err := io.Copy(out, in); err != nil {
			out.Close()
			return err
		}
	}
	if err := out.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		return err
	}
	renamed = true
	return nil
}

const maxTailReadBytes = 256 * 1024

// TailFile returns up to the last n lines of a text file, seeking from EOF
// (bounded to the last 256 KiB) so arbitrarily large logs cannot exhaust memory.
func TailFile(path string, n int) string {
	if n <= 0 {
		return ""
	}
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()

	st, err := f.Stat()
	if err != nil || st.Size() == 0 {
		return ""
	}
	size := st.Size()
	offset := int64(0)
	if size > maxTailReadBytes {
		offset = size - maxTailReadBytes
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return ""
	}
	b, err := io.ReadAll(io.LimitReader(f, maxTailReadBytes))
	if err != nil {
		return ""
	}
	text := string(b)
	if offset > 0 {
		// Drop the potentially truncated first partial line
		if idx := strings.IndexByte(text, '\n'); idx >= 0 {
			text = text[idx+1:]
		}
	}
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// GoldenImagePrepScript returns a copy-paste snippet to run once inside a freshly
// installed Omarchy VM before sealing it as a golden Omamox Tiny template.
func GoldenImagePrepScript() string {
	return `#!/bin/bash
# Run once inside an Omarchy VM before sealing it with: omamox image seal <vm> base
set -euo pipefail

sudo pacman -S --needed --noconfirm qemu-guest-agent openssh tailscale

cat <<'EOF' | sudo tee /usr/local/bin/omamox-firstboot >/dev/null
#!/bin/bash
set -euo pipefail
mkdir -p /mnt/cidata
if mount -o ro LABEL=CIDATA /mnt/cidata 2>/dev/null; then
  trap 'umount /mnt/cidata 2>/dev/null || true' EXIT
  if [ -f /mnt/cidata/omamox-provision.sh ]; then
    bash /mnt/cidata/omamox-provision.sh
  fi
fi
EOF
sudo chmod +x /usr/local/bin/omamox-firstboot

cat <<'EOF' | sudo tee /usr/local/bin/omamox-tailscale-enroll >/dev/null
` + tailscaleEnrollHelperScript() + `EOF
sudo chmod +x /usr/local/bin/omamox-tailscale-enroll

cat <<'EOF' | sudo tee /etc/systemd/system/omamox-firstboot.service >/dev/null
[Unit]
Description=Omamox NoCloud Provisioning
After=local-fs.target
Before=greetd.service sshd.service

[Service]
Type=oneshot
TimeoutStartSec=90
ExecStart=/usr/local/bin/omamox-firstboot

[Install]
WantedBy=multi-user.target
EOF

cat <<'EOF' | sudo tee /etc/systemd/system/omamox-tailscale.service >/dev/null
[Unit]
Description=Omamox Tailscale Enrollment
After=network-online.target omamox-firstboot.service
Wants=network-online.target

[Service]
Type=oneshot
TimeoutStartSec=240
ExecStart=/usr/local/bin/omamox-tailscale-enroll

[Install]
WantedBy=multi-user.target
EOF

sudo systemctl daemon-reload
sudo systemctl enable omamox-firstboot.service omamox-tailscale.service qemu-guest-agent.service sshd.service

# Fast-boot optimizations (2-3x faster cold boots & standby pool refills)
sudo systemctl mask NetworkManager-wait-online.service systemd-networkd-wait-online.service 2>/dev/null || true

if [ -f /boot/limine.conf ]; then
  sudo sed -i -E 's/^[[:space:]]*timeout:.*/timeout: 0/' /boot/limine.conf || true
fi
if [ -f /boot/loader/loader.conf ]; then
  if grep -qE '^[[:space:]]*timeout[[:space:]]' /boot/loader/loader.conf; then
    sudo sed -i -E 's/^[[:space:]]*timeout[[:space:]]+.*/timeout 0/' /boot/loader/loader.conf || true
  else
    echo 'timeout 0' | sudo tee -a /boot/loader/loader.conf >/dev/null
  fi
fi

if command -v lz4 >/dev/null 2>&1 && command -v mkinitcpio >/dev/null 2>&1; then
  sudo mkdir -p /etc/mkinitcpio.conf.d
  echo 'COMPRESSION="lz4"' | sudo tee /etc/mkinitcpio.conf.d/99-omamox-fastboot.conf >/dev/null
  sudo mkinitcpio -P || true
fi

# Reset instance identity and Tailscale state so every clone & warm standby starts clean
sudo systemctl stop tailscaled.service 2>/dev/null || true
sudo rm -f /var/lib/tailscale/tailscaled.state /var/lib/omamox-provisioned /var/lib/omamox-seed.sha256 /var/lib/omamox-tailscale-joined /var/lib/omamox-instance-id /etc/omamox/tailscale.env /etc/ssh/ssh_host_*
sudo truncate -s 0 /etc/machine-id
echo "Ready! Power off this VM, then run: omamox image seal <vm-name> base"
`
}
