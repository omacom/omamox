package manager

import (
	"bytes"
	"errors"
	"fmt"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"omamox/internal/model"
	"omamox/internal/qemu"
)

func defaultMockPPM() []byte {
	return buildTestPPM(16, 16, 255, 0x12, 0x34, 0x56)
}

func buildTestPPM(width, height, maxVal int, r, g, b byte) []byte {
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "P6\n# omamox test frame\n%d %d\n%d\n", width, height, maxVal)
	for i := 0; i < width*height; i++ {
		if maxVal <= 255 {
			buf.WriteByte(r)
			buf.WriteByte(g)
			buf.WriteByte(b)
		} else {
			buf.Write([]byte{r, 0, g, 0, b, 0})
		}
	}
	return buf.Bytes()
}

func TestHostDefaultsPersistenceAndCreateVMWiring(t *testing.T) {
	t.Setenv("OMAMOX_TAILSCALE_AUTHKEY", "")
	m, _ := newTestManager(t)

	// 1. Hobbyist defaults out of the box
	def := m.GetDefaults()
	if def.IsolateNetwork || def.PureTailscaleSSH || !def.TailscaleAcceptRoutes || def.DefaultCloudInit != "" {
		t.Fatalf("unexpected initial host defaults: %+v", def)
	}

	// 2. Reject invalid DefaultCloudInit
	badCI := "not-a-valid-cloud-init"
	if _, err := m.SetDefaults(model.UpdateHostDefaultsRequest{DefaultCloudInit: &badCI}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for bad default_cloud_init, got %v", err)
	}

	// 3. Persist valid host defaults atomically with 0600 mode
	isoTrue := true
	routesFalse := false
	goodCI := "#!/bin/bash\necho default-init"
	updated, err := m.SetDefaults(model.UpdateHostDefaultsRequest{
		IsolateNetwork:        &isoTrue,
		TailscaleAcceptRoutes: &routesFalse,
		DefaultCloudInit:      &goodCI,
	})
	if err != nil {
		t.Fatalf("SetDefaults: %v", err)
	}
	if !updated.IsolateNetwork || updated.PureTailscaleSSH || updated.TailscaleAcceptRoutes || updated.DefaultCloudInit != "#!/bin/bash\necho default-init\n" {
		t.Fatalf("unexpected updated defaults: %+v", updated)
	}
	fi, err := os.Stat(m.Config().DefaultsPath())
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 defaults.json, got %v err=%v", fi, err)
	}

	// Reload from disk via loadHostDefaults verifies persistence (including false bool!)
	reloaded, err := m.loadHostDefaults()
	if err != nil || reloaded != updated {
		t.Fatalf("reloaded defaults mismatch: got %+v err=%v want %+v", reloaded, err, updated)
	}

	// Corrupt defaults.json MUST fail closed (never silently fall back to IsolateNetwork=false!)
	savedBytes, err := os.ReadFile(m.Config().DefaultsPath())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(m.Config().DefaultsPath(), []byte("{corrupt-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := m.loadHostDefaults(); err == nil {
		t.Fatalf("expected corrupt defaults.json to return an explicit error")
	}
	if err := os.WriteFile(m.Config().DefaultsPath(), savedBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	// 4. CreateVM inherits defaults when request fields are nil/empty
	vm1, err := m.CreateVM(model.CreateVMRequest{Name: "inherits-def"})
	if err != nil {
		t.Fatalf("CreateVM inherits-def: %v", err)
	}
	if !vm1.IsolateNetwork || !vm1.NoSSHForward || vm1.SSHPort != 0 || vm1.TailscaleAcceptRoutes == nil || *vm1.TailscaleAcceptRoutes || vm1.CloudInit != "#!/bin/bash\necho default-init\n" {
		t.Fatalf("VM did not inherit hardened host defaults: %+v", vm1)
	}
	seedRaw, err := os.ReadFile(m.VMPaths(vm1.Name).SeedISO)
	if err != nil {
		t.Fatalf("read seed.iso: %v", err)
	}
	if !strings.Contains(string(seedRaw), "echo default-init") {
		t.Fatalf("expected seed.iso to include default cloud-init script")
	}

	// 5. Explicit request fields override host defaults
	isoFalse := false
	routesTrue := true
	vm2, err := m.CreateVM(model.CreateVMRequest{
		Name:                  "override-def",
		IsolateNetwork:        &isoFalse,
		TailscaleAcceptRoutes: &routesTrue,
		CloudInit:             "#!/bin/bash\necho custom-init\n",
	})
	if err != nil {
		t.Fatalf("CreateVM override-def: %v", err)
	}
	if vm2.IsolateNetwork || vm2.TailscaleAcceptRoutes == nil || !*vm2.TailscaleAcceptRoutes || vm2.CloudInit != "#!/bin/bash\necho custom-init\n" {
		t.Fatalf("explicit CreateVM fields did not override defaults: %+v", vm2)
	}

	// 6. Clones inherit src.IsolateNetwork || defaults.IsolateNetwork (and imply NoSSHForward + accept_routes=false)
	cloned, err := m.CloneVM(vm2.Name, model.CloneVMRequest{TargetName: "cloned-inherits-iso"})
	if err != nil {
		t.Fatalf("CloneVM: %v", err)
	}
	if !cloned.IsolateNetwork || !cloned.NoSSHForward || cloned.SSHPort != 0 || cloned.TailscaleAcceptRoutes == nil || *cloned.TailscaleAcceptRoutes {
		t.Fatalf("clone did not inherit hardened host default isolation: %+v", cloned)
	}

	// 7. Imports follow the same rules, from the exported VM or from this host's defaults
	hardened := func(vm *model.VM) bool {
		return vm.IsolateNetwork && vm.NoSSHForward && vm.SSHPort == 0 && vm.TailscaleAcceptRoutes != nil && !*vm.TailscaleAcceptRoutes
	}
	openArchive, err := m.ExportVM(vm2.Name, "")
	if err != nil {
		t.Fatalf("ExportVM open: %v", err)
	}
	isoArchive, err := m.ExportVM(vm1.Name, "")
	if err != nil {
		t.Fatalf("ExportVM isolated: %v", err)
	}
	if vm, err := m.ImportVM(openArchive, "imported-default-iso"); err != nil || !hardened(vm) {
		t.Fatalf("import did not follow the host's isolation default: %+v err=%v", vm, err)
	}
	if _, err := m.SetDefaults(model.UpdateHostDefaultsRequest{IsolateNetwork: &isoFalse}); err != nil {
		t.Fatalf("turn off default isolation: %v", err)
	}
	if vm, err := m.ImportVM(isoArchive, "imported-iso"); err != nil || !hardened(vm) {
		t.Fatalf("import lost the VM's isolation: %+v err=%v", vm, err)
	}
	if vm, err := m.ImportVM(openArchive, "imported-open"); err != nil || vm.IsolateNetwork || vm.SSHPort == 0 {
		t.Fatalf("import isolated an open VM: %+v err=%v", vm, err)
	}
	if _, err := m.SetDefaults(model.UpdateHostDefaultsRequest{IsolateNetwork: &isoTrue}); err != nil {
		t.Fatalf("restore default isolation: %v", err)
	}

	// 8. Isolation boundary validation: reject bridge, PCI passthrough, port forwards; imply NoSSHForward + accept_routes=false even when default accept_routes=true
	if _, err := m.CreateVM(model.CreateVMRequest{Name: "iso-bridge", NetworkMode: "bridge", BridgeName: "br0"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for isolated bridge VM, got %v", err)
	}
	if _, err := m.CreateVM(model.CreateVMRequest{Name: "iso-pci", PCIDevices: []string{"0000:01:00.0"}}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for isolated PCI VM, got %v", err)
	}
	if _, err := m.CreateVM(model.CreateVMRequest{
		Name:         "iso-pf",
		PortForwards: []model.PortForward{{Protocol: "tcp", HostPort: 8080, GuestPort: 80}},
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for isolated port-forwarded VM, got %v", err)
	}
	isoOff := false
	if _, err := m.SetDefaults(model.UpdateHostDefaultsRequest{IsolateNetwork: &isoOff, TailscaleAcceptRoutes: &routesTrue}); err != nil {
		t.Fatalf("reset defaults: %v", err)
	}
	vmIsoAuto, err := m.CreateVM(model.CreateVMRequest{Name: "iso-auto-routes", IsolateNetwork: &isoTrue})
	if err != nil {
		t.Fatalf("CreateVM iso-auto-routes: %v", err)
	}
	if !vmIsoAuto.NoSSHForward || vmIsoAuto.SSHPort != 0 || vmIsoAuto.TailscaleAcceptRoutes == nil || *vmIsoAuto.TailscaleAcceptRoutes {
		t.Fatalf("expected IsolateNetwork to imply NoSSHForward=true, SSHPort=0, TailscaleAcceptRoutes=false, got %+v", vmIsoAuto)
	}
}

func TestRecipesManagerCRUDPullAndCreateVM(t *testing.T) {
	m, _ := newTestManager(t)

	// 1. Built-in recipes present
	list, err := m.ListRecipes()
	if err != nil {
		t.Fatalf("ListRecipes: %v", err)
	}
	if len(list) != 5 {
		t.Fatalf("expected 5 built-in recipes, got %d", len(list))
	}
	pihole, err := m.GetRecipe("pihole")
	if err != nil || !pihole.BuiltIn {
		t.Fatalf("GetRecipe(pihole): got %+v err=%v", pihole, err)
	}

	// Cannot delete a pure built-in recipe
	if err := m.DeleteRecipe("pihole"); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict deleting built-in recipe, got %v", err)
	}
	if err := m.DeleteRecipe("no-such-recipe"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound deleting missing recipe, got %v", err)
	}

	// 2. Save user override + custom recipe
	overrideRaw := "---\nname: pihole\ntitle: My Pi-hole\npreset: medium\nports: 8081:80\n---\n```bash\n#!/bin/bash\necho my-pihole\n```\n"
	saved, err := m.SaveRecipe(overrideRaw)
	if err != nil {
		t.Fatalf("SaveRecipe: %v", err)
	}
	if saved.BuiltIn || saved.Title != "My Pi-hole" || saved.Preset != "medium" {
		t.Fatalf("unexpected saved recipe: %+v", saved)
	}
	got, err := m.GetRecipe("pihole")
	if err != nil || got.BuiltIn || got.Title != "My Pi-hole" {
		t.Fatalf("GetRecipe after override: got %+v err=%v", got, err)
	}

	// Delete user override restores built-in
	if err := m.DeleteRecipe("pihole"); err != nil {
		t.Fatalf("DeleteRecipe user override: %v", err)
	}
	restored, err := m.GetRecipe("pihole")
	if err != nil || !restored.BuiltIn {
		t.Fatalf("expected built-in pihole restored after deleting override, got %+v err=%v", restored, err)
	}

	// 3. PullRecipe: rejects insecure http://, oversized body, invalid markdown; forces 127.0.0.1 host IP; refuses silent overwrite without force
	if _, err := m.PullRecipe("http://example.com/recipe.md", false); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for non-loopback http:// recipe URL, got %v", err)
	}

	validRemote := "---\nname: remote-box\ntitle: Remote Box\npreset: nano\nmode: tiny\nports: 0.0.0.0:9090:90\n---\n```bash\n#!/bin/bash\necho remote-ready\n```\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok.md":
			_, _ = w.Write([]byte(validRemote))
		case "/huge.md":
			_, _ = w.Write(bytes.Repeat([]byte("A"), maxPullRecipeBytes+32))
		case "/bad.md":
			_, _ = w.Write([]byte("not a valid recipe"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	if _, err := m.PullRecipe(srv.URL+"/huge.md", false); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for oversized remote recipe, got %v", err)
	}
	if _, err := m.PullRecipe(srv.URL+"/bad.md", false); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for malformed remote recipe, got %v", err)
	}
	pulled, err := m.PullRecipe(srv.URL+"/ok.md", false)
	if err != nil {
		t.Fatalf("PullRecipe ok: %v", err)
	}
	if pulled.Name != "remote-box" || pulled.BuiltIn || pulled.Preset != "nano" {
		t.Fatalf("unexpected pulled recipe: %+v", pulled)
	}
	if len(pulled.Ports) != 1 || pulled.Ports[0].HostIP != "127.0.0.1" {
		t.Fatalf("expected pulled recipe port forced to 127.0.0.1, got %+v", pulled.Ports)
	}
	// Pulling again without force must refuse overwriting existing recipe
	if _, err := m.PullRecipe(srv.URL+"/ok.md", false); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict pulling over existing recipe without force, got %v", err)
	}
	if _, err := m.PullRecipe(srv.URL+"/ok.md", true); err != nil {
		t.Fatalf("PullRecipe with force=true should overwrite: %v", err)
	}

	// 4. CreateVM from named recipe (explicit fields override recipe defaults)
	vmFromName, err := m.CreateVM(model.CreateVMRequest{
		Name:   "vm-from-recipe",
		Recipe: "remote-box",
		Preset: "small", // overrides recipe's nano preset
	})
	if err != nil {
		t.Fatalf("CreateVM from named recipe: %v", err)
	}
	if vmFromName.Preset != "small" || len(vmFromName.PortForwards) != 1 || vmFromName.PortForwards[0].HostPort != 9090 || vmFromName.PortForwards[0].HostIP != "127.0.0.1" || !strings.Contains(vmFromName.CloudInit, "echo remote-ready") {
		t.Fatalf("unexpected VM from named recipe: %+v", vmFromName)
	}

	// 5. CreateVM from inline raw Markdown recipe
	inlineMD := "---\nname: inline-one\ntitle: Inline One\npreset: nano\nmode: full\n---\n```bash\n#!/bin/bash\necho inline-script\n```\n"
	vmInline, err := m.CreateVM(model.CreateVMRequest{
		Name:   "vm-inline-recipe",
		Recipe: inlineMD,
	})
	if err != nil {
		t.Fatalf("CreateVM from inline recipe: %v", err)
	}
	if vmInline.Preset != "nano" || vmInline.Mode != model.ModeFull || !strings.Contains(vmInline.CloudInit, "echo inline-script") {
		t.Fatalf("unexpected VM from inline recipe: %+v", vmInline)
	}
}

func TestPureTailscaleSSHNoSSHForwardAndSSHConfig(t *testing.T) {
	t.Setenv("OMAMOX_TAILSCALE_AUTHKEY", "")
	m, env := newTestManager(t)

	// 1. PureTailscaleSSH fails clearly when no Tailscale auth key is configured
	pureTrue := true
	if _, err := m.CreateVM(model.CreateVMRequest{
		Name:             "pure-no-key",
		PureTailscaleSSH: &pureTrue,
	}); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "auth key") {
		t.Fatalf("expected ErrInvalid requiring Tailscale auth key, got %v", err)
	}

	// 2. With Tailscale key configured, PureTailscaleSSH implies NoSSHForward=true, SSHPort=0, Tailscale=true, TailscaleSSH=true
	vm, err := m.CreateVM(model.CreateVMRequest{
		Name:             "pure-ts-vm",
		PureTailscaleSSH: &pureTrue,
		TailscaleAuthKey: "tskey-auth-pure12345678",
		StartNow:         true,
	})
	if err != nil {
		t.Fatalf("CreateVM pure-ts-vm: %v", err)
	}
	if !vm.PureTailscaleSSH || !vm.NoSSHForward || vm.SSHPort != 0 || !vm.Tailscale || !vm.TailscaleSSH {
		t.Fatalf("unexpected pure Tailscale VM fields: %+v", vm)
	}

	// Before Tailscale IP/DNS is known, ssh_config must NOT emit broken 127.0.0.1:0 entry
	sshCfgBefore, _ := os.ReadFile(m.Config().SSHConfigPath())
	if strings.Contains(string(sshCfgBefore), "omamox-pure-ts-vm") || strings.Contains(string(sshCfgBefore), "Port 0") {
		t.Fatalf("ssh_config must not emit broken entry before Tailscale address is known:\n%s", string(sshCfgBefore))
	}

	// Seed ISO reflects PureTailscaleSSH (disables sshd / omits ssh_authorized_keys)
	seedRaw, err := os.ReadFile(m.VMPaths(vm.Name).SeedISO)
	if err != nil {
		t.Fatalf("read seed.iso: %v", err)
	}
	if !strings.Contains(string(seedRaw), "VM_PURE_TS_SSH=true") || !strings.Contains(string(seedRaw), "systemctl mask sshd.service") {
		t.Fatalf("expected seed.iso to enable VM_PURE_TS_SSH=true and mask sshd")
	}

	// 3. Once guest reports a Tailscale IP and host has a Tailnet domain, ssh_config points at TailscaleDNS on port 22
	env.mu.Lock()
	env.hostTailscale = qemu.HostTailscaleStatus{Connected: true, IP: "100.64.0.1", Tailnet: "example.ts.net"}
	env.guestIPs = []string{"10.0.2.15", "100.64.0.42"}
	env.mu.Unlock()

	refreshed, err := m.GetVM(vm.Name)
	if err != nil {
		t.Fatalf("GetVM pure-ts-vm: %v", err)
	}
	if refreshed.TailscaleIP != "100.64.0.42" || refreshed.TailscaleDNS != "pure-ts-vm.example.ts.net" {
		t.Fatalf("unexpected Tailscale discovery: ip=%q dns=%q", refreshed.TailscaleIP, refreshed.TailscaleDNS)
	}
	sshCfgAfter, err := os.ReadFile(m.Config().SSHConfigPath())
	if err != nil {
		t.Fatalf("read ssh_config: %v", err)
	}
	if !strings.Contains(string(sshCfgAfter), "HostName pure-ts-vm.example.ts.net") || !strings.Contains(string(sshCfgAfter), "Port 22") {
		t.Fatalf("expected ssh_config to point at TailscaleDNS on port 22:\n%s", string(sshCfgAfter))
	}
}

func TestWarmPoolEligibilityWithStage2AOptions(t *testing.T) {
	m, env := newTestManager(t)
	m.poolSyncInterval = 30 * time.Millisecond
	m.poolWarmTimeout = 2 * time.Second

	baseFile := filepath.Join(t.TempDir(), "base.qcow2")
	if err := os.WriteFile(baseFile, []byte("mock-base"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := m.ImportImage(model.ImportImageRequest{
		Name:       "base",
		SourcePath: baseFile,
		Kind:       model.ImageKindBase,
		Copy:       true,
	}); err != nil {
		t.Fatalf("ImportImage: %v", err)
	}

	m.StartPoolManager()
	target := 2
	if _, err := m.SetPoolConfig(model.UpdatePoolRequest{Target: &target}); err != nil {
		t.Fatalf("SetPoolConfig: %v", err)
	}

	waitPoolReady := func(want int) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if st := m.PoolStatus(); st.Ready >= want {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for %d ready standbys; status=%+v", want, m.PoolStatus())
	}
	waitPoolReady(2)

	// 1. IsolateNetwork, NoSSHForward, and #cloud-config MUST NOT claim from warm pool
	tr := true
	vmIso, err := m.CreateVM(model.CreateVMRequest{
		Name:           "cold-iso",
		Image:          "base",
		IsolateNetwork: &tr,
		StartNow:       true,
	})
	if err != nil {
		t.Fatalf("CreateVM cold-iso: %v", err)
	}
	if vmIso.ClaimedFromPool {
		t.Fatalf("expected IsolateNetwork VM to bypass warm pool")
	}

	vmNoFwd, err := m.CreateVM(model.CreateVMRequest{
		Name:         "cold-nofwd",
		Image:        "base",
		NoSSHForward: &tr,
		StartNow:     true,
	})
	if err != nil {
		t.Fatalf("CreateVM cold-nofwd: %v", err)
	}
	if vmNoFwd.ClaimedFromPool {
		t.Fatalf("expected NoSSHForward VM to bypass warm pool")
	}

	vmCloudCfg, err := m.CreateVM(model.CreateVMRequest{
		Name:      "cold-cloudcfg",
		Image:     "base",
		CloudInit: "#cloud-config\npackages:\n  - ripgrep\n",
		StartNow:  true,
	})
	if err != nil {
		t.Fatalf("CreateVM cold-cloudcfg: %v", err)
	}
	if vmCloudCfg.ClaimedFromPool {
		t.Fatalf("expected #cloud-config VM to bypass warm pool")
	}

	// 2. Plain #!/bin/bash script DOES claim from warm pool and runs via QGA BuildProvisionScript!
	env.mu.Lock()
	env.guestExecCalls = nil
	env.mu.Unlock()

	vmWarmScript, err := m.CreateVM(model.CreateVMRequest{
		Name:      "warm-script",
		Image:     "base",
		CloudInit: "#!/bin/bash\necho hello-from-warm-pool\n",
		StartNow:  true,
	})
	if err != nil {
		t.Fatalf("CreateVM warm-script: %v", err)
	}
	if !vmWarmScript.ClaimedFromPool {
		t.Fatalf("expected #!/bin/bash custom script VM to claim from warm pool")
	}
	env.mu.Lock()
	calls := append([]mockGuestExecCall(nil), env.guestExecCalls...)
	env.mu.Unlock()
	foundScript := false
	for _, c := range calls {
		if strings.Contains(c.Stdin, "omamox-user-init.sh") {
			foundScript = true
			break
		}
	}
	if !foundScript {
		t.Fatalf("expected warm-pool guest-exec provision script to embed custom user script, calls=%+v", calls)
	}
	_, _ = m.DrainPool()
}

func TestLiveSeedISOEjectZeroScrubAndLegacyFallback(t *testing.T) {
	t.Setenv("OMAMOX_TAILSCALE_AUTHKEY", "")
	m, env := newTestManager(t)

	// 1. Modern VM: QMP EjectCDROM succeeds -> seed.iso and bootstrap.json zeroed & removed, restart does NOT recreate seed.iso
	vm, err := m.CreateVM(model.CreateVMRequest{
		Name:             "eject-vm",
		Password:         "top-secret-pw",
		TailscaleAuthKey: "tskey-auth-secret12345",
		StartNow:         true,
	})
	if err != nil {
		t.Fatalf("CreateVM eject-vm: %v", err)
	}
	paths := m.VMPaths(vm.Name)
	if _, err := os.Stat(paths.SeedISO); err != nil {
		t.Fatalf("expected seed.iso before first-boot confirmation: %v", err)
	}
	if _, err := os.Stat(paths.BootstrapFile); err != nil {
		t.Fatalf("expected bootstrap.json before first-boot confirmation: %v", err)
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
	if _, err := os.Stat(paths.SeedISO); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected seed.iso zeroed and removed after QMP eject, got err=%v", err)
	}
	if _, err := os.Stat(paths.BootstrapFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected bootstrap.json zeroed and removed after QMP eject, got err=%v", err)
	}
	env.mu.Lock()
	ejected := append([]string(nil), env.qmpEjectedDevs...)
	env.mu.Unlock()
	if len(ejected) != 1 || ejected[0] != qemu.SeedCDROMDeviceID {
		t.Fatalf("expected QMP eject of %q, got %v", qemu.SeedCDROMDeviceID, ejected)
	}

	// Stop & restart VM: startVMLocked must NOT recreate seed.iso when bootstrap.json is gone
	if _, err := m.StopVM(vm.Name, true); err != nil {
		t.Fatalf("StopVM: %v", err)
	}
	if _, err := m.StartVM(vm.Name); err != nil {
		t.Fatalf("StartVM after scrub: %v", err)
	}
	if _, err := os.Stat(paths.SeedISO); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("startVMLocked unexpectedly recreated seed.iso after scrub: err=%v", err)
	}

	// 2. Legacy VM: QMP eject fails -> falls back to rewriting seed.iso without secrets + removing bootstrap.json
	env.mu.Lock()
	env.qmpFailEject = true
	env.mu.Unlock()

	legacyVM, err := m.CreateVM(model.CreateVMRequest{
		Name:             "legacy-vm",
		Password:         "legacy-secret-pw",
		TailscaleAuthKey: "tskey-auth-legacy99999",
		StartNow:         true,
	})
	if err != nil {
		t.Fatalf("CreateVM legacy-vm: %v", err)
	}
	legacyPaths := m.VMPaths(legacyVM.Name)
	env.mu.Lock()
	env.guestExecFn = func(sockPath, path string, args []string, stdin []byte) (int, string, string, error) {
		if path == "/bin/cat" && len(args) == 1 && args[0] == "/var/lib/omamox-instance-id" {
			return 0, legacyVM.InstanceID + "\n", "", nil
		}
		return 0, "", "", nil
	}
	env.mu.Unlock()

	if _, err := m.GetVM(legacyVM.Name); err != nil {
		t.Fatalf("GetVM legacy-vm: %v", err)
	}
	if _, err := os.Stat(legacyPaths.BootstrapFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected legacy bootstrap.json removed, got err=%v", err)
	}
	scrubbedSeed, err := os.ReadFile(legacyPaths.SeedISO)
	if err != nil {
		t.Fatalf("expected legacy fallback to keep rewritten seed.iso, got err=%v", err)
	}
	if strings.Contains(string(scrubbedSeed), "legacy-secret-pw") || strings.Contains(string(scrubbedSeed), "tskey-auth-legacy99999") {
		t.Fatalf("expected secrets scrubbed from legacy rewritten seed.iso")
	}

	// 3. Windows VM: once QGA guestPing succeeds, eject unattend CD-ROM and remove SeedISO
	winISO := filepath.Join(t.TempDir(), "win11.iso")
	_ = os.WriteFile(winISO, []byte("win11"), 0o600)
	if _, err := m.ImportImage(model.ImportImageRequest{Name: "win11-scrub-iso", SourcePath: winISO, Kind: model.ImageKindISO, Copy: true}); err != nil {
		t.Fatal(err)
	}
	env.mu.Lock()
	env.qmpFailEject = false
	env.qmpEjectedDevs = nil
	env.guestPingErr = errors.New("still installing")
	env.mu.Unlock()

	winVM, err := m.CreateVM(model.CreateVMRequest{
		Name:     "win-scrub",
		Windows:  true,
		ISO:      "win11-scrub-iso",
		Password: "win-plaintext-password",
		StartNow: true,
	})
	if err != nil {
		t.Fatalf("CreateVM win-scrub: %v", err)
	}
	winPaths := m.VMPaths(winVM.Name)
	if _, err := os.Stat(winPaths.SeedISO); err != nil {
		t.Fatalf("expected Windows seed.iso before QGA responds: %v", err)
	}
	// First check while QGA fails keeps seed.iso and records throttle timestamp
	if _, err := m.GetVM(winVM.Name); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(winPaths.SeedISO); err != nil {
		t.Fatalf("expected Windows seed.iso retained while QGA ping fails: %v", err)
	}
	// Immediate second check is throttled (does not scrub until interval elapses)
	env.mu.Lock()
	env.guestPingErr = nil
	env.mu.Unlock()
	if _, err := m.GetVM(winVM.Name); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(winPaths.SeedISO); err != nil {
		t.Fatalf("expected scrub check to be throttled within 15s window")
	}
	// Reset throttle timestamp (simulating 15s elapsed) -> QGA ping succeeds -> eject & remove SeedISO!
	m.clearScrubCheck(winVM.Name)
	if _, err := m.GetVM(winVM.Name); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(winPaths.SeedISO); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected Windows seed.iso removed after QGA guestPing succeeded, got err=%v", err)
	}
	env.mu.Lock()
	winEjected := append([]string(nil), env.qmpEjectedDevs...)
	env.mu.Unlock()
	if len(winEjected) != 1 || winEjected[0] != qemu.SeedCDROMDeviceID {
		t.Fatalf("expected QMP eject of %q for Windows VM, got %v", qemu.SeedCDROMDeviceID, winEjected)
	}
}

func TestScreenshotSendKeysAndTypeText(t *testing.T) {
	m, env := newTestManager(t)

	vm, err := m.CreateVM(model.CreateVMRequest{Name: "ui-vm", StartNow: true})
	if err != nil {
		t.Fatalf("CreateVM ui-vm: %v", err)
	}

	// 1. ScreenshotVM decodes binary P6 PPM and encodes valid PNG matching pixel colors
	env.mu.Lock()
	env.qmpScreendumpPPM = buildTestPPM(8, 6, 255, 0xaa, 0xbb, 0xcc)
	env.mu.Unlock()

	pngBytes, err := m.ScreenshotVM(vm.Name)
	if err != nil {
		t.Fatalf("ScreenshotVM: %v", err)
	}
	img, err := png.Decode(bytes.NewReader(pngBytes))
	if err != nil {
		t.Fatalf("png.Decode: %v", err)
	}
	if img.Bounds().Dx() != 8 || img.Bounds().Dy() != 6 {
		t.Fatalf("unexpected PNG dimensions: %v", img.Bounds())
	}
	r, g, b, a := img.At(3, 2).RGBA()
	if uint8(r>>8) != 0xaa || uint8(g>>8) != 0xbb || uint8(b>>8) != 0xcc || uint8(a>>8) != 0xff {
		t.Fatalf("unexpected PNG pixel color: (%x,%x,%x,%x)", r>>8, g>>8, b>>8, a>>8)
	}

	// 16-bit PPM decode check
	img16, err := decodePPM(buildTestPPM(4, 4, 65535, 0x80, 0x40, 0x20))
	if err != nil || img16.Bounds().Dx() != 4 {
		t.Fatalf("decodePPM 16-bit failed: %v", err)
	}
	if _, err := decodePPM([]byte("P3\n1 1\n255\n0 0 0\n")); err == nil {
		t.Fatalf("expected error for non-P6 PPM")
	}

	// 2. SendKeysVM validates QKeyCodes and sends simultaneous & hyphenated chords
	if err := m.SendKeysVM(vm.Name, []string{"not-a-valid-key"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for bogus key, got %v", err)
	}
	if err := m.SendKeysVM(vm.Name, []string{"ctrl", "alt", "t"}); err != nil {
		t.Fatalf("SendKeysVM simultaneous: %v", err)
	}
	if err := m.SendKeysVM(vm.Name, []string{"super-enter", "shift-a"}); err != nil {
		t.Fatalf("SendKeysVM hyphenated: %v", err)
	}

	env.mu.Lock()
	gotKeys := append([][]string(nil), env.qmpSentKeys...)
	env.qmpSentKeys = nil
	env.mu.Unlock()

	wantKeys := [][]string{
		{"ctrl", "alt", "t"},
		{"meta_l", "ret"},
		{"shift", "a"},
	}
	if !reflect.DeepEqual(gotKeys, wantKeys) {
		t.Fatalf("SendKeysVM sent %v, want %v", gotKeys, wantKeys)
	}

	// 3. TypeTextVM maps printable ASCII, tab, and newline cleanly; rejects non-ASCII
	if err := m.TypeTextVM(vm.Name, "héllo"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for non-ASCII text, got %v", err)
	}
	started := time.Now()
	if err := m.TypeTextVM(vm.Name, "Hi!\t1\n"); err != nil {
		t.Fatalf("TypeTextVM: %v", err)
	}
	// 8 keys, each pressed and released: sent faster, long text overflows QEMU's key queue
	if took := time.Since(started); took < 16*typeKeyHold {
		t.Fatalf("TypeTextVM sent keys faster than QEMU types them: %v", took)
	}
	env.mu.Lock()
	typedKeys := append([][]string(nil), env.qmpSentKeys...)
	env.mu.Unlock()
	wantTyped := [][]string{
		{"shift", "h"},
		{"i"},
		{"shift", "1"},
		{"tab"},
		{"1"},
		{"ret"},
	}
	if !reflect.DeepEqual(typedKeys, wantTyped) {
		t.Fatalf("TypeTextVM sent %v, want %v", typedKeys, wantTyped)
	}

	// 4. Keys sent while a long text is typed come after it
	env.mu.Lock()
	env.qmpSentKeys = nil
	env.mu.Unlock()
	long := strings.Repeat("a", 2*typeKeyBatch)
	typed := make(chan error, 1)
	go func() { typed <- m.TypeTextVM(vm.Name, long) }()
	time.Sleep(typeKeyBatch * typeKeyHold)
	if err := m.SendKeysVM(vm.Name, []string{"ret"}); err != nil {
		t.Fatalf("SendKeysVM while typing: %v", err)
	}
	if err := <-typed; err != nil {
		t.Fatalf("TypeTextVM long: %v", err)
	}
	env.mu.Lock()
	typedKeys = append([][]string(nil), env.qmpSentKeys...)
	env.mu.Unlock()
	if len(typedKeys) != len(long)+1 || typedKeys[len(long)][0] != "ret" {
		t.Fatalf("expected ret after %d characters, got %v", len(long), typedKeys)
	}
}

func TestVideoRecordingLifecycleAndAutoFinalizeOnStopAndDelete(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed; skipping video recording test")
	}

	m, env := newTestManager(t)
	env.mu.Lock()
	env.qmpScreendumpPPM = buildTestPPM(64, 48, 255, 0x20, 0x60, 0xa0)
	env.mu.Unlock()

	// 1. Standard StartRecording -> RecordingStatus -> StopRecording -> ListRecordings
	vm, err := m.CreateVM(model.CreateVMRequest{Name: "rec-vm", StartNow: true})
	if err != nil {
		t.Fatalf("CreateVM rec-vm: %v", err)
	}

	// Non-.mp4 output path and existing file overwrite must be rejected
	if _, err := m.StartRecording(vm.Name, filepath.Join(t.TempDir(), "not-video.txt"), 10); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for non-.mp4 recording path, got %v", err)
	}
	existingMP4 := filepath.Join(t.TempDir(), "exists.mp4")
	if err := os.WriteFile(existingMP4, []byte("existing"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := m.StartRecording(vm.Name, existingMP4, 10); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict overwriting existing recording path, got %v", err)
	}

	st, err := m.StartRecording(vm.Name, "", 10)
	if err != nil {
		t.Fatalf("StartRecording: %v", err)
	}
	if !st.Active || st.FPS != 10 || !strings.HasPrefix(st.Path, m.Config().RecordingsDir()) {
		t.Fatalf("unexpected initial recording status: %+v", st)
	}
	// Duplicate start while active fails with ErrConflict
	if _, err := m.StartRecording(vm.Name, "", 10); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict for duplicate StartRecording, got %v", err)
	}

	time.Sleep(150 * time.Millisecond)
	live := m.RecordingStatus(vm.Name)
	if !live.Active || live.Frames < 1 {
		t.Fatalf("expected active recording with >=1 frame, got %+v", live)
	}
	if _, err := m.ScreenshotVM(vm.Name); err != nil {
		t.Fatalf("ScreenshotVM while recording: %v", err)
	}
	if err := m.TypeTextVM(vm.Name, "hi"); err != nil {
		t.Fatalf("TypeTextVM while recording: %v", err)
	}

	done, err := m.StopRecording(vm.Name)
	if err != nil {
		t.Fatalf("StopRecording: %v", err)
	}
	if done.Active || done.Frames < 1 || done.SizeBytes <= 0 || done.FinishedAt == nil {
		t.Fatalf("unexpected finalized recording status: %+v", done)
	}
	verifyValidMP4(t, done.Path)

	listed, err := m.ListRecordings(vm.Name)
	if err != nil || len(listed) != 1 || listed[0].Path != done.Path {
		t.Fatalf("ListRecordings(%s) = %+v err=%v", vm.Name, listed, err)
	}

	// 2. CRITICAL: Ephemeral VM with active recording stopped via StopVM auto-finalizes complete MP4 BEFORE deletion!
	ephVM, err := m.CreateVM(model.CreateVMRequest{Name: "eph-rec", Ephemeral: true, StartNow: true})
	if err != nil {
		t.Fatalf("CreateVM eph-rec: %v", err)
	}
	customOut := filepath.Join(t.TempDir(), "evidence-stop.mp4")
	if _, err := m.StartRecording(ephVM.Name, customOut, 15); err != nil {
		t.Fatalf("StartRecording eph-rec: %v", err)
	}
	time.Sleep(120 * time.Millisecond)
	if _, err := m.StopVM(ephVM.Name, true); err != nil {
		t.Fatalf("StopVM eph-rec: %v", err)
	}
	verifyValidMP4(t, customOut)
	if cur := m.RecordingStatus(ephVM.Name); cur.Active || cur.SizeBytes <= 0 {
		t.Fatalf("expected finalized recording after StopVM, got %+v", cur)
	}

	// 3. CRITICAL: DeleteVM while recording is active auto-finalizes complete MP4 BEFORE deleting VM!
	delVM, err := m.CreateVM(model.CreateVMRequest{Name: "del-rec", StartNow: true})
	if err != nil {
		t.Fatalf("CreateVM del-rec: %v", err)
	}
	delOut := filepath.Join(t.TempDir(), "evidence-delete.mp4")
	if _, err := m.StartRecording(delVM.Name, delOut, 15); err != nil {
		t.Fatalf("StartRecording del-rec: %v", err)
	}
	time.Sleep(120 * time.Millisecond)
	if err := m.DeleteVM(delVM.Name); err != nil {
		t.Fatalf("DeleteVM del-rec: %v", err)
	}
	verifyValidMP4(t, delOut)
}

func verifyValidMP4(t *testing.T, path string) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read mp4 %s: %v", path, err)
	}
	if len(raw) < 32 {
		t.Fatalf("mp4 %s too small (%d bytes)", path, len(raw))
	}
	if !bytes.Contains(raw[:32], []byte("ftyp")) {
		t.Fatalf("mp4 %s missing ftyp box header", path)
	}
	if !bytes.Contains(raw, []byte("moov")) {
		t.Fatalf("mp4 %s missing moov atom (not finalized cleanly)", path)
	}
}
