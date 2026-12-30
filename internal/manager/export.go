package manager

import (
	"archive/tar"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"omamox/internal/config"
	"omamox/internal/model"
	"omamox/internal/qemu"
)

const maxExportMetaBytes = 1 << 20 // 1 MiB safety cap for vm.json inside archive

// ExportVMToWriter streams a stopped (or confirmed-dead error) VM as a .tar.gz archive
// containing sanitized vm.json, disk.qcow2, and optional OVMF_VARS.qcow2.
func (m *Manager) ExportVMToWriter(name string, w io.Writer) error {
	unlock := m.lockVM(name)
	defer unlock()

	vm, err := m.store.GetVM(name)
	if err != nil {
		return err
	}
	vm = m.reconcileAndPublishLocked(vm)
	if vm.State != model.StateStopped && vm.State != model.StateError {
		return fmt.Errorf("%w: stop VM %q before exporting", ErrConflict, name)
	}
	if vm.PID > 0 && m.ops.processAlive(vm.PID, vm.EffectiveRuntimeName()) {
		return fmt.Errorf("%w: VM %q process is still alive; stop it before exporting", ErrConflict, name)
	}

	paths := m.vmPathsFor(vm)
	if _, err := os.Stat(paths.Disk); err != nil {
		return fmt.Errorf("vm disk missing (%s): %w", paths.Disk, err)
	}

	diskPath, cleanupDisk, err := m.standaloneDisk(paths)
	if err != nil {
		return err
	}
	defer cleanupDisk()

	meta := *vm
	meta.InstanceID = ""
	meta.RuntimeName = ""
	meta.PoolStandby = false
	meta.PoolReady = false
	meta.ClaimedFromPool = false
	meta.MACAddress = ""
	meta.SSHPort = 0
	meta.PortForwards = nil
	meta.Shares = nil
	meta.State = model.StateStopped
	meta.PID = 0
	meta.GuestIPs = nil
	meta.TailscaleIP = ""
	meta.TailscaleDNS = ""
	meta.CPUPercent = 0
	meta.MemRSSBytes = 0
	meta.LastError = ""
	meta.StartedAt = nil

	metaBytes, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal vm metadata: %w", err)
	}
	metaBytes = append(metaBytes, '\n')

	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	closed := false
	defer func() {
		if !closed {
			_ = tw.Close()
			_ = gz.Close()
		}
	}()

	now := time.Now().UTC()
	if err := tw.WriteHeader(&tar.Header{
		Name:     "vm.json",
		Mode:     0o600,
		Size:     int64(len(metaBytes)),
		ModTime:  now,
		Typeflag: tar.TypeReg,
	}); err != nil {
		return fmt.Errorf("write vm.json header: %w", err)
	}
	if _, err := tw.Write(metaBytes); err != nil {
		return fmt.Errorf("write vm.json: %w", err)
	}

	if err := writeTarFile(tw, diskPath, "disk.qcow2"); err != nil {
		return fmt.Errorf("write disk.qcow2: %w", err)
	}

	if paths.OVMFVarsQCOW2 != "" {
		if fi, err := os.Stat(paths.OVMFVarsQCOW2); err == nil && fi.Mode().IsRegular() {
			if err := writeTarFile(tw, paths.OVMFVarsQCOW2, "OVMF_VARS.qcow2"); err != nil {
				return fmt.Errorf("write OVMF_VARS.qcow2: %w", err)
			}
		}
	}

	closed = true
	if err := tw.Close(); err != nil {
		_ = gz.Close()
		return fmt.Errorf("close tar writer: %w", err)
	}
	if err := gz.Close(); err != nil {
		return fmt.Errorf("close gzip writer: %w", err)
	}
	return nil
}

// standaloneDisk returns a disk that can be read on another host. A VM created from an image
// only holds what changed since, so it is merged with that image into a temporary file.
func (m *Manager) standaloneDisk(paths qemu.VMPaths) (string, func(), error) {
	info, err := m.ops.inspectDisk(paths.Disk)
	if err != nil {
		return "", nil, fmt.Errorf("inspect vm disk: %w", err)
	}
	if info.BackingFile == "" {
		return paths.Disk, func() {}, nil
	}

	tmpDir, err := os.MkdirTemp(paths.DataDir, ".export-*")
	if err != nil {
		return "", nil, fmt.Errorf("create export staging dir: %w", err)
	}
	cleanup := func() { _ = os.RemoveAll(tmpDir) }
	merged := filepath.Join(tmpDir, "disk.qcow2")
	if err := m.ops.convertToBase(paths.Disk, merged); err != nil {
		cleanup()
		return "", nil, fmt.Errorf("merge vm disk with its base image: %w", err)
	}
	return merged, cleanup, nil
}

// ExportVM exports a stopped VM to a .tar.gz file on disk (defaulting into cfg.ExportsDir())
// and returns the final archive path.
func (m *Manager) ExportVM(name, destPath string) (string, error) {
	if err := validateName(name, "vm name"); err != nil {
		return "", err
	}
	target := strings.TrimSpace(destPath)
	if target == "" {
		if err := os.MkdirAll(m.cfg.ExportsDir(), 0o700); err != nil {
			return "", fmt.Errorf("create exports dir: %w", err)
		}
		_ = os.Chmod(m.cfg.ExportsDir(), 0o700)
		target = filepath.Join(m.cfg.ExportsDir(), name+".omamox.tar.gz")
	} else {
		abs, err := filepath.Abs(target)
		if err != nil {
			return "", err
		}
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			return "", fmt.Errorf("create export destination dir: %w", err)
		}
		target = abs
	}

	tmp, err := os.CreateTemp(filepath.Dir(target), ".export-*.tmp")
	if err != nil {
		return "", fmt.Errorf("create temp export file: %w", err)
	}
	tmpPath := tmp.Name()
	renamed := false
	defer func() {
		if !renamed {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := os.Chmod(tmpPath, 0o600); err != nil {
		_ = tmp.Close()
		return "", err
	}

	if err := m.ExportVMToWriter(name, tmp); err != nil {
		_ = tmp.Close()
		return "", err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if err := os.Rename(tmpPath, target); err != nil {
		return "", err
	}
	renamed = true
	return target, nil
}

// ImportVM validates and extracts a VM .tar.gz archive into a new VM directory
// with fresh InstanceID, MAC address, SSH port, and regenerated seed.iso.
func (m *Manager) ImportVM(archivePath, newName string) (*model.VM, error) {
	src := strings.TrimSpace(archivePath)
	if src == "" {
		return nil, fmt.Errorf("%w: archive_path is required", ErrInvalid)
	}
	absSrc, err := filepath.Abs(src)
	if err != nil {
		return nil, err
	}
	st, err := os.Stat(absSrc)
	if err != nil {
		return nil, fmt.Errorf("%w: archive %q not found", ErrNotFound, absSrc)
	}
	if st.IsDir() {
		return nil, fmt.Errorf("%w: archive_path %q is a directory", ErrInvalid, absSrc)
	}

	f, err := os.Open(absSrc)
	if err != nil {
		return nil, fmt.Errorf("open archive: %w", err)
	}
	defer f.Close()

	gz, err := gzip.NewReader(f)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid gzip archive: %v", ErrInvalid, err)
	}
	defer gz.Close()

	if err := os.MkdirAll(m.cfg.VMsDir(), 0o700); err != nil {
		return nil, fmt.Errorf("create vms dir: %w", err)
	}
	stageDir, err := os.MkdirTemp(m.cfg.VMsDir(), ".import-*")
	if err != nil {
		return nil, fmt.Errorf("create import staging dir: %w", err)
	}
	defer os.RemoveAll(stageDir)
	_ = os.Chmod(stageDir, 0o700)

	tr := tar.NewReader(gz)
	seen := make(map[string]bool)
	var metaBytes []byte

	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("%w: corrupt tar archive: %v", ErrInvalid, err)
		}

		entryName, err := validateArchiveEntry(hdr)
		if err != nil {
			return nil, err
		}
		if seen[entryName] {
			return nil, fmt.Errorf("%w: duplicate archive entry %q", ErrInvalid, entryName)
		}
		seen[entryName] = true

		switch entryName {
		case "vm.json":
			limited := io.LimitReader(tr, maxExportMetaBytes+1)
			b, err := io.ReadAll(limited)
			if err != nil {
				return nil, fmt.Errorf("read vm.json from archive: %w", err)
			}
			if len(b) > maxExportMetaBytes {
				return nil, fmt.Errorf("%w: vm.json exceeds maximum size", ErrInvalid)
			}
			metaBytes = b
		case "disk.qcow2", "OVMF_VARS.qcow2":
			dst := filepath.Join(stageDir, entryName)
			if err := extractRegularFile(tr, dst); err != nil {
				return nil, fmt.Errorf("extract %s: %w", entryName, err)
			}
		}
	}

	if !seen["vm.json"] {
		return nil, fmt.Errorf("%w: archive missing vm.json", ErrInvalid)
	}
	if !seen["disk.qcow2"] {
		return nil, fmt.Errorf("%w: archive missing disk.qcow2", ErrInvalid)
	}

	var meta model.VM
	if err := json.Unmarshal(metaBytes, &meta); err != nil {
		return nil, fmt.Errorf("%w: invalid vm.json in archive: %v", ErrInvalid, err)
	}

	dstName := strings.TrimSpace(newName)
	if dstName == "" {
		dstName = strings.TrimSpace(meta.Name)
	}
	if err := validateName(dstName, "vm name"); err != nil {
		return nil, err
	}

	mode, tinyMode, err := resolveMode(meta.Mode, &meta.TinyMode)
	if err != nil {
		mode, tinyMode = model.ModeTiny, true
	}
	vcpus := meta.VCPUs
	if vcpus < 1 {
		vcpus = 2
	}
	memMB := meta.MemoryMB
	if memMB < 512 {
		memMB = 2048
	}
	diskGB := meta.DiskGB
	if diskGB < 4 {
		diskGB = 30
	}
	username := strings.TrimSpace(meta.Username)
	if username == "" || validateUsername(username) != nil {
		username = config.DefaultUsername
	}
	netMode := strings.TrimSpace(meta.NetworkMode)
	bridgeName := strings.TrimSpace(meta.BridgeName)
	if netMode != "user" && netMode != "bridge" {
		netMode = "user"
		bridgeName = ""
	}
	if netMode == "bridge" && validateBridgeName(bridgeName) != nil {
		netMode = "user"
		bridgeName = ""
	}
	isolate := meta.IsolateNetwork || m.GetDefaults().IsolateNetwork
	if isolate {
		netMode = "user"
		bridgeName = ""
	}
	noSSHForward := meta.NoSSHForward || isolate
	acceptRoutes := cloneBoolPtr(meta.TailscaleAcceptRoutes)
	if isolate && !meta.IsolateNetwork {
		f := false
		acceptRoutes = &f
	}
	preset := strings.TrimSpace(meta.Preset)
	if preset == "" {
		preset = "custom"
	}

	unlock := m.lockVM(dstName)
	defer unlock()

	m.catMu.Lock()
	if m.vmNameOrRuntimeExistsLocked(dstName) {
		m.catMu.Unlock()
		return nil, fmt.Errorf("%w: vm %q already exists", ErrExists, dstName)
	}

	sshPort := 0
	if netMode == "user" && !noSSHForward && !meta.PureTailscaleSSH {
		p, err := m.allocateSSHPortExcluding(m.usedPortsLocked(""))
		if err != nil {
			m.catMu.Unlock()
			return nil, err
		}
		sshPort = p
	}
	macAddr := m.allocateMACAddressLocked()
	m.pendingVMs[dstName] = memMB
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

	if err := os.Rename(filepath.Join(stageDir, "disk.qcow2"), dstPaths.Disk); err != nil {
		cleanup()
		return nil, fmt.Errorf("place imported disk: %w", err)
	}
	_ = os.Chmod(dstPaths.Disk, 0o600)

	if seen["OVMF_VARS.qcow2"] {
		if err := os.Rename(filepath.Join(stageDir, "OVMF_VARS.qcow2"), dstPaths.OVMFVarsQCOW2); err != nil {
			cleanup()
			return nil, fmt.Errorf("place imported OVMF_VARS.qcow2: %w", err)
		}
		_ = os.Chmod(dstPaths.OVMFVarsQCOW2, 0o600)
	}

	caps := m.ops.detect()
	tsTags, err := qemu.ValidateTailscaleTags(meta.TailscaleTags)
	if err != nil {
		tsTags = ""
	}
	machineType := strings.TrimSpace(meta.MachineType)
	if machineType == "" || strings.ContainsAny(machineType, " \t\r\n\x00,") {
		machineType = caps.DefaultMachine
		if machineType == "" {
			machineType = "q35"
		}
	}
	arch := strings.TrimSpace(meta.Arch)
	if arch != "amd64" && arch != "arm64" {
		arch = runtime.GOARCH
	}

	imported := &model.VM{
		Name:              dstName,
		InstanceID:        generateInstanceID(),
		Image:             meta.Image,
		ISO:               "",
		Mode:              mode,
		Preset:            preset,
		VCPUs:             vcpus,
		MemoryMB:          memMB,
		DiskGB:            diskGB,
		TinyMode:          tinyMode,
		UEFI:              meta.UEFI,
		Ephemeral:         false,
		GPUAccel:          meta.GPUAccel,
		Arch:              arch,
		MachineType:       machineType,
		NetworkMode:       netMode,
		BridgeName:        bridgeName,
		MACAddress:        macAddr,
		SSHPort:           sshPort,
		SSHPublicKey:      m.sshKey.PublicKey,
		Username:          username,
		PasswordSet:       false,
		PasswordlessLogin: meta.PasswordlessLogin,
		AutoStart:         meta.AutoStart,
		Tailscale:         meta.Tailscale,
		TailscaleSSH:      meta.TailscaleSSH,
		TailscaleTags:     tsTags,
		Notes:             meta.Notes,
		State:             model.StateStopped,
		CreatedAt:         time.Now().UTC(),

		IsolateNetwork:        isolate,
		PureTailscaleSSH:      meta.PureTailscaleSSH,
		NoSSHForward:          noSSHForward,
		TailscaleAcceptRoutes: acceptRoutes,
	}

	if info, err := m.ops.inspectDisk(dstPaths.Disk); err == nil && info != nil {
		imported.DiskActual = info.ActualSize
		imported.DiskVirtual = info.VirtualSize
	} else if fi, err := os.Stat(dstPaths.Disk); err == nil {
		imported.DiskActual = fi.Size()
		imported.DiskVirtual = int64(diskGB) * 1024 * 1024 * 1024
	}

	importTSKey := ""
	if imported.Tailscale {
		importTSKey, _ = m.resolveTailscaleKeyForVM(imported.TailscaleTags)
	}
	if err := writeBootstrapSecrets(dstPaths.BootstrapFile, "", importTSKey); err != nil {
		cleanup()
		return nil, fmt.Errorf("write imported bootstrap secrets: %w", err)
	}
	if err := m.writeSeedISO(imported, dstPaths, "", importTSKey); err != nil {
		cleanup()
		return nil, fmt.Errorf("write imported seed.iso: %w", err)
	}

	m.catMu.Lock()
	err = m.store.CreateVM(imported)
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
	m.emit("vm.updated", imported.Name, imported)
	return imported, nil
}

func validateArchiveEntry(hdr *tar.Header) (string, error) {
	raw := hdr.Name
	if raw == "" {
		return "", fmt.Errorf("%w: empty tar entry name", ErrInvalid)
	}
	if strings.HasPrefix(raw, "/") || strings.Contains(raw, "\\") || strings.Contains(raw, "..") || strings.Contains(raw, "/") {
		return "", fmt.Errorf("%w: unsafe archive entry path %q", ErrInvalid, raw)
	}
	if hdr.Typeflag != tar.TypeReg {
		return "", fmt.Errorf("%w: unsupported archive entry type %d for %q", ErrInvalid, hdr.Typeflag, raw)
	}
	if hdr.Size < 0 {
		return "", fmt.Errorf("%w: negative size for archive entry %q", ErrInvalid, raw)
	}
	switch raw {
	case "vm.json":
		if hdr.Size > maxExportMetaBytes {
			return "", fmt.Errorf("%w: vm.json exceeds maximum size", ErrInvalid)
		}
		return raw, nil
	case "disk.qcow2", "OVMF_VARS.qcow2":
		return raw, nil
	default:
		return "", fmt.Errorf("%w: unexpected archive entry %q", ErrInvalid, raw)
	}
}

func writeTarFile(tw *tar.Writer, srcPath, entryName string) error {
	f, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer f.Close()

	fi, err := f.Stat()
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", srcPath)
	}
	if err := tw.WriteHeader(&tar.Header{
		Name:     entryName,
		Mode:     0o600,
		Size:     fi.Size(),
		ModTime:  fi.ModTime().UTC(),
		Typeflag: tar.TypeReg,
	}); err != nil {
		return err
	}
	_, err = io.Copy(tw, f)
	return err
}

func extractRegularFile(r io.Reader, dstPath string) error {
	out, err := os.OpenFile(dstPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, r); err != nil {
		_ = out.Close()
		_ = os.Remove(dstPath)
		return err
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		_ = os.Remove(dstPath)
		return err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(dstPath)
		return err
	}
	return nil
}
