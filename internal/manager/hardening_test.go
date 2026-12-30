package manager

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"omamox/internal/model"
	"omamox/internal/qemu"
)

func TestHardeningInstanceIDMACMachineTypeAndBootstrapSecrets(t *testing.T) {
	t.Setenv("OMAMOX_TAILSCALE_AUTHKEY", "")
	m, env := newTestManager(t)

	tsKey := "tskey-auth-k111111CNTRL-bootstrap9999"
	tsTrue := true
	vm, err := m.CreateVM(model.CreateVMRequest{
		Name:             "sec-vm",
		Password:         "initial-pass-123",
		Tailscale:        &tsTrue,
		TailscaleAuthKey: tsKey,
	})
	if err != nil {
		t.Fatalf("CreateVM: %v", err)
	}

	// 128-bit hex InstanceID, unique 52:54:00:xx:xx:xx MAC, and versioned MachineType
	if len(vm.InstanceID) != 32 {
		t.Fatalf("expected 32-hex 128-bit InstanceID, got %q", vm.InstanceID)
	}
	if !strings.HasPrefix(vm.MACAddress, "52:54:00:") || len(vm.MACAddress) != 17 {
		t.Fatalf("expected 52:54:00:xx:xx:xx MACAddress, got %q", vm.MACAddress)
	}
	if vm.MachineType != "pc-q35-9.1" {
		t.Fatalf("expected pinned MachineType pc-q35-9.1, got %q", vm.MachineType)
	}

	paths := m.VMPaths(vm.Name)
	if fi, err := os.Stat(paths.BootstrapFile); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 bootstrap.json, got %v err=%v", fi, err)
	}

	// Updating a non-provisioning field (Notes) must NOT regenerate seed.iso
	stBefore, err := os.Stat(paths.SeedISO)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(15 * time.Millisecond)
	notes := "just a note"
	if _, err := m.UpdateVM(vm.Name, model.UpdateVMRequest{Notes: &notes}); err != nil {
		t.Fatalf("UpdateVM notes: %v", err)
	}
	stAfterNotes, _ := os.Stat(paths.SeedISO)
	if !stAfterNotes.ModTime().Equal(stBefore.ModTime()) {
		t.Fatalf("UpdateVM on Notes unexpectedly regenerated seed.iso")
	}

	// Updating a provisioning field (Mode) BEFORE first boot MUST preserve pending bootstrap secrets
	modeFull := model.ModeFull
	if _, err := m.UpdateVM(vm.Name, model.UpdateVMRequest{Mode: &modeFull}); err != nil {
		t.Fatalf("UpdateVM mode: %v", err)
	}
	seedRaw, _ := os.ReadFile(paths.SeedISO)
	if !strings.Contains(string(seedRaw), "VM_TINY=false") ||
		!strings.Contains(string(seedRaw), "initial-pass-123") ||
		!strings.Contains(string(seedRaw), tsKey) ||
		!strings.Contains(string(seedRaw), vm.InstanceID) {
		t.Fatalf("regenerated pre-first-boot seed.iso lost pending bootstrap secrets or InstanceID")
	}

	// CloneVM generates fresh InstanceID and fresh unique MACAddress
	cloned, err := m.CloneVM(vm.Name, model.CloneVMRequest{TargetName: "sec-clone"})
	if err != nil {
		t.Fatalf("CloneVM: %v", err)
	}
	if cloned.InstanceID == "" || cloned.InstanceID == vm.InstanceID {
		t.Fatalf("expected fresh unique InstanceID on clone: src=%q dst=%q", vm.InstanceID, cloned.InstanceID)
	}
	if cloned.MACAddress == "" || cloned.MACAddress == vm.MACAddress {
		t.Fatalf("expected fresh unique MACAddress on clone: src=%q dst=%q", vm.MACAddress, cloned.MACAddress)
	}

	// Start VM and simulate guest reporting matching /var/lib/omamox-instance-id -> secrets scrubbed!
	if _, err := m.StartVM(vm.Name); err != nil {
		t.Fatalf("StartVM: %v", err)
	}
	env.mu.Lock()
	env.guestExecFn = func(sockPath, path string, args []string, stdin []byte) (int, string, string, error) {
		if path == "/bin/cat" && len(args) == 1 && args[0] == "/var/lib/omamox-instance-id" {
			return 0, vm.InstanceID + "\n", "", nil
		}
		return 0, "", "", nil
	}
	env.mu.Unlock()

	if _, err := m.GetVM(vm.Name); err != nil {
		t.Fatalf("GetVM reconcile: %v", err)
	}
	if _, err := os.Stat(paths.BootstrapFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected bootstrap.json removed after confirmed provisioning, got err=%v", err)
	}
	scrubbedSeed, _ := os.ReadFile(paths.SeedISO)
	if strings.Contains(string(scrubbedSeed), "initial-pass-123") || strings.Contains(string(scrubbedSeed), tsKey) {
		t.Fatalf("expected secrets scrubbed from seed.iso after confirmed provisioning")
	}
}

func TestHardeningGracefulStopRestartForceAndConfirmedExit(t *testing.T) {
	m, env := newTestManager(t)
	m.stopGraceTimeout = 250 * time.Millisecond
	m.stopForceTimeout = 150 * time.Millisecond

	vm, err := m.CreateVM(model.CreateVMRequest{Name: "grace-vm", StartNow: true})
	if err != nil {
		t.Fatalf("CreateVM: %v", err)
	}
	paths := m.VMPaths(vm.Name)

	// 1. RestartVM tries QGA guest-shutdown("reboot") first
	var qgaRebooted bool
	env.mu.Lock()
	env.guestShutdownFn = func(sockPath, mode string) error {
		if mode == "reboot" {
			qgaRebooted = true
			return nil
		}
		return errors.New("not reboot")
	}
	env.mu.Unlock()

	if _, err := m.RestartVM(vm.Name); err != nil {
		t.Fatalf("RestartVM: %v", err)
	}
	if !qgaRebooted {
		t.Fatalf("expected RestartVM to use QGA guest-shutdown mode=reboot first")
	}

	// 2. If guest ignores ACPI/QGA shutdown and force=false, StopVM returns error instead of killing!
	env.mu.Lock()
	env.guestShutdownFn = func(sockPath, mode string) error { return errors.New("qga down") }
	env.qmpIgnorePowerdown[paths.QMPSock] = true
	env.mu.Unlock()

	// Pause first to also verify StopVM(force=false) resumes a paused VM before trying graceful stop
	if _, err := m.PauseVM(vm.Name); err != nil {
		t.Fatalf("PauseVM: %v", err)
	}

	_, err = m.StopVM(vm.Name, false)
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "--force") {
		t.Fatalf("expected ErrConflict with --force hint when guest ignores graceful stop, got %v", err)
	}
	env.mu.Lock()
	stillAlive := env.alivePIDs[vm.PID]
	curQMPState := env.qmpStates[paths.QMPSock]
	env.mu.Unlock()
	if !stillAlive {
		t.Fatalf("StopVM(force=false) must NOT hard-kill guest on graceful timeout")
	}
	if curQMPState != "running" {
		t.Fatalf("expected StopVM(force=false) to resume paused VM before graceful shutdown, state=%q", curQMPState)
	}

	// 3. QGA guest-shutdown("powerdown") works cleanly on graceful StopVM
	env.mu.Lock()
	env.guestShutdownFn = func(sockPath, mode string) error {
		if mode == "powerdown" {
			env.mu.Lock()
			env.alivePIDs[vm.PID] = false
			if ln := env.liveQMP[paths.QMPSock]; ln != nil {
				_ = ln.Close()
			}
			env.mu.Unlock()
			return nil
		}
		return errors.New("unexpected mode")
	}
	env.mu.Unlock()

	stopped, err := m.StopVM(vm.Name, false)
	if err != nil || stopped.State != model.StateStopped {
		t.Fatalf("expected graceful QGA powerdown to succeed, got vm=%+v err=%v", stopped, err)
	}

	// 4. Force stop must confirm process exit before removing sockets or marking StateStopped
	vm2, err := m.CreateVM(model.CreateVMRequest{Name: "unkillable-vm", StartNow: true})
	if err != nil {
		t.Fatalf("CreateVM unkillable: %v", err)
	}
	paths2 := m.VMPaths(vm2.Name)
	origAlive := m.ops.processAlive
	m.ops.processAlive = func(pid int, vmName string) bool {
		if pid == vm2.PID {
			return true // refuse to die
		}
		return origAlive(pid, vmName)
	}
	defer func() { m.ops.processAlive = origAlive }()

	if _, err := m.StopVM(vm2.Name, true); err == nil || !strings.Contains(err.Error(), "still alive") {
		t.Fatalf("expected force StopVM to fail when process remains alive, got %v", err)
	}
	if got, _ := m.store.GetVM(vm2.Name); got.State == model.StateStopped {
		t.Fatalf("must not mark VM stopped while process is still alive")
	}
	// Restore alive check and verify clean force stop
	m.ops.processAlive = origAlive
	if stopped2, err := m.StopVM(vm2.Name, true); err != nil || stopped2.State != model.StateStopped {
		t.Fatalf("expected StopVM force to succeed once process exits, got %+v err=%v", stopped2, err)
	}
	if _, err := os.Stat(paths2.QMPSock); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected QMP socket removed after confirmed exit")
	}
}

func TestHardeningSnapshotSafetyMultiDiskAndGuestSetTime(t *testing.T) {
	m, env := newTestManager(t)

	vm, err := m.CreateVM(model.CreateVMRequest{Name: "snap-vm"})
	if err != nil {
		t.Fatalf("CreateVM: %v", err)
	}
	paths := m.VMPaths(vm.Name)

	// Offline CreateSnapshot creates on BOTH disk.qcow2 and OVMF_VARS.qcow2
	if _, err := m.CreateSnapshot(vm.Name, "base-off"); err != nil {
		t.Fatalf("CreateSnapshot offline: %v", err)
	}
	env.mu.Lock()
	diskSnaps := len(env.snapshots[paths.Disk])
	varsSnaps := len(env.snapshots[paths.OVMFVarsQCOW2])
	env.mu.Unlock()
	if diskSnaps != 1 || varsSnaps != 1 {
		t.Fatalf("expected offline snapshot on both disk (%d) and OVMF_VARS (%d)", diskSnaps, varsSnaps)
	}

	// Duplicate snapshot name rejected with ErrExists
	if _, err := m.CreateSnapshot(vm.Name, "base-off"); !errors.Is(err, ErrExists) {
		t.Fatalf("expected ErrExists on duplicate offline snapshot, got %v", err)
	}

	// Offline RestoreSnapshot works across both disks
	if err := m.RestoreSnapshot(vm.Name, "base-off"); err != nil {
		t.Fatalf("RestoreSnapshot offline: %v", err)
	}

	// Start VM and verify live restore of disk-only snapshot is rejected with ErrConflict
	if _, err := m.StartVM(vm.Name); err != nil {
		t.Fatalf("StartVM: %v", err)
	}
	if err := m.RestoreSnapshot(vm.Name, "base-off"); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "disk-only") {
		t.Fatalf("expected ErrConflict live-restoring disk-only snapshot, got %v", err)
	}

	// Create live snapshot, reject duplicate live snapshot, live restore calls GuestSetTime
	var flushed []string
	m.ops.guestFSFreeze = func(string, time.Duration) (int, error) {
		flushed = append(flushed, "freeze")
		return 1, nil
	}
	m.ops.guestFSThaw = func(string, time.Duration) (int, error) {
		if snaps, _ := m.ListSnapshots(vm.Name); len(snaps) == 1 {
			flushed = append(flushed, "thaw before snapshot")
		}
		return 1, nil
	}
	if _, err := m.CreateSnapshot(vm.Name, "live-1"); err != nil {
		t.Fatalf("CreateSnapshot live: %v", err)
	}
	if !slices.Equal(flushed, []string{"freeze", "thaw before snapshot"}) {
		t.Fatalf("expected the guest's disk to be flushed before a live snapshot, got %v", flushed)
	}
	if _, err := m.CreateSnapshot(vm.Name, "live-1"); !errors.Is(err, ErrExists) {
		t.Fatalf("expected ErrExists on duplicate live snapshot, got %v", err)
	}
	env.mu.Lock()
	env.guestSetTimeCalls = 0
	env.mu.Unlock()
	if err := m.RestoreSnapshot(vm.Name, "live-1"); err != nil {
		t.Fatalf("RestoreSnapshot live: %v", err)
	}
	env.mu.Lock()
	setTimes := env.guestSetTimeCalls
	env.mu.Unlock()
	if setTimes < 1 {
		t.Fatalf("expected GuestSetTime after live RestoreSnapshot, got %d", setTimes)
	}

	// Stop VM and verify offline DeleteSnapshot deletes from BOTH disk.qcow2 and OVMF_VARS.qcow2
	if _, err := m.StopVM(vm.Name, true); err != nil {
		t.Fatalf("StopVM: %v", err)
	}
	if err := m.DeleteSnapshot(vm.Name, "base-off"); err != nil {
		t.Fatalf("DeleteSnapshot offline: %v", err)
	}
	env.mu.Lock()
	for _, s := range env.snapshots[paths.Disk] {
		if s.Name == "base-off" {
			t.Fatalf("base-off still present on disk.qcow2")
		}
	}
	for _, s := range env.snapshots[paths.OVMFVarsQCOW2] {
		if s.Name == "base-off" {
			t.Fatalf("base-off still present on OVMF_VARS.qcow2")
		}
	}
	env.mu.Unlock()

	// Live savevm rejected with ErrConflict if VM has 9p Shares configured
	shareVM, err := m.CreateVM(model.CreateVMRequest{
		Name:     "share-vm",
		Shares:   []model.ShareMount{{Tag: "code", HostPath: t.TempDir()}},
		StartNow: true,
	})
	if err != nil {
		t.Fatalf("CreateVM share-vm: %v", err)
	}
	if _, err := m.CreateSnapshot(shareVM.Name, "live-9p"); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "9p") {
		t.Fatalf("expected ErrConflict for live savevm with 9p shares, got %v", err)
	}
}

func TestHardeningPoolReadinessBackoffAndClaimError(t *testing.T) {
	m, env := newTestManager(t)
	// Use the pool wakeup without a periodic reconciliation competing for the claim.
	m.poolSyncInterval = time.Hour

	// Verify exponential backoff schedule 5s -> 15s -> 30s -> 60s -> 120s
	wantBackoff := []time.Duration{5 * time.Second, 15 * time.Second, 30 * time.Second, 60 * time.Second, 120 * time.Second, 120 * time.Second}
	for i, want := range wantBackoff {
		if got := poolBackoffDuration(i + 1); got != want {
			t.Fatalf("poolBackoffDuration(%d) = %v, want %v", i+1, got, want)
		}
	}

	baseSrc := filepath.Join(t.TempDir(), "base.qcow2")
	if err := os.WriteFile(baseSrc, []byte("mock-base"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := m.ImportImage(model.ImportImageRequest{Name: "base", SourcePath: baseSrc, Copy: true}); err != nil {
		t.Fatal(err)
	}

	// Gate readiness probe until we explicitly allow it
	readyAllowed := false
	readinessAttempts := 0
	retried := make(chan struct{})
	env.mu.Lock()
	env.guestExecFn = func(sockPath, path string, args []string, stdin []byte) (int, string, string, error) {
		if path == "/bin/sh" {
			env.mu.Lock()
			readinessAttempts++
			if readinessAttempts == 2 {
				close(retried)
			}
			ok := readyAllowed
			env.mu.Unlock()
			if !ok {
				return 1, "", "not ready yet", nil
			}
			return 0, "", "", nil
		}
		// Claim provisioning fails!
		return 1, "", "provision boom", nil
	}
	env.mu.Unlock()

	m.StartPoolManager()
	t1 := 1
	imgBase := "base"
	if _, err := m.SetPoolConfig(model.UpdatePoolRequest{Target: &t1, Image: &imgBase}); err != nil {
		t.Fatal(err)
	}

	// A retry proves that the first failed readiness check was processed.
	select {
	case <-retried:
	case <-time.After(3 * time.Second):
		t.Fatalf("standby did not retry the failed readiness check: %+v", m.PoolStatus())
	}
	if st := m.PoolStatus(); st.Ready != 0 || st.Warming != 1 {
		t.Fatalf("standby must not pause before readiness check succeeds: %+v", st)
	}

	// Allow readiness -> standby becomes Ready == 1
	env.mu.Lock()
	readyAllowed = true
	env.mu.Unlock()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if st := m.PoolStatus(); st.Ready == 1 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if st := m.PoolStatus(); st.Ready != 1 {
		t.Fatalf("standby did not become ready after readiness gate opened: %+v", st)
	}

	// Warm claim whose GuestExec fails MUST return an error and NOT leave a broken running VM
	if vm, err := m.CreateVM(model.CreateVMRequest{
		Name:     "broken-claim",
		Image:    "base",
		Mode:     model.ModeTiny,
		Preset:   "small",
		StartNow: true,
	}); err == nil || vm != nil {
		t.Fatalf("expected error on failed warm claim provisioning, got vm=%+v err=%v", vm, err)
	}
	if _, err := m.GetVM("broken-claim"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected failed warm claim VM to be cleaned up, got err=%v", err)
	}

	_, _ = m.DrainPool()
}

func TestHardeningLockingErrorStatesPortsMinMemImageRefAndQMPTimeout(t *testing.T) {
	m, env := newTestManager(t)

	// 1. Min memory 512 MB enforced in CreateVM and UpdateVM
	if _, err := m.CreateVM(model.CreateVMRequest{Name: "tiny-ram", MemoryMB: 256}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for memory_mb=256 in CreateVM, got %v", err)
	}
	vmA, err := m.CreateVM(model.CreateVMRequest{Name: "vm-a", MemoryMB: 512})
	if err != nil {
		t.Fatalf("CreateVM 512MB: %v", err)
	}
	badMem := 256
	if _, err := m.UpdateVM(vmA.Name, model.UpdateVMRequest{MemoryMB: &badMem}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for memory_mb=256 in UpdateVM, got %v", err)
	}

	// 2. PortForwards reserved before SSHPort allocation & duplicates rejected
	pfPort1 := vmA.SSHPort + 1
	pfPort2 := vmA.SSHPort + 2
	pfVM, err := m.CreateVM(model.CreateVMRequest{
		Name: "pf-vm",
		PortForwards: []model.PortForward{
			{Protocol: "tcp", HostPort: pfPort1, GuestPort: 80},
			{Protocol: "tcp", HostPort: pfPort2, GuestPort: 443},
		},
	})
	if err != nil {
		t.Fatalf("CreateVM with SSH-range PortForwards: %v", err)
	}
	if pfVM.SSHPort == pfPort1 || pfVM.SSHPort == pfPort2 {
		t.Fatalf("SSHPort (%d) collided with VM's own PortForwards (%d, %d)!", pfVM.SSHPort, pfPort1, pfPort2)
	}
	if _, err := m.CreateVM(model.CreateVMRequest{
		Name: "dup-pf-self",
		PortForwards: []model.PortForward{
			{Protocol: "tcp", HostPort: 9090, GuestPort: 80},
			{Protocol: "tcp", HostPort: 9090, GuestPort: 81},
		},
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for duplicate host ports in same request, got %v", err)
	}
	if _, err := m.CreateVM(model.CreateVMRequest{
		Name: "dup-pf-other",
		PortForwards: []model.PortForward{
			{Protocol: "tcp", HostPort: pfPort1, GuestPort: 8080},
		},
	}); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict for host port already used by another VM, got %v", err)
	}

	// 3. Per-VM locking: slow SealVM on vm-a MUST NOT block GetVM on pf-vm!
	sealStarted := make(chan struct{})
	releaseSeal := make(chan struct{})
	origConvert := m.ops.convertToBase
	m.ops.convertToBase = func(srcPath, destPath string) error {
		close(sealStarted)
		<-releaseSeal
		return origConvert(srcPath, destPath)
	}
	sealDone := make(chan error, 1)
	go func() {
		_, err := m.SealVM(vmA.Name, model.SealVMRequest{ImageName: "slow-seal"})
		sealDone <- err
	}()
	<-sealStarted
	getDone := make(chan error, 1)
	go func() {
		_, err := m.GetVM(pfVM.Name)
		getDone <- err
	}()
	select {
	case err := <-getDone:
		if err != nil {
			t.Fatalf("GetVM(pf-vm) failed during slow SealVM(vm-a): %v", err)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatalf("GetVM(pf-vm) was blocked by unrelated slow SealVM(vm-a)!")
	}
	close(releaseSeal)
	if err := <-sealDone; err != nil {
		t.Fatalf("SealVM failed: %v", err)
	}
	m.ops.convertToBase = origConvert

	// 4. GetVM() discovering a bridge IP ALWAYS syncs ssh_config
	bridgeVM, err := m.CreateVM(model.CreateVMRequest{
		Name:        "bridge-sync",
		NetworkMode: "bridge",
		BridgeName:  "omamox0",
		StartNow:    true,
	})
	if err != nil {
		t.Fatalf("CreateVM bridge-sync: %v", err)
	}
	env.mu.Lock()
	env.guestIPs = []string{"192.168.122.99"}
	env.mu.Unlock()
	gotBridge, err := m.GetVM(bridgeVM.Name)
	if err != nil || len(gotBridge.GuestIPs) == 0 {
		t.Fatalf("GetVM bridge-sync: %+v err=%v", gotBridge, err)
	}
	sshCfg, _ := os.ReadFile(m.SSHKeyInfo().SSHConfigPath)
	if !strings.Contains(string(sshCfg), "HostName 192.168.122.99") {
		t.Fatalf("expected GetVM discovering bridge IP to sync ssh_config:\n%s", string(sshCfg))
	}

	// 5. QMP io-error & guest-panicked map to StateError; ResumeVM works from io-error
	bPaths := m.VMPaths(bridgeVM.Name)
	env.mu.Lock()
	env.qmpStates[bPaths.QMPSock] = "io-error"
	env.guestSetTimeCalls = 0
	env.mu.Unlock()
	errVM, err := m.GetVM(bridgeVM.Name)
	if err != nil || errVM.State != model.StateError || !strings.Contains(errVM.LastError, "io-error") {
		t.Fatalf("expected StateError with io-error, got %+v err=%v", errVM, err)
	}
	resumed, err := m.ResumeVM(bridgeVM.Name)
	if err != nil || resumed.State != model.StateRunning || resumed.LastError != "" {
		t.Fatalf("expected ResumeVM to recover from io-error, got %+v err=%v", resumed, err)
	}
	env.mu.Lock()
	setTimes := env.guestSetTimeCalls
	env.qmpStates[bPaths.QMPSock] = "guest-panicked"
	env.mu.Unlock()
	if setTimes < 1 {
		t.Fatalf("expected GuestSetTime on ResumeVM")
	}
	panicked, _ := m.GetVM(bridgeVM.Name)
	if panicked.State != model.StateError || !strings.Contains(panicked.LastError, "guest-panicked") {
		t.Fatalf("expected StateError for guest-panicked, got %+v", panicked)
	}
	if _, err := m.ResumeVM(bridgeVM.Name); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict resuming guest-panicked VM, got %v", err)
	}

	// 6. CloneVM and SealVM allowed from StateError when process is dead
	_, _ = m.StopVM(bridgeVM.Name, true)
	_, _ = m.store.UpdateVM(bridgeVM.Name, func(v *model.VM) error {
		v.State = model.StateError
		v.LastError = "previous crash"
		return nil
	})
	if _, err := m.CloneVM(bridgeVM.Name, model.CloneVMRequest{TargetName: "err-cloned"}); err != nil {
		t.Fatalf("expected CloneVM to succeed from dead StateError, got %v", err)
	}
	if _, err := m.SealVM(bridgeVM.Name, model.SealVMRequest{ImageName: "err-sealed"}); err != nil {
		t.Fatalf("expected SealVM to succeed from dead StateError, got %v", err)
	}

	// 7. DeleteImage preserves shared canonical file inside ImagesDir when another image references it
	sharedFile := filepath.Join(m.Config().ImagesDir(), "shared.qcow2")
	if err := os.WriteFile(sharedFile, []byte("shared-data"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := m.ImportImage(model.ImportImageRequest{Name: "alias-1", SourcePath: sharedFile, Copy: false}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.ImportImage(model.ImportImageRequest{Name: "alias-2", SourcePath: sharedFile, Copy: false}); err != nil {
		t.Fatal(err)
	}
	if err := m.DeleteImage("alias-1"); err != nil {
		t.Fatalf("DeleteImage alias-1: %v", err)
	}
	if _, err := os.Stat(sharedFile); err != nil {
		t.Fatalf("DeleteImage unlinked file still referenced by alias-2: %v", err)
	}
	if err := m.DeleteImage("alias-2"); err != nil {
		t.Fatalf("DeleteImage alias-2: %v", err)
	}
	if _, err := os.Stat(sharedFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected shared file deleted once last referencing image removed, got %v", err)
	}

	// 8. ErrQMPTimeout leaves VM in StateStarting with PID and LastError
	timeoutVM, err := m.CreateVM(model.CreateVMRequest{Name: "qmp-timeout-vm"})
	if err != nil {
		t.Fatal(err)
	}
	origLaunch := m.ops.launchVM
	m.ops.launchVM = func(vm *model.VM, paths qemu.VMPaths, boot qemu.BootOptions, caps qemu.Capabilities) (int, error) {
		env.mu.Lock()
		env.alivePIDs[77777] = true
		env.mu.Unlock()
		return 77777, qemu.ErrQMPTimeout
	}
	defer func() { m.ops.launchVM = origLaunch }()

	if _, err := m.StartVM(timeoutVM.Name); !errors.Is(err, qemu.ErrQMPTimeout) {
		t.Fatalf("expected ErrQMPTimeout from StartVM, got %v", err)
	}
	gotTimeout, err := m.store.GetVM(timeoutVM.Name)
	if err != nil || gotTimeout.State != model.StateStarting || gotTimeout.PID != 77777 || gotTimeout.LastError == "" {
		t.Fatalf("expected StateStarting with PID=77777 on QMP timeout, got %+v err=%v", gotTimeout, err)
	}
}

func TestHardeningHostQuotasDefaultsHeadlessAndSnapshotPrune(t *testing.T) {
	m, _ := newTestManager(t)
	m.ops.hostMemTotalMB = func() uint64 { return 32768 } // 32 GiB simulated host
	availBytes := uint64(200) << 30                      // 200 GiB free
	m.ops.availableDiskBytes = func(string) (uint64, error) { return availBytes, nil }

	headlessOn := true
	autoOn := true
	vcpus := 8
	memMB := 8192
	diskGB := 100
	memReserve := 16384 // leaves 16 GiB allocatable -> max 2 x 8 GiB VMs
	diskReserve := 50
	maxVMs := 3
	snapKeep := 2

	defs, err := m.SetDefaults(model.UpdateHostDefaultsRequest{
		Headless:          &headlessOn,
		DefaultVCPUs:      &vcpus,
		DefaultMemoryMB:   &memMB,
		DefaultDiskGB:     &diskGB,
		DefaultAutoStart:  &autoOn,
		HostMemReserveMB:  &memReserve,
		HostDiskReserveGB: &diskReserve,
		MaxVMs:            &maxVMs,
		SnapshotKeep:      &snapKeep,
	})
	if err != nil {
		t.Fatalf("SetDefaults: %v", err)
	}
	if !defs.Headless || defs.DefaultVCPUs != 8 || defs.DefaultMemoryMB != 8192 || defs.DefaultDiskGB != 100 || !defs.DefaultAutoStart || defs.HostMemReserveMB != 16384 || defs.SnapshotKeep != 2 {
		t.Fatalf("unexpected defaults: %+v", defs)
	}

	// CreateVM inherits headless, default sizing, and auto_start
	vm1, err := m.CreateVM(model.CreateVMRequest{Name: "quota-1"})
	if err != nil {
		t.Fatalf("CreateVM quota-1: %v", err)
	}
	if !vm1.Headless || vm1.VCPUs != 8 || vm1.MemoryMB != 8192 || vm1.DiskGB != 100 || !vm1.AutoStart {
		t.Fatalf("quota-1 did not inherit defaults: %+v", vm1)
	}

	// Headless + Full mode rejected
	if _, err := m.CreateVM(model.CreateVMRequest{Name: "bad-full", Mode: model.ModeFull}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for headless + full mode, got %v", err)
	}

	// Second 8 GiB VM fits (16 GiB <= 32 - 16)
	if _, err := m.CreateVM(model.CreateVMRequest{Name: "quota-2"}); err != nil {
		t.Fatalf("CreateVM quota-2: %v", err)
	}

	// Third 8 GiB VM rejected by HostMemReserveMB
	if _, err := m.CreateVM(model.CreateVMRequest{Name: "quota-3"}); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "insufficient host memory") {
		t.Fatalf("expected ErrConflict for host memory reserve, got %v", err)
	}

	// Lower memory reserve and verify MaxVMs limit still triggers
	zeroReserve := 0
	twoMax := 2
	if _, err := m.SetDefaults(model.UpdateHostDefaultsRequest{HostMemReserveMB: &zeroReserve, MaxVMs: &twoMax}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.CreateVM(model.CreateVMRequest{Name: "quota-3"}); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "max_vms") {
		t.Fatalf("expected ErrConflict for max_vms, got %v", err)
	}

	// Disk reserve blocks new snapshots when free disk drops below reserve
	availBytes = uint64(20) << 30
	if _, err := m.CreateSnapshotWithOptions("quota-1", "s-blocked", true, 0); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "disk space") {
		t.Fatalf("expected ErrConflict for host_disk_reserve_gb on snapshot, got %v", err)
	}

	// Restore disk space and verify snapshot creation + pruning keeps newest N
	availBytes = uint64(200) << 30
	for i, name := range []string{"s1", "s2", "s3"} {
		if i > 0 {
			time.Sleep(5 * time.Millisecond)
		}
		if _, err := m.CreateSnapshotWithOptions("quota-1", name, true, 0); err != nil {
			t.Fatalf("CreateSnapshot %s: %v", name, err)
		}
	}
	deleted, err := m.PruneSnapshots("quota-1", 2)
	if err != nil {
		t.Fatalf("PruneSnapshots: %v", err)
	}
	if len(deleted) != 1 {
		t.Fatalf("expected 1 pruned snapshot, got %v", deleted)
	}
	remaining, err := m.ListSnapshots("quota-1")
	if err != nil || len(remaining) != 2 {
		t.Fatalf("expected 2 remaining snapshots after prune, got %+v err=%v", remaining, err)
	}
}
