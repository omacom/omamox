package qemu

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"omamox/internal/model"
)

// DiskInfo represents key fields from `qemu-img info --output=json`.
type DiskInfo struct {
	Format      string `json:"format"`
	VirtualSize int64  `json:"virtual-size"`
	ActualSize  int64  `json:"actual-size"`
	BackingFile string `json:"backing-filename"`
	Snapshots   []struct {
		ID           string `json:"id"`
		Name         string `json:"name"`
		VMStateSize  int64  `json:"vm-state-size"`
		DateSec      int64  `json:"date-sec"`
		DateNSec     int64  `json:"date-nsec"`
	} `json:"snapshots"`
}

func runQemuImg(args ...string) ([]byte, error) {
	bin, err := exec.LookPath("qemu-img")
	if err != nil {
		return nil, fmt.Errorf("qemu-img not installed (install with: sudo pacman -S qemu-full)")
	}
	var stdout, stderr bytes.Buffer
	cmd := exec.Command(bin, args...)
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		detail := strings.TrimSpace(stderr.String())
		if detail == "" {
			detail = strings.TrimSpace(stdout.String())
		}
		return stdout.Bytes(), fmt.Errorf("qemu-img %s failed: %v: %s", strings.Join(args, " "), err, detail)
	}
	return stdout.Bytes(), nil
}

// InspectDisk runs `qemu-img info --output=json` on path.
func InspectDisk(path string) (*DiskInfo, error) {
	out, err := runQemuImg("info", "--output=json", "--force-share", path)
	if err != nil {
		return nil, err
	}
	var info DiskInfo
	if err := json.Unmarshal(out, &info); err != nil {
		return nil, err
	}
	return &info, nil
}

// CreateBlankDisk creates a new sparse qcow2 disk of sizeGB gigabytes.
func CreateBlankDisk(destPath string, sizeGB int) error {
	_, err := runQemuImg("create", "-f", "qcow2", destPath, fmt.Sprintf("%dG", sizeGB))
	return err
}

// CreateOverlayDisk creates an instant copy-on-write qcow2 overlay backed by basePath.
func CreateOverlayDisk(destPath, basePath, baseFormat string, sizeGB int) error {
	if baseFormat == "" {
		baseFormat = "qcow2"
	}
	args := []string{"create", "-f", "qcow2", "-b", basePath, "-F", baseFormat, destPath}
	if sizeGB > 0 {
		args = append(args, fmt.Sprintf("%dG", sizeGB))
	}
	_, err := runQemuImg(args...)
	return err
}

// ResizeDisk grows a qcow2 disk to sizeGB gigabytes.
func ResizeDisk(diskPath string, sizeGB int) error {
	_, err := runQemuImg("resize", diskPath, fmt.Sprintf("%dG", sizeGB))
	return err
}

// ConvertToBase flattens a VM disk (including any backing chain) into a standalone compressed qcow2 template.
func ConvertToBase(srcPath, destPath string) error {
	_, err := runQemuImg("convert", "-O", "qcow2", "-c", srcPath, destPath)
	return err
}

// ConvertRawToQCOW2 converts a raw image (such as OVMF_VARS.fd) into qcow2 so live snapshots (savevm) work on UEFI VMs.
func ConvertRawToQCOW2(srcPath, destPath string) error {
	_, err := runQemuImg("convert", "-f", "raw", "-O", "qcow2", srcPath, destPath)
	return err
}

// ConvertSnapshot extracts a named internal qcow2 snapshot from srcPath into a standalone
// qcow2 image at destPath (mode 0600) for snapshot branching / cloning.
func ConvertSnapshot(srcPath, snapName, destPath string) error {
	snapName = strings.TrimSpace(snapName)
	if snapName == "" {
		return fmt.Errorf("snapshot name is required")
	}
	if strings.ContainsAny(snapName, ",\x00\n\r") {
		return fmt.Errorf("invalid snapshot name %q", snapName)
	}
	if _, err := runQemuImg("convert", "-f", "qcow2", "-O", "qcow2", "-l", "snapshot.name="+snapName, srcPath, destPath); err != nil {
		return err
	}
	if err := os.Chmod(destPath, 0o600); err != nil {
		return fmt.Errorf("chmod %s: %w", destPath, err)
	}
	return nil
}

// ListDiskSnapshots reads snapshots from a qcow2 image (works both offline and with --force-share while running).
func ListDiskSnapshots(diskPath string) ([]model.Snapshot, error) {
	if _, err := os.Stat(diskPath); err != nil {
		return nil, nil
	}
	info, err := InspectDisk(diskPath)
	if err != nil {
		return nil, err
	}
	return snapshotsFromDiskInfo(info), nil
}

// VMSnapshotDisks returns all existing qcow2 images that participate in snapshots
// for a VM (always disk.qcow2 when present, plus OVMF_VARS.qcow2 when present).
func VMSnapshotDisks(paths VMPaths) []string {
	var disks []string
	if paths.Disk != "" && fileExists(paths.Disk) {
		disks = append(disks, paths.Disk)
	}
	if paths.OVMFVarsQCOW2 != "" && fileExists(paths.OVMFVarsQCOW2) {
		disks = append(disks, paths.OVMFVarsQCOW2)
	}
	return disks
}

// ListVMSnapshots lists snapshots for a VM, merging any live VM RAM state
// metadata stored in OVMF_VARS.qcow2 (where QEMU's savevm often stores RAM state
// for UEFI VMs).
func ListVMSnapshots(paths VMPaths) ([]model.Snapshot, error) {
	snaps, err := ListDiskSnapshots(paths.Disk)
	if err != nil {
		return nil, err
	}
	if len(snaps) == 0 || paths.OVMFVarsQCOW2 == "" {
		return snaps, nil
	}
	if _, err := os.Stat(paths.OVMFVarsQCOW2); err == nil {
		if varsSnaps, err := ListDiskSnapshots(paths.OVMFVarsQCOW2); err == nil && len(varsSnaps) > 0 {
			snaps = MergeSnapshotMetadata(snaps, varsSnaps)
		}
	}
	return snaps, nil
}

// MergeSnapshotMetadata merges non-zero VM RAM state metadata (HasRAM and VMSize)
// from secondary qcow2 images (such as UEFI OVMF_VARS.qcow2) into primary disk
// snapshots for matching snapshot names without mutating the input slices.
func MergeSnapshotMetadata(primary, secondary []model.Snapshot) []model.Snapshot {
	if len(primary) == 0 {
		return nil
	}
	out := append([]model.Snapshot(nil), primary...)
	if len(secondary) == 0 {
		return out
	}

	byName := make(map[string]model.Snapshot, len(secondary))
	for _, s := range secondary {
		if s.HasRAM || (s.VMSize != "" && s.VMSize != "0 B") {
			if existing, ok := byName[s.Name]; !ok || (!existing.HasRAM && s.HasRAM) {
				byName[s.Name] = s
			}
		}
	}
	if len(byName) == 0 {
		return out
	}

	for i := range out {
		if sec, ok := byName[out[i].Name]; ok {
			if !out[i].HasRAM {
				out[i].HasRAM = true
				if sec.VMSize != "" && sec.VMSize != "0 B" {
					out[i].VMSize = sec.VMSize
				}
			} else if (out[i].VMSize == "" || out[i].VMSize == "0 B") && sec.VMSize != "" && sec.VMSize != "0 B" {
				out[i].VMSize = sec.VMSize
			}
			if out[i].CreatedAt.IsZero() && !sec.CreatedAt.IsZero() {
				out[i].CreatedAt = sec.CreatedAt
			}
		}
	}
	return out
}

func snapshotsFromDiskInfo(info *DiskInfo) []model.Snapshot {
	snaps := make([]model.Snapshot, 0, len(info.Snapshots))
	for _, s := range info.Snapshots {
		snaps = append(snaps, model.Snapshot{
			Name:      s.Name,
			ID:        s.ID,
			VMSize:    formatBytesShort(s.VMStateSize),
			HasRAM:    s.VMStateSize > 0,
			CreatedAt: time.Unix(s.DateSec, s.DateNSec).UTC(),
		})
	}
	return snaps
}

// CreateOfflineSnapshot creates a qcow2 snapshot on a stopped VM disk.
func CreateOfflineSnapshot(diskPath, name string) error {
	_, err := runQemuImg("snapshot", "-c", name, diskPath)
	return err
}

// RestoreOfflineSnapshot applies a qcow2 snapshot on a stopped VM disk.
func RestoreOfflineSnapshot(diskPath, name string) error {
	_, err := runQemuImg("snapshot", "-a", name, diskPath)
	return err
}

// DeleteOfflineSnapshot deletes a qcow2 snapshot on a stopped VM disk.
func DeleteOfflineSnapshot(diskPath, name string) error {
	_, err := runQemuImg("snapshot", "-d", name, diskPath)
	return err
}

func formatBytesShort(b int64) string {
	if b <= 0 {
		return "0 B"
	}
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := int64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(b)/float64(div), "KMGTPE"[exp])
}
