package cli

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"text/tabwriter"
	"time"

	"omamox/internal/api"
	"omamox/internal/bootanim"
	"omamox/internal/config"
	"omamox/internal/manager"
	"omamox/internal/model"
	"omamox/internal/pty"
	"omamox/internal/qemu"
	"omamox/internal/sshkeys"
	"omamox/internal/web"
	"omamox/internal/ws"
)

// Version is overridden at build time via -ldflags "-X omamox/internal/cli.Version=...".
var Version = "dev"

type exitCodeError struct {
	code int
}

func (e exitCodeError) Error() string {
	return fmt.Sprintf("exit status %d", e.code)
}

// Run executes the Omamox CLI with args (excluding argv[0]) and returns an exit code.
func Run(args []string) int {
	if err := run(args); err != nil {
		var ec exitCodeError
		if errors.As(err, &ec) {
			return ec.code
		}
		fmt.Fprintf(os.Stderr, "omamox: %v\n", err)
		return 1
	}
	return 0
}

func run(args []string) error {
	cfg := config.Default()
	var hostOverride, addrOverride, tokenOverride string

	// Parse leading global flags before the subcommand.
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		switch {
		case args[0] == "-h" || args[0] == "--help":
			printRootUsage(os.Stdout)
			return nil
		case args[0] == "-v" || args[0] == "--version":
			fmt.Fprintf(os.Stdout, "omamox %s\n", Version)
			return nil
		case args[0] == "--host" && len(args) >= 2:
			hostOverride, args = args[1], args[2:]
		case strings.HasPrefix(args[0], "--host="):
			hostOverride, args = strings.TrimPrefix(args[0], "--host="), args[1:]
		case args[0] == "--addr" && len(args) >= 2:
			addrOverride, args = args[1], args[2:]
		case strings.HasPrefix(args[0], "--addr="):
			addrOverride, args = strings.TrimPrefix(args[0], "--addr="), args[1:]
		case args[0] == "--token" && len(args) >= 2:
			tokenOverride, args = args[1], args[2:]
		case strings.HasPrefix(args[0], "--token="):
			tokenOverride, args = strings.TrimPrefix(args[0], "--token="), args[1:]
		default:
			return fmt.Errorf("unknown global flag %q (run 'omamox --help')", args[0])
		}
	}

	if len(args) == 0 {
		printRootUsage(os.Stdout)
		return nil
	}

	cmd, rest := args[0], args[1:]

	// Local-only / host-config commands do not require resolving a remote host.
	switch cmd {
	case "help", "-h", "--help":
		printRootUsage(os.Stdout)
		return nil
	case "version", "-v", "--version":
		fmt.Fprintf(os.Stdout, "omamox %s\n", Version)
		return nil
	case "host", "hosts":
		return cmdHost(rest)
	case "token":
		return cmdToken(cfg, rest)
	case "systemd":
		return cmdSystemd(cfg, rest)
	case "fleet":
		return cmdFleet(cfg, hostOverride, addrOverride, tokenOverride, rest)
	case "agent", "agents":
		return cmdAgent(cfg, hostOverride, addrOverride, tokenOverride, rest)
	case "mcp":
		return cmdMCP(cfg, hostOverride, addrOverride, tokenOverride, rest)
	}

	effectiveAddr, effectiveToken, isRemote, err := resolveTargetHost(hostOverride, addrOverride, tokenOverride)
	if err != nil {
		return err
	}

	if !isRemote && !isRemoteAddr(effectiveAddr) && shouldAutoStartDaemon(cmd, rest) {
		if err := ensureLocalDaemonRunning(cfg); err != nil && !errors.Is(err, errDaemonUnitNotLoaded) {
			return err
		}
	}

	newClient := func() *api.Client {
		return api.NewClientWithToken(cfg, effectiveAddr, effectiveToken)
	}

	switch cmd {
	case "daemon", "serve":
		return cmdDaemon(cfg, addrOverride, tokenOverride, newClient, rest)
	case "open":
		return cmdOpen(cfg, effectiveAddr, effectiveToken, newClient, rest)
	case "panel-status":
		return cmdPanelStatus(cfg, effectiveAddr, newClient(), rest)
	case "new", "create":
		return cmdNew(newClient(), rest)
	case "run":
		return cmdRun(effectiveAddr, newClient(), rest)
	case "ls", "list":
		return cmdList(newClient(), rest)
	case "inspect", "show", "info":
		return cmdInspect(newClient(), rest)
	case "start":
		return cmdStart(newClient(), rest)
	case "kill", "restart", "reboot", "pause", "resume":
		if cmd == "reboot" {
			cmd = "restart"
		}
		return cmdLifecycle(newClient(), cmd, rest)
	case "stop":
		return cmdStop(newClient(), rest)
	case "rm", "delete":
		return cmdRemove(newClient(), rest)
	case "ssh":
		return cmdSSH(cfg, effectiveAddr, newClient(), rest)
	case "exec":
		return cmdExec(newClient(), rest)
	case "cp":
		return cmdCP(effectiveAddr, newClient(), rest)
	case "control", "gliff":
		return cmdControlWithRemote(newClient(), isRemote, rest)
	case "console":
		return cmdConsole(cfg, effectiveAddr, newClient(), rest)
	case "screen", "vnc", "desktop":
		return cmdScreen(newClient(), rest)
	case "screenshot":
		return cmdScreenshot(newClient(), rest)
	case "send-key", "send-keys":
		return cmdSendKey(newClient(), rest)
	case "type":
		return cmdTypeText(newClient(), rest)
	case "click":
		return cmdClick(newClient(), rest)
	case "mouse":
		return cmdMouse(newClient(), rest)
	case "wait":
		return cmdWait(newClient(), rest)
	case "file":
		return cmdFile(newClient(), rest)
	case "record":
		return cmdRecord(isRemote, newClient(), rest)
	case "snap", "snapshot":
		return cmdSnap(newClient(), rest)
	case "clone":
		return cmdClone(newClient(), rest)
	case "export":
		return cmdExport(newClient(), rest)
	case "import":
		return cmdImport(newClient(), rest)
	case "shutdown":
		return cmdShutdown(newClient(), rest)
	case "image", "images":
		return cmdImage(cfg, effectiveAddr, newClient(), rest)
	case "template", "templates":
		return cmdTemplate(newClient(), rest)
	case "recipe", "recipes":
		return cmdRecipe(newClient(), rest)
	case "defaults":
		return cmdDefaults(newClient(), rest)
	case "key", "ssh-key":
		return cmdKey(cfg, effectiveAddr, newClient(), rest)
	case "keys", "ssh-keys":
		return cmdKeys(newClient(), rest)
	case "tailscale", "tailnet":
		return cmdTailscale(newClient(), rest)
	case "pool":
		return cmdPool(newClient(), rest)
	case "logs":
		return cmdLogs(newClient(), rest)
	case "gpu", "gpus":
		return cmdGPU(effectiveAddr, newClient(), rest)
	case "doctor":
		return cmdDoctor(cfg, effectiveAddr, newClient(), rest)
	default:
		return fmt.Errorf("unknown command %q (run 'omamox --help')", cmd)
	}
}

func printRootUsage(w io.Writer) {
	fmt.Fprint(w, `omamox — Focused QEMU hypervisor & Web UI for Omarchy Tiny and Full Omarchy

Usage:
  omamox [--host name] [--addr host:port] [--token secret] <command> [arguments]

Instances:
  run [<name>] [--rm] [--control] [--record out.mp4]
                                          Launch (or claim warm), attach via SSH or Control
  new <name> [--full] [--size s|m|l] [--recipe r] [--isolate-network]
                                          Create a new Omarchy Tiny (default) or Full Omarchy VM
  ls [--json]                             List instances with live CPU %, RAM RSS, and endpoints
  start|stop|restart|rm <vm>              Control instance power state or delete an instance
  snap ls|create|restore|rm <vm> [s]      Manage live (RAM+disk) and offline snapshots
  clone <src>[@<snap>] <dst> [--start]    Clone an instance (or branch from a snapshot)
  export|import <vm|archive>              Export or import portable .tar.gz VM archives

Access, Agentic & Recording:
  ssh <vm> [--serial] [-- <cmd...>]       SSH into a VM (Tailscale SSH direct when pure/remote)
  control <vm> [--headless] [--print]     Control a VM's remote desktop via Gliff
  cp [-r] <src> <dst>                     Copy files to/from a VM (<vm>:<path>)
  screenshot <vm> [--out shot.png]        Capture live VM framebuffer PNG
  send-key|type <vm> <keys|text>          Inject QKeyCode chords or text into a VM
  click <vm> <x> <y> [--button ...]       Click (or --double) at screen coordinates
  mouse <vm> <action> ...                 Drive mouse (move|click|double-click|down|up|scroll|drag)
  wait <vm> [--for agent|running|ssh]     Wait until VM, guest agent, or SSH is ready
  file read|write <vm> <guest-path>       Read or write a file inside a running VM via QGA
  agent ls | <vm> [--agent id] [prompt]   List Omarchy agents or drive a VM with an AI agent
  record start|stop|status <vm>           Record VM display to H.264 MP4
  mcp [--vm <name>]                       Run built-in stdio MCP server for AI agents
  open [<vm>|--new] [--print]             Open the Web UI (auto-starts daemon & auto-unlocks)

Templates, Recipes, Fleet & Hypervisor:
  template ls|save|rm ...                 Manage reusable base disk templates
  recipe ls|show|save|pull|rm ...         Manage shareable Markdown VM recipes
  host ls|add|update|use|rm ...           Manage saved remote Omamox hosts
  fleet ls|exec|update [--all]            List, run commands, or update across hosts
  defaults [set ...]                      Inspect or set host-wide isolation & cloud-init defaults
  image ls|pull|update|import|seal|rm ... Manage base templates, updates & ISOs
  tailscale [status|set-oauth|set-key|set-prefix|serve]
                                          Configure Tailnet enrollment & Tailscale Serve HTTPS
  daemon [install|doctor|flags...]        Run the daemon, install systemd units, or check readiness
  gpu [ls]                                Inspect host GPUs, IOMMU groups, and VFIO readiness
  keys [ls|add|rm]                        Manage authorized SSH public keys injected into new VMs

Additional commands: inspect, logs, exec, console, screen, pool, key, token, shutdown, systemd, version.

Environment:
  OMAMOX_HOST                   Saved remote host name (from ~/.config/omamox/hosts.json)
  OMAMOX_LISTEN                 Daemon HTTP address (default 127.0.0.1:8090)
  OMAMOX_TOKEN                  TCP API token override (auto-generated into keys/api.token if unset)
  OMAMOX_ALLOW_HOSTS            Comma-separated extra allowed Host headers for TCP requests
  OMAMOX_ADDR                   Override daemon URL for CLI requests
  OMAMOX_DATA_DIR               Data directory (default ~/.local/share/omamox)
  OMAMOX_RUNTIME_DIR            Runtime sockets directory (default $XDG_RUNTIME_DIR/omamox)
  OMAMOX_TAILSCALE_AUTHKEY      Optional Tailscale auth key override for automatic VM Tailnet enrollment
  OMAMOX_TAILSCALE_OAUTH_SECRET Tailscale OAuth client secret read by 'omamox tailscale set-oauth'
`)
}

// --- Daemon, Open & Panel Status ---

func cmdDaemon(cfg config.Config, addrOverride, globalToken string, newClient func() *api.Client, args []string) error {
	if len(args) > 0 {
		switch args[0] {
		case "install":
			return cmdSystemd(cfg, args)
		case "doctor":
			return cmdDoctor(cfg, addrOverride, newClient(), args[1:])
		}
	}

	defaultTok := globalToken
	if defaultTok == "" {
		defaultTok = strings.TrimSpace(os.Getenv("OMAMOX_TOKEN"))
	}

	fs := flag.NewFlagSet("daemon", flag.ContinueOnError)
	fs.StringVar(&cfg.ListenAddr, "listen", cfg.ListenAddr, "HTTP listen address")
	fs.StringVar(&cfg.SocketPath, "socket", cfg.SocketPath, "Unix domain socket path")
	token := fs.String("token", defaultTok, "TCP API authentication token (auto-generated into keys/api.token if unset)")
	allowHosts := fs.String("allow-hosts", strings.TrimSpace(os.Getenv("OMAMOX_ALLOW_HOSTS")), "Comma-separated extra allowed Host headers for TCP API requests")
	if err := parseFlags(fs, args); err != nil {
		return err
	}

	lockFile, err := config.AcquireDaemonLock(cfg.DataDir)
	if err != nil {
		return err
	}
	defer lockFile.Close()

	tok := strings.TrimSpace(*token)
	tokenFromFile := false
	if tok == "" {
		tok, err = api.EnsureAPIToken(cfg.APITokenPath())
		if err != nil {
			return fmt.Errorf("ensure API token: %w", err)
		}
		tokenFromFile = true
	}

	mgr, err := manager.New(cfg)
	if err != nil {
		return fmt.Errorf("init manager: %w", err)
	}
	defer mgr.Close()

	mgr.StartAutoStartVMs()
	mgr.StartPoolManager()
	mgr.StartAutoImageUpdater()

	srv := api.NewServer(mgr, web.Handler())
	srv.SetToken(tok)
	if hosts := splitCSV(*allowHosts); len(hosts) > 0 {
		srv.SetAllowedHosts(hosts)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	host := mgr.HostInfo()
	key := mgr.SSHKeyInfo()
	uiURL := normalizeWebURL(cfg.ListenAddr)

	fmt.Printf("Omamox daemon ready\n")
	fmt.Printf("  Web UI:      %s\n", uiURL)
	fmt.Printf("  API Listen:  %s (token auth enabled)\n", cfg.ListenAddr)
	if tokenFromFile {
		fmt.Printf("  API Token:   run 'omamox token' to view (%s)\n", cfg.APITokenPath())
	} else {
		fmt.Printf("  API Token:   configured via --token / OMAMOX_TOKEN\n")
	}
	fmt.Printf("  Unix Socket: %s (local CLI, no token needed)\n", cfg.SocketPath)
	fmt.Printf("  Data Dir:    %s\n", cfg.DataDir)
	fmt.Printf("  KVM:         %v (%d cores)\n", host.KVM, host.CPUCores)
	if key.Fingerprint != "" {
		fmt.Printf("  SSH Key:     %s\n", key.Fingerprint)
	}
	fmt.Printf("  Press Ctrl+C to stop (running VMs continue uninterrupted).\n")

	return srv.ListenAndServe(ctx)
}

func cmdToken(cfg config.Config, args []string) error {
	fs := flag.NewFlagSet("token", flag.ContinueOnError)
	if err := parseFlags(fs, args); err != nil {
		return err
	}

	tok := strings.TrimSpace(os.Getenv("OMAMOX_TOKEN"))
	if tok == "" {
		raw, err := os.ReadFile(cfg.APITokenPath())
		if err != nil {
			if os.IsNotExist(err) {
				return fmt.Errorf("API token not found at %s (start the daemon first with 'omamox daemon')", cfg.APITokenPath())
			}
			return fmt.Errorf("read API token %s: %w", cfg.APITokenPath(), err)
		}
		tok = strings.TrimSpace(string(raw))
		if tok == "" {
			return fmt.Errorf("API token file %s is empty (restart the daemon to regenerate)", cfg.APITokenPath())
		}
	}

	fmt.Fprintln(os.Stdout, tok)
	if pty.IsTerminal(os.Stdout.Fd()) {
		fmt.Fprintf(os.Stderr, "\nPaste this token into the Omamox Web UI (%s) to unlock browser access.\n", normalizeWebURL(cfg.ListenAddr))
		fmt.Fprintf(os.Stderr, "Local CLI commands use %s and do not require a token.\n", cfg.SocketPath)
	}
	return nil
}

func resolveLocalAPIToken(cfg config.Config, globalToken string) string {
	if tok := strings.TrimSpace(globalToken); tok != "" {
		return tok
	}
	if tok := strings.TrimSpace(os.Getenv("OMAMOX_TOKEN")); tok != "" {
		return tok
	}
	if raw, err := os.ReadFile(cfg.APITokenPath()); err == nil {
		return strings.TrimSpace(string(raw))
	}
	return ""
}

func dialUnixSocketReady(sockPath string) bool {
	if sockPath == "" {
		return false
	}
	conn, err := net.DialTimeout("unix", sockPath, 150*time.Millisecond)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

func waitForDaemonSocket(sockPath string, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if dialUnixSocketReady(sockPath) {
			return true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return dialUnixSocketReady(sockPath)
}

var (
	errDaemonUnitNotLoaded = errors.New("omamox.service unit not loaded")
	daemonStartTimeout     = 4 * time.Second
	runSystemctlUser       = func(args ...string) (string, string, error) {
		sc, err := exec.LookPath("systemctl")
		if err != nil {
			return "", "", err
		}
		var stdout, stderr bytes.Buffer
		cmd := exec.Command(sc, append([]string{"--user"}, args...)...)
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		err = cmd.Run()
		return stdout.String(), stderr.String(), err
	}
)

func shouldAutoStartDaemon(cmd string, args []string) bool {
	for _, a := range args {
		if a == "--" {
			break
		}
		if a == "-h" || a == "--help" {
			return false
		}
	}
	switch cmd {
	case "daemon", "serve", "systemd", "panel-status", "stop", "shutdown",
		"version", "-v", "--version", "help", "-h", "--help",
		"host", "hosts", "token":
		return false
	case "open", "new", "create", "run", "ls", "list", "inspect", "show", "info",
		"start", "kill", "restart", "reboot", "pause", "resume", "rm", "delete",
		"ssh", "exec", "cp", "control", "gliff", "console", "screen", "vnc", "desktop",
		"screenshot", "send-key", "send-keys", "type", "click", "mouse", "wait",
		"file", "record", "snap", "snapshot", "clone", "export", "import",
		"image", "images", "template", "templates", "recipe", "recipes",
		"defaults", "key", "ssh-key", "keys", "ssh-keys",
		"tailscale", "tailnet", "pool", "logs", "gpu", "gpus", "doctor":
		return true
	default:
		return false
	}
}

func ensureLocalDaemonRunning(cfg config.Config) error {
	if dialUnixSocketReady(cfg.SocketPath) {
		return nil
	}
	if out, _, err := runSystemctlUser("show", "-p", "LoadState", "--value", "omamox.service"); err == nil && strings.TrimSpace(out) == "loaded" {
		if _, startErrOut, startErr := runSystemctlUser("enable", "--now", "omamox.service"); startErr != nil {
			if _, fbErrOut, fbErr := runSystemctlUser("start", "omamox.service"); fbErr != nil {
				msg := strings.TrimSpace(fbErrOut)
				if msg == "" {
					msg = strings.TrimSpace(startErrOut)
				}
				return fmt.Errorf("failed to start omamox.service: %s (%w)\nHint: start it manually with 'omamox daemon'", msg, fbErr)
			}
		}
		if waitForDaemonSocket(cfg.SocketPath, daemonStartTimeout) {
			return nil
		}
		return fmt.Errorf("started omamox.service, but daemon socket %s did not appear\nHint: run 'omamox daemon' or check 'systemctl --user status omamox.service'", cfg.SocketPath)
	}
	return fmt.Errorf("%w: omamox daemon is not running (socket %s unreachable)\nHint: start it with 'omamox daemon' or install the service with 'omamox daemon install'", errDaemonUnitNotLoaded, cfg.SocketPath)
}

func cmdOpen(cfg config.Config, addrOverride, globalToken string, newClient func() *api.Client, args []string) error {
	fs := flag.NewFlagSet("open", flag.ContinueOnError)
	openNew := fs.Bool("new", false, "Open directly to the New Instance modal")
	printOnly := fs.Bool("print", false, "Print the unlock URL instead of opening the browser")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 1 {
		return errors.New("usage: omamox open [vm] [--new] [--print]")
	}
	vmName := ""
	if fs.NArg() == 1 {
		vmName = strings.TrimSpace(fs.Arg(0))
	}
	if *openNew && vmName != "" {
		return errors.New("cannot specify both a VM name and --new")
	}

	if !isRemoteAddr(addrOverride) {
		if err := ensureLocalDaemonRunning(cfg); err != nil {
			return err
		}
	}

	client := newClient()
	webURL := client.WebURL()
	if !isRemoteAddr(addrOverride) {
		if st, err := client.AuthStatus(); err == nil && st.ListenAddr != "" {
			webURL = normalizeWebURL(st.ListenAddr)
		}
	}

	tok := resolveLocalAPIToken(cfg, globalToken)
	if tok == "" {
		return fmt.Errorf("API token not found at %s (start the daemon first with 'omamox daemon')", cfg.APITokenPath())
	}

	openURL := webURL + "/#unlock=" + url.PathEscape(tok)
	if *openNew {
		openURL += "&next=new"
	} else if vmName != "" {
		openURL += "&next=vm/" + url.PathEscape(vmName) + "/terminal"
	}

	if *printOnly {
		fmt.Fprintln(os.Stdout, openURL)
		return nil
	}

	if os.Getenv("WAYLAND_DISPLAY") != "" || os.Getenv("DISPLAY") != "" {
		if opener, err := exec.LookPath("xdg-open"); err == nil {
			if err := exec.Command(opener, openURL).Start(); err == nil {
				return nil
			}
		}
	}
	fmt.Fprintln(os.Stdout, openURL)
	return nil
}

type panelStatusPayload struct {
	DaemonRunning    bool              `json:"daemon_running"`
	VMs              []*model.VM       `json:"vms"`
	Pool             *model.PoolStatus `json:"pool,omitempty"`
	Host             *model.HostInfo   `json:"host,omitempty"`
	HasBaseImage     bool              `json:"has_base_image"`
	DefaultBaseImage string            `json:"default_base_image,omitempty"`
}

func pickDefaultBaseImage(imgs []*model.Image) string {
	var firstBase, firstTinyReady string
	for _, img := range imgs {
		if img == nil || img.Kind != model.ImageKindBase {
			continue
		}
		if img.Name == "base" {
			return "base"
		}
		if img.TinyReady && firstTinyReady == "" {
			firstTinyReady = img.Name
		}
		if firstBase == "" {
			firstBase = img.Name
		}
	}
	if firstTinyReady != "" {
		return firstTinyReady
	}
	return firstBase
}

func cmdPanelStatus(cfg config.Config, addrOverride string, client *api.Client, args []string) error {
	fs := flag.NewFlagSet("panel-status", flag.ContinueOnError)
	_ = fs.Bool("json", true, "Print JSON output (always enabled)")
	if err := parseFlags(fs, args); err != nil {
		return err
	}

	writeOffline := func() error {
		fmt.Fprintln(os.Stdout, `{"daemon_running":false}`)
		return nil
	}

	if !isRemoteAddr(addrOverride) && !dialUnixSocketReady(cfg.SocketPath) {
		return writeOffline()
	}

	var (
		wg      sync.WaitGroup
		vms     []*model.VM
		vmsErr  error
		pool    model.PoolStatus
		poolErr error
		host    model.HostInfo
		hostErr error
		imgs    []*model.Image
		imgsErr error
	)
	wg.Add(4)
	go func() { defer wg.Done(); vms, vmsErr = client.ListVMs() }()
	go func() { defer wg.Done(); pool, poolErr = client.PoolStatus() }()
	go func() { defer wg.Done(); host, hostErr = client.HostInfo() }()
	go func() { defer wg.Done(); imgs, imgsErr = client.ListImages() }()
	wg.Wait()

	if vmsErr != nil && poolErr != nil && hostErr != nil && imgsErr != nil {
		return writeOffline()
	}
	if vms == nil {
		vms = []*model.VM{}
	}

	payload := panelStatusPayload{
		DaemonRunning: true,
		VMs:           vms,
	}
	if poolErr == nil {
		payload.Pool = &pool
	}
	if hostErr == nil {
		payload.Host = &host
	}
	if imgsErr == nil {
		defaultBase := pickDefaultBaseImage(imgs)
		payload.DefaultBaseImage = defaultBase
		payload.HasBaseImage = defaultBase != ""
	}
	return json.NewEncoder(os.Stdout).Encode(payload)
}

func resolveModeFlags(fs *flag.FlagSet, modeVal string, full bool) (string, error) {
	modeSet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "mode" {
			modeSet = true
		}
	})
	m := strings.ToLower(strings.TrimSpace(modeVal))
	if m != "tiny" && m != "full" {
		return "", fmt.Errorf("invalid --mode %q (must be 'tiny' or 'full')", modeVal)
	}
	if full {
		if modeSet && m != "full" {
			return "", errors.New("cannot specify both --full and --mode tiny")
		}
		return "full", nil
	}
	return m, nil
}

func resolvePresetFlags(fs *flag.FlagSet, presetVal, sizeVal string) (string, error) {
	var presetSet, sizeSet bool
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "preset":
			presetSet = true
		case "size":
			sizeSet = true
		}
	})
	if presetSet && sizeSet {
		return "", errors.New("cannot specify both --size and --preset")
	}
	if !sizeSet {
		return presetVal, nil
	}
	switch strings.ToLower(strings.TrimSpace(sizeVal)) {
	case "n", "nano":
		return "nano", nil
	case "s", "small":
		return "small", nil
	case "m", "medium":
		return "medium", nil
	case "l", "large":
		return "large", nil
	default:
		return "", fmt.Errorf("invalid --size %q (expected s, m, or l)", sizeVal)
	}
}

// --- Instance Commands ---

func cmdNew(client *api.Client, args []string) error {
	fs := flag.NewFlagSet("new", flag.ContinueOnError)
	mode := fs.String("mode", "tiny", "Omarchy mode: tiny or full")
	full := fs.Bool("full", false, "Shortcut for --mode full (auto-enables 3D GPU when available)")
	preset := fs.String("preset", "small", "Hardware preset: nano, small, medium, large")
	size := fs.String("size", "", "Hardware size shortcut: s, m, l")
	image := fs.String("image", "", "Base image name")
	iso := fs.String("iso", "", "Installer ISO image name or local path")
	username := fs.String("user", config.DefaultUsername, "Default guest username")
	password := fs.String("password", "", "Guest user password")
	noPwless := fs.Bool("no-passwordless-login", false, "Disable passwordless auto-login")
	diskGB := fs.Int("disk", 0, "Disk size in GB (overrides preset)")
	vcpus := fs.Int("vcpus", 0, "vCPU count (overrides preset)")
	memMB := fs.Int("mem", 0, "Memory in MB (overrides preset)")
	netMode := fs.String("net", "user", "Network mode: user or bridge")
	bridge := fs.String("bridge", "", "Bridge interface name (when --net bridge)")
	sshKey := fs.String("ssh-key", "", "Extra SSH public key to authorize")
	autoStart := fs.Bool("auto-start", false, "Start VM automatically when daemon boots")
	ephemeral := fs.Bool("ephemeral", false, "Auto-delete instance when stopped")
	fs.BoolVar(ephemeral, "disposable", false, "Alias for --ephemeral")
	gpu := fs.Bool("gpu", false, "Enable 3D GPU acceleration via virtio-gpu-gl")
	noStart := fs.Bool("no-start", false, "Create VM without starting it")
	noUEFI := fs.Bool("no-uefi", false, "Disable OVMF UEFI firmware")
	tsEnable := fs.Bool("tailscale", false, "Auto-join Tailnet on first boot (default ON when auth key is configured)")
	noTailscale := fs.Bool("no-tailscale", false, "Disable automatic Tailnet enrollment for this VM")
	tsKey := fs.String("tailscale-key", "", "Per-VM Tailscale auth key override (never persisted in state.json)")
	tsTags := fs.String("tailscale-tags", "", "Comma-separated Tailscale ACL tags (e.g. tag:omarchy,tag:dev)")
	noTSSSH := fs.Bool("no-tailscale-ssh", false, "Disable Tailscale SSH (--ssh) for this VM")
	wait := fs.Bool("wait", false, "Wait until the VM's SSH server is accepting connections")
	waitTimeout := fs.Duration("wait-timeout", 30*time.Second, "Maximum time to wait for SSH readiness")
	notes := fs.String("notes", "", "Optional notes")
	asJSON := fs.Bool("json", false, "Print JSON output")
	devBoxFlags := addDevBoxCreateFlags(fs)
	winFlags := addWindowsCreateFlags(fs)

	var sharesRaw, portsRaw stringSliceFlag
	fs.Var(&sharesRaw, "share", "Host share mount [tag:]/host/path[:ro] (repeatable)")
	fs.Var(&portsRaw, "port", "Port forward [proto:]hostPort:guestPort (repeatable)")

	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("usage: omamox new <name> [--full] [--size s|m|l] [--image base] [--recipe name|file.md] [--iso path] [--share path]")
	}

	m, err := resolveModeFlags(fs, *mode, *full)
	if err != nil {
		return err
	}
	presetVal := ""
	if flagWasSet(fs, "preset", "size") {
		presetVal, err = resolvePresetFlags(fs, *preset, *size)
		if err != nil {
			return err
		}
	}
	if *tsEnable && *noTailscale {
		return errors.New("cannot specify both --tailscale and --no-tailscale")
	}

	shares, err := parseShares(sharesRaw)
	if err != nil {
		return err
	}
	ports, err := parsePorts(portsRaw)
	if err != nil {
		return err
	}

	isoVal := strings.TrimSpace(*iso)
	if isoVal != "" {
		isoVal = expandHome(isoVal)
		if _, statErr := os.Stat(isoVal); statErr == nil {
			if abs, absErr := filepath.Abs(isoVal); absErr == nil {
				isoVal = abs
			}
		}
	}

	pwless := !*noPwless
	req := model.CreateVMRequest{
		Name:              fs.Arg(0),
		Mode:              m,
		Preset:            presetVal,
		Image:             *image,
		ISO:               isoVal,
		VCPUs:             *vcpus,
		MemoryMB:          *memMB,
		DiskGB:            *diskGB,
		NetworkMode:       *netMode,
		BridgeName:        *bridge,
		PortForwards:      ports,
		Shares:            shares,
		SSHPublicKey:      *sshKey,
		Username:          *username,
		Password:          *password,
		PasswordlessLogin: &pwless,
		TailscaleTags:     strings.TrimSpace(*tsTags),
		TailscaleAuthKey:  strings.TrimSpace(*tsKey),
		AutoStart:         *autoStart,
		Ephemeral:         *ephemeral,
		GPUAccel:          *gpu,
		StartNow:          !*noStart,
		Notes:             *notes,
	}
	hasRecipe, err := applyDevBoxCreateFlags(fs, devBoxFlags, &req)
	if err != nil {
		return err
	}
	if err := applyWindowsCreateFlags(winFlags, &req); err != nil {
		return err
	}
	if hasRecipe {
		if !flagWasSet(fs, "preset", "size") {
			req.Preset = ""
		}
		if !flagWasSet(fs, "mode", "full") {
			req.Mode = ""
		}
	}
	if *tsEnable {
		t := true
		req.Tailscale = &t
	} else if *noTailscale {
		f := false
		req.Tailscale = &f
	}
	if *noTSSSH {
		f := false
		req.TailscaleSSH = &f
	}
	if *noUEFI {
		f := false
		req.UEFI = &f
	}

	startedAt := time.Now()
	vm, err := client.CreateVM(req)
	if err != nil {
		return err
	}
	elapsed := time.Since(startedAt)
	if *asJSON {
		if *wait && !*noStart {
			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			if err := waitForVMSSH(ctx, client, vm, *waitTimeout, true); err != nil {
				return err
			}
			if latest, err := client.GetVM(vm.Name); err == nil {
				vm = latest
			}
		}
		return printJSON(vm)
	}

	if vm.ClaimedFromPool {
		fmt.Printf("Claimed warm %s (%s, %s, %d vCPU / %d MB / %d GB) from standby pool in %s\n",
			vm.Name, vmMode(vm), vm.Preset, vm.VCPUs, vm.MemoryMB, vm.DiskGB, formatDuration(elapsed))
	} else if vm.State == model.StateRunning {
		fmt.Printf("Created and started %s (%s, %s, %d vCPU / %d MB / %d GB) in %s\n",
			vm.Name, vmMode(vm), vm.Preset, vm.VCPUs, vm.MemoryMB, vm.DiskGB, formatDuration(elapsed))
	} else {
		fmt.Printf("Created %s (%s, %s, %d vCPU / %d MB / %d GB) in %s — state: %s\n",
			vm.Name, vmMode(vm), vm.Preset, vm.VCPUs, vm.MemoryMB, vm.DiskGB, formatDuration(elapsed), vm.State)
	}
	if vm.LastError != "" {
		fmt.Fprintf(os.Stderr, "  Warning: %s\n", vm.LastError)
	}
	fmt.Printf("  SSH:     omamox ssh %s  (ssh omamox-%s)\n", vm.Name, vm.Name)
	fmt.Printf("  Control: omamox control %s\n", vm.Name)
	if vm.Tailscale {
		details := "ssh: on"
		if !vm.TailscaleSSH {
			details = "ssh: off"
		}
		if vm.TailscaleTags != "" {
			details += ", tags: " + vm.TailscaleTags
		}
		fmt.Printf("  Tailnet: auto-enrolling on first boot (%s)\n", details)
	}
	fmt.Printf("  Web UI: %s/#vm/%s/terminal\n", client.WebURL(), url.PathEscape(vm.Name))

	if *wait && !*noStart {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return waitForVMSSH(ctx, client, vm, *waitTimeout, false)
	}
	return nil
}

func randomScratchName(prefix string) string {
	var b [3]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%s-%d", prefix, time.Now().Unix()%100000)
	}
	return prefix + "-" + hex.EncodeToString(b[:])
}

func splitDoubleDash(args []string) (before, after []string, hasDash bool) {
	for i, a := range args {
		if a == "--" {
			return args[:i], args[i+1:], true
		}
	}
	return args, nil, false
}

func cmdRun(addrOverride string, client *api.Client, args []string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return cmdRunWithContext(ctx, addrOverride, client, args)
}

var runVMGliffForeground = runGliffForegroundCmd

func runGliffForegroundCmd(ctx context.Context, info *model.GliffInfo, headless bool) error {
	gliffBin, err := exec.LookPath("gliff")
	if err != nil {
		return errors.New("gliff binary not found in PATH (install gliff or run without --control for SSH)")
	}
	gliffArgs := []string{info.SSHAlias}
	if headless {
		gliffArgs = []string{"--headless", info.SSHAlias}
	}
	cmd := exec.CommandContext(ctx, gliffBin, gliffArgs...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return exitCodeError{code: exitErr.ExitCode()}
		}
		return err
	}
	return nil
}

func cmdRunWithContext(ctx context.Context, addrOverride string, client *api.Client, args []string) error {
	before, extraCmd, _ := splitDoubleDash(args)

	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	rm := fs.Bool("rm", false, "Disposable scratch VM: auto-delete on exit")
	fs.BoolVar(rm, "disposable", false, "Alias for --rm")
	mode := fs.String("mode", "tiny", "Omarchy mode: tiny or full")
	full := fs.Bool("full", false, "Shortcut for --mode full (auto-enables 3D GPU when available)")
	preset := fs.String("preset", "small", "Hardware preset: nano, small, medium, large")
	size := fs.String("size", "", "Hardware size shortcut: s, m, l")
	image := fs.String("image", "", "Base image name (defaults to 'base' if available)")
	gpu := fs.Bool("gpu", false, "Enable 3D GPU acceleration via virtio-gpu-gl")
	var useControl bool
	fs.BoolVar(&useControl, "control", false, "Control the VM's remote desktop via Gliff instead of SSH")
	fs.BoolVar(&useControl, "gliff", false, "Alias for --control")
	headless := fs.Bool("headless", false, "Stream desktop in headless private virtual display mode via Gliff")
	username := fs.String("user", config.DefaultUsername, "Guest username")
	waitTimeout := fs.Duration("wait-timeout", 60*time.Second, "Maximum time to wait for SSH readiness")
	recordOut := fs.String("record", "", "Record VM display to an .mp4 file while running")
	recordFPS := fs.Int("record-fps", 10, "Recording frame rate (1..30) when --record is set")
	devBoxFlags := addDevBoxCreateFlags(fs)
	winFlags := addWindowsCreateFlags(fs)
	if err := parseFlags(fs, before); err != nil {
		return err
	}

	m, err := resolveModeFlags(fs, *mode, *full)
	if err != nil {
		return err
	}
	presetVal := ""
	if flagWasSet(fs, "preset", "size") {
		presetVal, err = resolvePresetFlags(fs, *preset, *size)
		if err != nil {
			return err
		}
	}
	remote := isRemoteAddr(addrOverride)

	name := ""
	if fs.NArg() >= 1 {
		name = strings.TrimSpace(fs.Arg(0))
	}
	if name == "" && !*rm {
		name = randomScratchName("run")
	}

	imgName := strings.TrimSpace(*image)
	if imgName == "" && !*winFlags.windows {
		if imgs, err := client.ListImages(); err == nil {
			imgName = pickDefaultBaseImage(imgs)
		}
	}

	pwless := true
	createReq := model.CreateVMRequest{
		Name:              name,
		Mode:              m,
		Preset:            presetVal,
		Image:             imgName,
		Username:          *username,
		PasswordlessLogin: &pwless,
		Ephemeral:         *rm,
		GPUAccel:          *gpu,
		StartNow:          true,
	}
	hasRecipe, err := applyDevBoxCreateFlags(fs, devBoxFlags, &createReq)
	if err != nil {
		return err
	}
	if err := applyWindowsCreateFlags(winFlags, &createReq); err != nil {
		return err
	}
	if hasRecipe {
		if !flagWasSet(fs, "preset", "size") {
			createReq.Preset = ""
		}
		if !flagWasSet(fs, "mode", "full") {
			createReq.Mode = ""
		}
	}
	if strings.TrimSpace(createReq.Image) == "" && strings.TrimSpace(createReq.ISO) == "" && !hasRecipe && !*winFlags.windows {
		return errors.New("no base image installed — pull Omarchy Cloud first with: omamox image pull omarchy-cloud")
	}

	startedAt := time.Now()
	vm, err := client.CreateVM(createReq)
	if err != nil {
		return err
	}

	elapsed := time.Since(startedAt)
	if vm.ClaimedFromPool {
		fmt.Fprintf(os.Stderr, "Claimed warm %s from standby pool in %s\n", vm.Name, formatDuration(elapsed))
	} else {
		fmt.Fprintf(os.Stderr, "Started %s (%s, %s) in %s\n", vm.Name, vmMode(vm), vm.Preset, formatDuration(elapsed))
	}

	var recordingActive bool
	var stopRecOnce sync.Once
	stopRecording := func() {
		if !recordingActive {
			return
		}
		stopRecOnce.Do(func() {
			if st, serr := client.StopRecording(vm.Name); serr == nil {
				fmt.Fprintf(os.Stderr, "Saved recording: %s (%s, %d frames)\n", st.Path, formatBytes(uint64(max(st.SizeBytes, 0))), st.Frames)
			} else {
				fmt.Fprintf(os.Stderr, "Warning: failed to finalize recording for %s: %v\n", vm.Name, serr)
			}
		})
	}

	var cleanupOnce sync.Once
	cleanup := func(forceFirst bool) {
		stopRecording()
		if !*rm {
			return
		}
		cleanupOnce.Do(func() {
			if forceFirst {
				_, _ = client.StopVM(vm.Name, true)
			} else {
				_, _ = client.StopVM(vm.Name, false)
			}
			// If still present (e.g. graceful timed out or backend didn't auto-delete), ensure clean removal.
			if _, err := client.GetVM(vm.Name); err == nil {
				if !forceFirst {
					_, _ = client.StopVM(vm.Name, true)
				}
				_ = client.DeleteVM(vm.Name)
			}
			fmt.Fprintf(os.Stderr, "Cleaned up ephemeral instance %s\n", vm.Name)
		})
	}

	if recPath := strings.TrimSpace(*recordOut); recPath != "" {
		if !remote {
			recPath = expandHome(recPath)
			if abs, aerr := filepath.Abs(recPath); aerr == nil {
				recPath = abs
			}
		}
		st, rerr := client.StartRecording(vm.Name, recPath, *recordFPS)
		if rerr != nil {
			cleanup(true)
			return fmt.Errorf("start recording: %w", rerr)
		}
		recordingActive = true
		fmt.Fprintf(os.Stderr, "Recording %s -> %s (%d fps)\n", vm.Name, st.Path, st.FPS)
	}

	stopAnim := func() {}
	if st, serr := client.SSHReady(vm.Name); serr != nil || !st.Ready {
		stopAnim = startBootAnim(fmt.Sprintf("Waiting for %s to boot", vm.Name))
	}
	waitErr := waitForVMSSH(ctx, client, vm, *waitTimeout, true)
	stopAnim()
	if waitErr != nil {
		cleanup(true)
		if errors.Is(waitErr, context.Canceled) {
			return exitCodeError{code: 130}
		}
		return waitErr
	}
	if latest, err := client.GetVM(vm.Name); err == nil {
		vm = latest
	}

	if useControl {
		if target, wantDirect := tailscaleTarget(vm, remote); wantDirect && target != "" {
			info := &model.GliffInfo{
				SSHAlias: target,
				Command:  "gliff " + target,
			}
			fmt.Printf("Controlling %s via Gliff (%s)\n", vm.Name, info.SSHAlias)
			runErr := runVMGliffForeground(ctx, info, *headless)
			cleanup(ctx.Err() != nil || runErr != nil)
			if ctx.Err() != nil {
				return exitCodeError{code: 130}
			}
			return runErr
		}
		if *rm && !remote {
			info, err := client.GliffInfo(vm.Name)
			if err != nil {
				cleanup(true)
				return err
			}
			fmt.Printf("Controlling %s via Gliff (%s)\n", vm.Name, info.SSHAlias)
			runErr := runVMGliffForeground(ctx, info, *headless)
			cleanup(ctx.Err() != nil || runErr != nil)
			if ctx.Err() != nil {
				return exitCodeError{code: 130}
			}
			return runErr
		}

		info, err := client.LaunchGliff(vm.Name, *headless)
		if err != nil {
			cleanup(true)
			return err
		}
		if info.Launched {
			fmt.Printf("Controlling %s via Gliff (%s)\n", vm.Name, info.SSHAlias)
		} else if !info.GliffAvailable {
			fmt.Printf("Gliff is not installed locally. Run from a machine with Gliff:\n  %s\n", info.Command)
		} else {
			fmt.Printf("Control command: %s\n", info.Command)
		}
		stopRecording()
		if *rm {
			fmt.Fprintf(os.Stderr, "Note: ephemeral instance %s will auto-delete when stopped.\n", vm.Name)
		}
		return nil
	}

	runErr := runVMSSH(ctx, remote, client, vm, extraCmd)
	cleanup(ctx.Err() != nil || runErr != nil)
	if ctx.Err() != nil {
		return exitCodeError{code: 130}
	}
	return runErr
}

func cmdList(client *api.Client, args []string) error {
	fs := flag.NewFlagSet("ls", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "Print JSON output")
	if err := parseFlags(fs, args); err != nil {
		return err
	}

	vms, err := client.ListVMs()
	if err != nil {
		return err
	}
	if *asJSON {
		return printJSON(vms)
	}
	if len(vms) == 0 {
		fmt.Println("No instances yet. Create one with: omamox new dev1 --mode tiny --image base")
		return nil
	}

	tw := newTabWriter()
	fmt.Fprintln(tw, "NAME\tMODE\tSTATE\tUSAGE\tIP/SSH\tTAILNET\tUPTIME")
	for _, vm := range vms {
		displayName := vm.Name
		if vm.Ephemeral {
			displayName += " [scratch]"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			displayName, vmMode(vm), vm.State,
			vmUsageCol(vm),
			vmEndpoint(vm), vmTailnetCol(vm), vmUptime(vm),
		)
	}
	return tw.Flush()
}

func cmdInspect(client *api.Client, args []string) error {
	fs := flag.NewFlagSet("inspect", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "Print JSON output")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return errors.New("usage: omamox inspect <name>")
	}

	vm, err := client.GetVM(fs.Arg(0))
	if err != nil {
		return err
	}
	if *asJSON {
		return printJSON(vm)
	}

	fmt.Printf("Name:               %s\n", vm.Name)
	fmt.Printf("Mode:               %s\n", vmMode(vm))
	fmt.Printf("State:              %s", vm.State)
	if vm.PID > 0 {
		fmt.Printf(" (PID %d)", vm.PID)
	}
	fmt.Println()
	fmt.Printf("Preset:             %s (%d vCPU, %d MB RAM, %d GB disk)\n", vm.Preset, vm.VCPUs, vm.MemoryMB, vm.DiskGB)
	if vm.State == model.StateRunning && (vm.MemRSSBytes > 0 || vm.CPUPercent > 0) {
		fmt.Printf("Live Usage:         %s / %s RAM (%.1f%% CPU)\n", formatCompactMem(vm.MemRSSBytes), formatCompactMemMB(vm.MemoryMB), vm.CPUPercent)
	}
	if vm.Ephemeral {
		fmt.Printf("Ephemeral:          yes (auto-deletes on stop)\n")
	}
	if vm.GPUAccel {
		fmt.Printf("GPU Accel:          enabled (virtio-gpu-gl)\n")
	}
	if vm.Windows {
		fmt.Printf("Windows Profile:    enabled (Hyper-V enlightenments, localtime RTC)\n")
	}
	if vm.TPM {
		fmt.Printf("TPM 2.0:            enabled (swtpm)\n")
	}
	if vm.SecureBoot {
		fmt.Printf("Secure Boot:        enabled (UEFI SMM)\n")
	}
	if vm.VirtIOWinISO != "" {
		fmt.Printf("VirtIO ISO:         %s\n", vm.VirtIOWinISO)
	}
	if len(vm.PCIDevices) > 0 {
		fmt.Printf("PCI Passthrough:    %s\n", strings.Join(vm.PCIDevices, ", "))
	}
	if vm.LookingGlassMB > 0 {
		fmt.Printf("Looking Glass:      %d MB (/dev/shm/omamox-lg-%s)\n", vm.LookingGlassMB, vm.EffectiveRuntimeName())
	}
	if vm.Arch != "" {
		fmt.Printf("Architecture:       %s\n", vm.Arch)
	}
	if vm.Image != "" {
		fmt.Printf("Base Image:         %s\n", vm.Image)
	}
	if vm.ISO != "" {
		fmt.Printf("ISO:                %s\n", vm.ISO)
	}
	fmt.Printf("User:               %s (passwordless login: %v, password set: %v)\n", vm.Username, vm.PasswordlessLogin, vm.PasswordSet)
	fmt.Printf("Network:            %s (%s)\n", vm.NetworkMode, vmEndpoint(vm))
	if vm.Tailscale || vm.TailscaleIP != "" || vm.TailscaleDNS != "" {
		tsTarget := vm.TailscaleDNS
		if tsTarget == "" {
			tsTarget = vm.TailscaleIP
		}
		switch {
		case vm.TailscaleIP != "" && vm.TailscaleDNS != "":
			fmt.Printf("Tailnet:            %s (%s)\n", vm.TailscaleIP, vm.TailscaleDNS)
		case vm.TailscaleIP != "":
			fmt.Printf("Tailnet:            %s\n", vm.TailscaleIP)
		case vm.Tailscale:
			fmt.Printf("Tailnet:            enabled (waiting for guest Tailscale IP)\n")
		}
		if vm.Tailscale {
			extra := fmt.Sprintf("ssh=%v", vm.TailscaleSSH)
			if vm.TailscaleTags != "" {
				extra += ", tags=" + vm.TailscaleTags
			}
			fmt.Printf("Tailnet Config:     %s\n", extra)
		}
		if tsTarget != "" {
			user := vm.Username
			if user == "" {
				user = config.DefaultUsername
			}
			fmt.Printf("Tailnet Gliff:      gliff %s@%s\n", user, tsTarget)
		}
	}
	fmt.Printf("SSH Alias:          omamox-%s\n", vm.Name)
	fmt.Printf("Control:            omamox control %s\n", vm.Name)
	if vm.DiskActual > 0 {
		fmt.Printf("Disk Usage:         %s actual / %s virtual\n", formatBytes(uint64(vm.DiskActual)), formatBytes(uint64(vm.DiskVirtual)))
	}
	if len(vm.Shares) > 0 {
		parts := make([]string, 0, len(vm.Shares))
		for _, s := range vm.Shares {
			ro := ""
			if s.ReadOnly {
				ro = ":ro"
			}
			parts = append(parts, fmt.Sprintf("%s=%s%s", s.Tag, s.HostPath, ro))
		}
		fmt.Printf("Shares (9p):        %s\n", strings.Join(parts, ", "))
	}
	if len(vm.PortForwards) > 0 {
		parts := make([]string, 0, len(vm.PortForwards))
		for _, pf := range vm.PortForwards {
			parts = append(parts, fmt.Sprintf("%s:%d->%d", pf.Protocol, pf.HostPort, pf.GuestPort))
		}
		fmt.Printf("Port Forwards:      %s\n", strings.Join(parts, ", "))
	}
	if vm.Notes != "" {
		fmt.Printf("Notes:              %s\n", vm.Notes)
	}
	if vm.LastError != "" {
		fmt.Printf("Last Error:         %s\n", vm.LastError)
	}
	fmt.Printf("Uptime:             %s\n", vmUptime(vm))
	return nil
}

func cmdStart(client *api.Client, args []string) error {
	fs := flag.NewFlagSet("start", flag.ContinueOnError)
	wait := fs.Bool("wait", false, "Wait until the VM's SSH server is accepting connections")
	waitTimeout := fs.Duration("wait-timeout", 30*time.Second, "Maximum time to wait for SSH readiness")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("usage: omamox start <name> [--wait] [--wait-timeout 30s]")
	}
	startedAt := time.Now()
	vm, err := client.StartVM(fs.Arg(0))
	if err != nil {
		return err
	}
	fmt.Printf("Started %s in %s (%s)\n", vm.Name, formatDuration(time.Since(startedAt)), vm.State)
	if *wait {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return waitForVMSSH(ctx, client, vm, *waitTimeout, false)
	}
	return nil
}

func cmdLifecycle(client *api.Client, action string, args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("usage: omamox %s <name>", action)
	}
	name := args[0]
	actions := map[string]func(string) (*model.VM, error){
		"kill":    func(n string) (*model.VM, error) { return client.StopVM(n, true) },
		"restart": client.RestartVM,
		"pause":   client.PauseVM,
		"resume":  client.ResumeVM,
	}
	vm, err := actions[action](name)
	if err != nil {
		return err
	}
	fmt.Printf("%s: %s\n", vm.Name, vm.State)
	return nil
}

func cmdStop(client *api.Client, args []string) error {
	fs := flag.NewFlagSet("stop", flag.ContinueOnError)
	force := fs.Bool("force", false, "Force immediate power off")
	fs.BoolVar(force, "f", false, "Force immediate power off")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("usage: omamox stop <name> [--force]")
	}
	vm, err := client.StopVM(fs.Arg(0), *force)
	if err != nil {
		return err
	}
	fmt.Printf("%s: %s\n", vm.Name, vm.State)
	return nil
}

func cmdRemove(client *api.Client, args []string) error {
	fs := flag.NewFlagSet("rm", flag.ContinueOnError)
	force := fs.Bool("force", false, "Force stop if running before deleting")
	fs.BoolVar(force, "f", false, "Force stop if running before deleting")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("usage: omamox rm <name> [--force]")
	}
	name := fs.Arg(0)

	vm, err := client.GetVM(name)
	if err != nil {
		return err
	}
	if (vm.State == model.StateRunning || vm.State == model.StatePaused || vm.State == model.StateStarting) && !*force {
		return fmt.Errorf("instance %q is %s (stop it first with 'omamox stop %s' or pass --force)", name, vm.State, name)
	}
	if *force {
		_, _ = client.StopVM(name, true)
	}
	if err := client.DeleteVM(name); err != nil {
		return err
	}
	fmt.Printf("Removed %s\n", name)
	return nil
}

// --- Access & Desktop Commands ---

func cmdSSH(cfg config.Config, addrOverride string, client *api.Client, args []string) error {
	if len(args) < 1 {
		return errors.New("usage: omamox ssh <name> [--serial] [-- <command...>]")
	}

	var serial bool
	var name string
	var extra []string
	switch {
	case args[0] == "--serial":
		serial = true
		if len(args) < 2 {
			return errors.New("usage: omamox ssh --serial <name>")
		}
		name = args[1]
		extra = args[2:]
	case len(args) >= 2 && args[1] == "--serial":
		serial = true
		name = args[0]
		extra = args[2:]
	default:
		name = args[0]
		extra = args[1:]
	}

	if serial {
		if len(extra) > 0 {
			return errors.New("cannot pass remote command arguments with --serial")
		}
		return cmdConsole(cfg, addrOverride, client, []string{name})
	}

	if len(extra) > 0 && extra[0] == "--" {
		extra = extra[1:]
	}

	remote := isRemoteAddr(addrOverride)
	vm, err := client.GetVM(name)
	if err != nil {
		if remote {
			return fmt.Errorf("omamox ssh cannot reach remote VM %q (%v); connect directly with 'ssh <user>@<tailnet-dns>' or use the Web UI Terminal", name, err)
		}
		return err
	}
	if vm.State != model.StateRunning && vm.State != model.StateStarting {
		return fmt.Errorf("instance %q is %s (start it first with: omamox start %s)", vm.Name, vm.State, vm.Name)
	}
	if _, wantDirect := tailscaleTarget(vm, remote); !wantDirect && vm.NetworkMode == "bridge" && len(vm.GuestIPs) == 0 {
		return fmt.Errorf("guest IP for bridge-mode instance %q not yet reported by qemu-guest-agent (wait a few seconds or run 'omamox ssh --serial %s')", vm.Name, vm.Name)
	}
	return runVMSSH(context.Background(), remote, client, vm, extra)
}

func runVMSSH(ctx context.Context, isRemote bool, client *api.Client, vm *model.VM, extra []string) error {
	if target, wantDirect := tailscaleTarget(vm, isRemote); wantDirect {
		if target == "" {
			if isRemote {
				return fmt.Errorf("remote instance %q has no Tailscale address yet; connect directly with 'ssh <user>@<tailnet-dns>' or use the Web UI Terminal", vm.Name)
			}
			return fmt.Errorf("instance %q has no Tailscale address yet; connect via Web UI Terminal or wait for Tailscale enrollment", vm.Name)
		}
		return runDirectTailscaleSSH(ctx, target, extra)
	}
	keyInfo, err := client.SSHKeyInfo()
	if err != nil {
		return err
	}
	if vm.NetworkMode != "bridge" && vm.SSHPort > 0 {
		if err := waitForLocalSSHReady(ctx, client, vm); err != nil {
			return err
		}
	}
	sshBin, err := exec.LookPath("ssh")
	if err != nil {
		return errors.New("ssh binary not found (install with: sudo pacman -S openssh)")
	}

	var sshArgs []string
	if len(extra) == 0 && pty.IsTerminal(os.Stdin.Fd()) {
		sshArgs = append(sshArgs, "-tt")
	}
	if keyInfo.SSHConfigPath != "" {
		sshArgs = append(sshArgs, "-F", keyInfo.SSHConfigPath)
	}
	sshArgs = append(sshArgs,
		"-o", "ServerAliveInterval=15",
		"-o", "ServerAliveCountMax=3",
		"omamox-"+vm.Name,
	)
	sshArgs = append(sshArgs, extra...)

	cmd := exec.CommandContext(ctx, sshBin, sshArgs...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return exitCodeError{code: exitErr.ExitCode()}
		}
		return err
	}
	return nil
}

func startBootAnim(label string) func() {
	if !pty.IsTerminal(os.Stderr.Fd()) {
		return func() {}
	}
	stopCh := make(chan struct{})
	done := make(chan struct{})
	start := time.Now()
	_, _ = os.Stderr.WriteString(bootanim.EnterAltScreen)
	go func() {
		defer close(done)
		ticker := time.NewTicker(60 * time.Millisecond)
		defer ticker.Stop()
		frame := 0
		render := func() {
			cols, rows, err := pty.GetSize(os.Stderr.Fd())
			if err != nil {
				cols, rows = 80, 24
			}
			_, _ = os.Stderr.WriteString(bootanim.RenderFrame(label, time.Since(start), frame, int(cols), int(rows)))
			frame++
		}
		render()
		for {
			select {
			case <-stopCh:
				return
			case <-ticker.C:
				render()
			}
		}
	}()
	var once sync.Once
	return func() {
		once.Do(func() {
			close(stopCh)
			<-done
			_, _ = os.Stderr.WriteString(bootanim.LeaveAltScreen)
		})
	}
}

func waitForLocalSSHReady(ctx context.Context, client *api.Client, vm *model.VM) error {
	addr := fmt.Sprintf("127.0.0.1:%d", vm.SSHPort)
	if api.ProbeSSHReady(addr, 1500*time.Millisecond) {
		return nil
	}

	stopAnim := startBootAnim(fmt.Sprintf("Waiting for %s to boot", vm.Name))
	defer stopAnim()

	waitWindow := 60 * time.Second
	if vm.StartedAt != nil && time.Since(*vm.StartedAt) > 90*time.Second {
		waitWindow = 5 * time.Second
	}
	deadline := time.Now().Add(waitWindow)
	lastStateCheck := time.Now()
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if api.ProbeSSHReady(addr, 1500*time.Millisecond) {
			return nil
		}
		if client != nil && time.Since(lastStateCheck) >= 3*time.Second {
			lastStateCheck = time.Now()
			if cur, err := client.GetVM(vm.Name); err == nil && cur.State != model.StateRunning && cur.State != model.StateStarting {
				return fmt.Errorf("instance %q stopped while waiting for SSH (state=%s)", vm.Name, cur.State)
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(400 * time.Millisecond):
		}
	}
	return fmt.Errorf("timed out waiting for SSH on %q (try: omamox ssh --serial %s)", vm.Name, vm.Name)
}

func cmdExec(client *api.Client, args []string) error {
	fs := flag.NewFlagSet("exec", flag.ContinueOnError)
	timeoutSec := fs.Int("timeout", 30, "Command timeout in seconds (1..300)")
	asJSON := fs.Bool("json", false, "Print JSON output")

	var vmName string
	var cmdArgs []string
	if before, after, hasDash := splitDoubleDash(args); hasDash {
		if err := parseFlags(fs, before); err != nil {
			return err
		}
		if fs.NArg() < 1 || len(after) == 0 {
			return errors.New("usage: omamox exec <vm> [--timeout 30] -- <cmd...>")
		}
		vmName = fs.Arg(0)
		cmdArgs = after
	} else {
		// Parse only leading flags before <vm>, preserving guest flags verbatim.
		if err := fs.Parse(args); err != nil {
			return err
		}
		if fs.NArg() < 2 {
			return errors.New("usage: omamox exec <vm> [--timeout 30] -- <cmd...>")
		}
		vmName = fs.Arg(0)
		cmdArgs = fs.Args()[1:]
	}

	res, err := client.ExecVM(vmName, model.ExecRequest{
		Command:    cmdArgs,
		TimeoutSec: *timeoutSec,
	})
	if err != nil {
		return err
	}
	if *asJSON {
		return printJSON(res)
	}
	if res.Stdout != "" {
		_, _ = io.WriteString(os.Stdout, res.Stdout)
	}
	if res.Stderr != "" {
		_, _ = io.WriteString(os.Stderr, res.Stderr)
	}
	if res.ExitCode != 0 {
		return exitCodeError{code: res.ExitCode}
	}
	return nil
}

func parseVMCopySpec(spec string) (vmName, remotePath string, ok bool) {
	if strings.HasPrefix(spec, "/") || strings.HasPrefix(spec, "./") || strings.HasPrefix(spec, "../") || strings.HasPrefix(spec, "~/") {
		return "", "", false
	}
	left, right, found := strings.Cut(spec, ":")
	if !found || left == "" || strings.Contains(left, "/") {
		return "", "", false
	}
	return left, right, true
}

func cmdCP(addrOverride string, client *api.Client, args []string) error {
	fs := flag.NewFlagSet("cp", flag.ContinueOnError)
	recursive := fs.Bool("r", false, "Copy directories recursively")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 2 {
		return errors.New("usage: omamox cp [-r] <src> <dst>  (use <vm>:<path> for guest files)")
	}
	if isRemoteAddr(addrOverride) {
		return errors.New("omamox cp requires local access to the daemon's managed SSH key and forwarded ports; for remote daemons, use 'scp' directly over Tailnet")
	}

	srcRaw, dstRaw := fs.Arg(0), fs.Arg(1)
	resolveArg := func(raw string) (resolved string, isVM bool, err error) {
		vmName, remotePath, ok := parseVMCopySpec(raw)
		if !ok {
			return expandHome(raw), false, nil
		}
		vm, err := client.GetVM(vmName)
		if err != nil {
			return "", true, err
		}
		if vm.State != model.StateRunning {
			return "", true, fmt.Errorf("instance %q is %s (start it first with: omamox start %s)", vm.Name, vm.State, vm.Name)
		}
		if vm.NetworkMode == "bridge" && len(vm.GuestIPs) == 0 {
			return "", true, fmt.Errorf("guest IP for bridge-mode instance %q not yet reported by qemu-guest-agent", vm.Name)
		}
		return "omamox-" + vm.Name + ":" + remotePath, true, nil
	}

	srcResolved, srcIsVM, err := resolveArg(srcRaw)
	if err != nil {
		return err
	}
	dstResolved, dstIsVM, err := resolveArg(dstRaw)
	if err != nil {
		return err
	}
	if !srcIsVM && !dstIsVM {
		return errors.New("omamox cp requires at least one <vm>:<path> argument")
	}

	keyInfo, err := client.SSHKeyInfo()
	if err != nil {
		return err
	}
	scpBin, err := exec.LookPath("scp")
	if err != nil {
		return errors.New("scp binary not found (install with: sudo pacman -S openssh)")
	}

	var scpArgs []string
	if *recursive {
		scpArgs = append(scpArgs, "-r")
	}
	if keyInfo.SSHConfigPath != "" {
		scpArgs = append(scpArgs, "-F", keyInfo.SSHConfigPath)
	}
	scpArgs = append(scpArgs, srcResolved, dstResolved)

	cmd := exec.Command(scpBin, scpArgs...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return exitCodeError{code: exitErr.ExitCode()}
		}
		return err
	}
	return nil
}

func cmdControl(client *api.Client, args []string) error {
	return cmdControlWithRemote(client, false, args)
}

func cmdControlWithRemote(client *api.Client, isRemote bool, args []string) error {
	fs := flag.NewFlagSet("control", flag.ContinueOnError)
	headless := fs.Bool("headless", false, "Stream desktop in headless private virtual display mode via Gliff")
	printOnly := fs.Bool("print", false, "Print the Gliff command instead of launching")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return errors.New("usage: omamox control <name> [--headless] [--print]")
	}
	name := fs.Arg(0)

	// When using pure Tailscale SSH, disabled host SSH forwarding, or a remote host
	// whose VM has a Tailscale address, launch Gliff directly against Tailscale DNS/IP.
	if vm, err := client.GetVM(name); err == nil {
		target, wantDirect := tailscaleTarget(vm, isRemote)
		if wantDirect && (target != "" || vm.PureTailscaleSSH) {
			if target == "" {
				return fmt.Errorf("instance %q has no Tailscale address yet; wait for Tailscale enrollment or check 'omamox inspect %s'", name, name)
			}
			cmdStr := "gliff " + target
			gliffArgs := []string{target}
			if *headless {
				cmdStr = "gliff --headless " + target
				gliffArgs = []string{"--headless", target}
			}
			if *printOnly {
				fmt.Println(cmdStr)
				return nil
			}
			gliffBin, lookErr := exec.LookPath("gliff")
			if lookErr != nil {
				fmt.Printf("Gliff is not installed locally. Run from a machine with Gliff:\n  %s\n", cmdStr)
				return nil
			}
			cmd := exec.Command(gliffBin, gliffArgs...)
			if startErr := cmd.Start(); startErr != nil {
				return fmt.Errorf("launch gliff: %w", startErr)
			}
			modeStr := "desktop"
			if *headless {
				modeStr = "headless"
			}
			fmt.Printf("Controlling %s (%s via Gliff) -> %s\n", name, modeStr, target)
			return nil
		}
	}

	chooseCmd := func(info *model.GliffInfo) string {
		if *headless && info.HeadlessCommand != "" {
			return info.HeadlessCommand
		}
		return info.Command
	}

	if *printOnly {
		info, err := client.GliffInfo(name)
		if err != nil {
			return err
		}
		fmt.Println(chooseCmd(info))
		return nil
	}

	info, err := client.LaunchGliff(name, *headless)
	if err != nil {
		return err
	}
	if info.Launched {
		modeStr := "desktop"
		if *headless {
			modeStr = "headless"
		}
		fmt.Printf("Controlling %s (%s via Gliff) -> %s\n", name, modeStr, info.SSHAlias)
		return nil
	}
	if !info.GliffAvailable {
		fmt.Printf("Gliff is not installed locally. Run from a machine with Gliff:\n  %s\n", chooseCmd(info))
		return nil
	}
	fmt.Printf("Control command: %s\n", chooseCmd(info))
	return nil
}

func cmdConsole(cfg config.Config, addrOverride string, client *api.Client, args []string) error {
	if len(args) < 1 {
		return errors.New("usage: omamox console <name>")
	}
	name := args[0]

	if isRemoteAddr(addrOverride) {
		return cmdRemoteConsole(client, name)
	}

	runtimeName := name
	if vm, err := client.GetVM(name); err == nil {
		if vm.State != model.StateRunning {
			return fmt.Errorf("instance %q is %s (start it first with: omamox start %s)", name, vm.State, name)
		}
		runtimeName = vm.EffectiveRuntimeName()
	}

	sockPath := filepath.Join(cfg.VMRunDir(runtimeName), "serial.sock")
	conn, err := net.DialTimeout("unix", sockPath, 3*time.Second)
	if err != nil {
		return fmt.Errorf("connect to serial console %s: %w", sockPath, err)
	}
	defer conn.Close()

	fmt.Fprintf(os.Stderr, "Connected to %s serial console. Escape character is '^]' (Ctrl+]).\r\n", name)

	if pty.IsTerminal(os.Stdin.Fd()) {
		origState, err := pty.MakeRaw(os.Stdin.Fd())
		if err != nil {
			return fmt.Errorf("enable raw tty: %w", err)
		}
		defer func() {
			_ = pty.Restore(os.Stdin.Fd(), origState)
			fmt.Fprint(os.Stderr, "\r\nDisconnected.\n")
		}()
	}

	remoteDone := make(chan struct{})
	go func() {
		defer close(remoteDone)
		_, _ = io.Copy(os.Stdout, conn)
	}()

	stdinDone := make(chan struct{})
	go func() {
		defer close(stdinDone)
		buf := make([]byte, 256)
		for {
			n, rerr := os.Stdin.Read(buf)
			if n > 0 {
				for i := range n {
					if buf[i] == 0x1d { // Ctrl-]
						return
					}
				}
				if _, werr := conn.Write(buf[:n]); werr != nil {
					return
				}
			}
			if rerr != nil {
				return
			}
		}
	}()

	select {
	case <-remoteDone:
	case <-stdinDone:
	}
	return nil
}

func cmdRemoteConsole(client *api.Client, name string) error {
	vm, err := client.GetVM(name)
	if err != nil {
		return err
	}
	if vm.State != model.StateRunning {
		return fmt.Errorf("instance %q is %s (start it first with: omamox start %s)", name, vm.State, name)
	}

	base := strings.TrimRight(client.BaseURL(), "/")
	var wsBase string
	switch {
	case strings.HasPrefix(base, "https://"):
		wsBase = "wss://" + strings.TrimPrefix(base, "https://")
	case strings.HasPrefix(base, "http://"):
		wsBase = "ws://" + strings.TrimPrefix(base, "http://")
	default:
		wsBase = "ws://" + base
	}
	wsURL := fmt.Sprintf("%s/api/v1/vms/%s/ws/terminal?mode=serial", wsBase, url.PathEscape(name))

	headers := http.Header{}
	if tok := client.Token(); tok != "" {
		headers.Set("Authorization", "Bearer "+tok)
	}
	wsConn, err := ws.Dial(wsURL, headers, 30*time.Second)
	if err != nil {
		return fmt.Errorf("connect remote serial console %s: %w", name, err)
	}
	defer wsConn.Close()

	fmt.Fprintf(os.Stderr, "Connected to %s serial console (remote). Escape character is '^]' (Ctrl+]).\r\n", name)

	if pty.IsTerminal(os.Stdin.Fd()) {
		origState, err := pty.MakeRaw(os.Stdin.Fd())
		if err != nil {
			return fmt.Errorf("enable raw tty: %w", err)
		}
		defer func() {
			_ = pty.Restore(os.Stdin.Fd(), origState)
			fmt.Fprint(os.Stderr, "\r\nDisconnected.\n")
		}()
	}

	remoteDone := make(chan struct{})
	go func() {
		defer close(remoteDone)
		for {
			_, data, rerr := wsConn.ReadMessage()
			if len(data) > 0 {
				_, _ = os.Stdout.Write(data)
			}
			if rerr != nil {
				return
			}
		}
	}()

	stdinDone := make(chan struct{})
	go func() {
		defer close(stdinDone)
		buf := make([]byte, 256)
		for {
			n, rerr := os.Stdin.Read(buf)
			if n > 0 {
				for i := range n {
					if buf[i] == 0x1d { // Ctrl-]
						return
					}
				}
				if werr := wsConn.WriteBinary(buf[:n]); werr != nil {
					return
				}
			}
			if rerr != nil {
				return
			}
		}
	}()

	select {
	case <-remoteDone:
	case <-stdinDone:
	}
	return nil
}

func cmdScreen(client *api.Client, args []string) error {
	fs := flag.NewFlagSet("screen", flag.ContinueOnError)
	printOnly := fs.Bool("print", false, "Print URL only without opening browser")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return errors.New("usage: omamox screen <name> [--print]")
	}
	name := fs.Arg(0)

	if _, err := client.GetVM(name); err != nil {
		return err
	}
	screenURL := fmt.Sprintf("%s/#vm/%s/desktop", client.WebURL(), url.PathEscape(name))
	fmt.Println(screenURL)

	if !*printOnly && (os.Getenv("WAYLAND_DISPLAY") != "" || os.Getenv("DISPLAY") != "") {
		if opener, err := exec.LookPath("xdg-open"); err == nil {
			_ = exec.Command(opener, screenURL).Start()
		}
	}
	return nil
}

// --- Snapshots & Clone ---

func cmdSnap(client *api.Client, args []string) error {
	if len(args) < 1 {
		return errors.New("usage: omamox snap ls|create|restore|rm|prune|all <vm> [snapshot]")
	}
	sub, rest := args[0], args[1:]

	switch sub {
	case "ls", "list":
		fs := flag.NewFlagSet("snap ls", flag.ContinueOnError)
		asJSON := fs.Bool("json", false, "Print JSON output")
		if err := parseFlags(fs, rest); err != nil {
			return err
		}
		if fs.NArg() < 1 {
			return errors.New("usage: omamox snap ls <vm>")
		}
		snaps, err := client.ListSnapshots(fs.Arg(0))
		if err != nil {
			return err
		}
		if *asJSON {
			return printJSON(snaps)
		}
		if len(snaps) == 0 {
			fmt.Printf("No snapshots for %s.\n", fs.Arg(0))
			return nil
		}
		tw := newTabWriter()
		fmt.Fprintln(tw, "NAME\tTYPE\tSIZE\tCREATED")
		for _, s := range snaps {
			kind, ts, size := "disk", "-", s.VMSize
			if s.HasRAM {
				kind = "ram+disk"
			}
			if !s.CreatedAt.IsZero() {
				ts = s.CreatedAt.Local().Format("2006-01-02 15:04:05")
			}
			if size == "" {
				size = "-"
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", s.Name, kind, size, ts)
		}
		return tw.Flush()

	case "create", "new":
		fs := flag.NewFlagSet("snap create", flag.ContinueOnError)
		diskOnly := fs.Bool("disk-only", false, "Take a quiesced disk-only snapshot on running VMs (no RAM dump)")
		keep := fs.Int("keep", 0, "Prune older snapshots after creation, keeping at most N")
		if err := parseFlags(fs, rest); err != nil {
			return err
		}
		if fs.NArg() < 1 || fs.NArg() > 2 {
			return errors.New("usage: omamox snap create <vm> [snapshot-name] [--disk-only] [--keep N]")
		}
		vmName := fs.Arg(0)
		snapName := "snap-" + time.Now().UTC().Format("20060102-150405")
		if fs.NArg() >= 2 {
			snapName = fs.Arg(1)
		}
		var (
			snap *model.Snapshot
			err  error
		)
		if *diskOnly || *keep > 0 {
			snap, err = client.CreateSnapshotWithOptions(vmName, snapName, *diskOnly, *keep)
		} else {
			snap, err = client.CreateSnapshot(vmName, snapName)
		}
		if err != nil {
			return err
		}
		kind := "disk"
		if snap.HasRAM {
			kind = "RAM+disk"
		}
		fmt.Printf("Created %s snapshot %q for %s\n", kind, snap.Name, vmName)
		return nil

	case "prune":
		fs := flag.NewFlagSet("snap prune", flag.ContinueOnError)
		keep := fs.Int("keep", 0, "Number of newest snapshots to keep (defaults to host snapshot_keep)")
		if err := parseFlags(fs, rest); err != nil {
			return err
		}
		if fs.NArg() < 1 {
			return errors.New("usage: omamox snap prune <vm> [--keep N]")
		}
		n := *keep
		if n <= 0 {
			if defs, err := client.GetDefaults(); err == nil && defs != nil && defs.SnapshotKeep > 0 {
				n = defs.SnapshotKeep
			}
		}
		if n <= 0 {
			return errors.New("specify --keep N or configure host default with 'omamox defaults set --snapshot-keep N'")
		}
		deleted, err := client.PruneSnapshots(fs.Arg(0), n)
		if err != nil {
			return err
		}
		if len(deleted) == 0 {
			fmt.Printf("No snapshots pruned for %s (keeping %d).\n", fs.Arg(0), n)
		} else {
			fmt.Printf("Pruned %d snapshot(s) from %s: %s\n", len(deleted), fs.Arg(0), strings.Join(deleted, ", "))
		}
		return nil

	case "all":
		fs := flag.NewFlagSet("snap all", flag.ContinueOnError)
		diskOnly := fs.Bool("disk-only", true, "Take quiesced disk-only snapshots on running VMs")
		keep := fs.Int("keep", 0, "Prune older snapshots per VM to keep at most N (defaults to host snapshot_keep)")
		prefix := fs.String("prefix", "auto-", "Snapshot name prefix")
		if err := parseFlags(fs, rest); err != nil {
			return err
		}
		n := *keep
		if n <= 0 {
			if defs, err := client.GetDefaults(); err == nil && defs != nil && defs.SnapshotKeep > 0 {
				n = defs.SnapshotKeep
			}
		}
		vms, err := client.ListVMs()
		if err != nil {
			return err
		}
		stamp := time.Now().UTC().Format("20060102-150405")
		var failed []string
		for _, v := range vms {
			if v.State != model.StateRunning || v.Ephemeral {
				continue
			}
			snapName := *prefix + stamp
			snap, serr := client.CreateSnapshotWithOptions(v.Name, snapName, *diskOnly, n)
			if serr != nil {
				fmt.Fprintf(os.Stderr, "snapshot failed for %s: %v\n", v.Name, serr)
				failed = append(failed, v.Name)
				continue
			}
			kind := "disk"
			if snap.HasRAM {
				kind = "RAM+disk"
			}
			fmt.Printf("Created %s snapshot %q for %s\n", kind, snap.Name, v.Name)
		}
		if len(failed) > 0 {
			return fmt.Errorf("snapshot failed for %d VM(s): %s", len(failed), strings.Join(failed, ", "))
		}
		return nil

	case "restore":
		if len(rest) != 2 {
			return errors.New("usage: omamox snap restore <vm> <snapshot-name>")
		}
		if err := client.RestoreSnapshot(rest[0], rest[1]); err != nil {
			return err
		}
		fmt.Printf("Restored %s to snapshot %q\n", rest[0], rest[1])
		return nil

	case "rm", "delete":
		if len(rest) != 2 {
			return errors.New("usage: omamox snap rm <vm> <snapshot-name>")
		}
		if err := client.DeleteSnapshot(rest[0], rest[1]); err != nil {
			return err
		}
		fmt.Printf("Deleted snapshot %q from %s\n", rest[1], rest[0])
		return nil

	default:
		return fmt.Errorf("unknown snap subcommand %q (expected ls, create, restore, rm, prune, all)", sub)
	}
}

func cmdClone(client *api.Client, args []string) error {
	fs := flag.NewFlagSet("clone", flag.ContinueOnError)
	startNow := fs.Bool("start", false, "Start the cloned VM immediately")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 2 {
		return errors.New("usage: omamox clone <src>[@<snapshot>] <dst> [--start]")
	}
	srcSpec := fs.Arg(0)
	srcVM, snap, _ := strings.Cut(srcSpec, "@")
	vm, err := client.CloneVM(srcVM, model.CloneVMRequest{
		TargetName: fs.Arg(1),
		Snapshot:   snap,
		StartNow:   *startNow,
	})
	if err != nil {
		return err
	}
	fmt.Printf("Cloned %s -> %s (%s)\n", srcSpec, vm.Name, vm.State)
	return nil
}

func cmdExport(client *api.Client, args []string) error {
	fs := flag.NewFlagSet("export", flag.ContinueOnError)
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() < 1 || fs.NArg() > 2 {
		return errors.New("usage: omamox export <vm> [dest.tar.gz]")
	}
	vmName := fs.Arg(0)
	dest := vmName + ".omamox.tar.gz"
	if fs.NArg() >= 2 {
		dest = fs.Arg(1)
	}
	if dest == "-" {
		return client.ExportVMToWriter(vmName, os.Stdout)
	}

	dest = expandHome(dest)
	dir := filepath.Dir(dest)
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	f, err := os.CreateTemp(dir, ".export-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := f.Name()
	renamed := false
	defer func() {
		if !renamed {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := client.ExportVMToWriter(vmName, f); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, dest); err != nil {
		return err
	}
	renamed = true
	sizeStr := ""
	if st, err := os.Stat(dest); err == nil {
		sizeStr = fmt.Sprintf(" (%s)", formatBytes(uint64(st.Size())))
	}
	fmt.Printf("Exported %s to %s%s\n", vmName, dest, sizeStr)
	return nil
}

func cmdImport(client *api.Client, args []string) error {
	fs := flag.NewFlagSet("import", flag.ContinueOnError)
	name := fs.String("name", "", "Optional name for the imported VM")
	asJSON := fs.Bool("json", false, "Print JSON output")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("usage: omamox import <archive.tar.gz> [--name new-vm]")
	}
	archivePath := expandHome(strings.TrimSpace(fs.Arg(0)))
	if abs, err := filepath.Abs(archivePath); err == nil {
		archivePath = abs
	}

	vm, err := client.ImportVM(model.ImportVMRequest{
		ArchivePath: archivePath,
		Name:        strings.TrimSpace(*name),
	})
	if err != nil {
		return err
	}
	if *asJSON {
		return printJSON(vm)
	}
	fmt.Printf("Imported %s (%s, %s, %d vCPU / %d MB / %d GB) — state: %s\n",
		vm.Name, vmMode(vm), vm.Preset, vm.VCPUs, vm.MemoryMB, vm.DiskGB, vm.State)
	return nil
}

func cmdShutdown(client *api.Client, args []string) error {
	fs := flag.NewFlagSet("shutdown", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "Print JSON output")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	res, err := client.ShutdownAll()
	if err != nil {
		return err
	}
	if *asJSON {
		return printJSON(res)
	}
	if len(res.Errors) > 0 {
		for _, msg := range res.Errors {
			fmt.Fprintf(os.Stderr, "  error: %s\n", msg)
		}
		return fmt.Errorf("shutdown finished with %d error(s)", len(res.Errors))
	}
	fmt.Println("All running instances stopped.")
	return nil
}

// --- Images ---

func cmdImage(cfg config.Config, addrOverride string, client *api.Client, args []string) error {
	if len(args) < 1 {
		return errors.New("usage: omamox image ls|pull|update|import|seal|rm|prep-script ...")
	}
	sub, rest := args[0], args[1:]

	switch sub {
	case "pull":
		return cmdImagePull(client, rest)

	case "update":
		return cmdImageUpdate(client, rest)

	case "ls", "list":
		fs := flag.NewFlagSet("image ls", flag.ContinueOnError)
		asJSON := fs.Bool("json", false, "Print JSON output")
		if err := parseFlags(fs, rest); err != nil {
			return err
		}
		imgs, err := client.ListImages()
		if err != nil {
			return err
		}
		if *asJSON {
			return printJSON(imgs)
		}
		if len(imgs) == 0 {
			fmt.Println("No images yet. Pull Omarchy Cloud with: omamox image pull omarchy-cloud (or import a local .qcow2/.raw/.raw.zst)")
			return nil
		}
		tw := newTabWriter()
		fmt.Fprintln(tw, "NAME\tKIND\tFORMAT\tSIZE\tTINY-READY\tDESCRIPTION")
		for _, img := range imgs {
			tiny := "no"
			if img.TinyReady {
				tiny = "yes"
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n",
				img.Name, img.Kind, img.Format, formatBytes(uint64(img.SizeBytes)), tiny, img.Description)
		}
		return tw.Flush()

	case "import":
		fs := flag.NewFlagSet("image import", flag.ContinueOnError)
		kind := fs.String("kind", "", "Image kind: base or iso (auto-detected if omitted)")
		desc := fs.String("desc", "", "Image description")
		tinyReady := fs.Bool("tiny-ready", false, "Mark image as Omarchy Tiny provisioned")
		noCopy := fs.Bool("no-copy", false, "Reference file in-place instead of copying into data dir")
		kernelPath := fs.String("kernel", "", "Optional host kernel path for direct-kernel fast boot")
		initrdPath := fs.String("initrd", "", "Optional host initrd path for direct-kernel fast boot")
		kernelArgs := fs.String("kernel-args", "", "Optional kernel command line for direct-kernel boot")
		if err := parseFlags(fs, rest); err != nil {
			return err
		}
		if fs.NArg() != 2 {
			return errors.New("usage: omamox image import <name> <path> [--kind base|iso] [--desc ...] [--tiny-ready] [--no-copy] [--kernel path] [--initrd path] [--kernel-args ...]")
		}
		resolvePath := func(raw string) string {
			p := strings.TrimSpace(raw)
			if p == "" {
				return ""
			}
			p = expandHome(p)
			if abs, err := filepath.Abs(p); err == nil {
				return abs
			}
			return p
		}
		img, err := client.ImportImage(model.ImportImageRequest{
			Name:        fs.Arg(0),
			SourcePath:  resolvePath(fs.Arg(1)),
			Kind:        model.ImageKind(*kind),
			Description: *desc,
			TinyReady:   *tinyReady,
			Copy:        !*noCopy,
			KernelPath:  resolvePath(*kernelPath),
			InitrdPath:  resolvePath(*initrdPath),
			KernelArgs:  strings.TrimSpace(*kernelArgs),
		})
		if err != nil {
			return err
		}
		fmt.Printf("Imported image %q (%s, %s, %s)\n", img.Name, img.Kind, img.Format, formatBytes(uint64(img.SizeBytes)))
		return nil

	case "seal":
		fs := flag.NewFlagSet("image seal", flag.ContinueOnError)
		desc := fs.String("desc", "", "Template description")
		tinyReady := fs.Bool("tiny-ready", true, "Mark sealed template as Omarchy Tiny ready")
		sysprep := fs.Bool("sysprep", false, "Run Windows Sysprep (/generalize /oobe /shutdown) before sealing a running Windows VM")
		if err := parseFlags(fs, rest); err != nil {
			return err
		}
		if fs.NArg() != 2 {
			return errors.New("usage: omamox image seal <vm> <image-name> [--desc ...] [--sysprep]")
		}
		img, err := client.SealVM(fs.Arg(0), model.SealVMRequest{
			ImageName:   fs.Arg(1),
			Description: *desc,
			TinyReady:   *tinyReady,
			Sysprep:     *sysprep,
		})
		if err != nil {
			return err
		}
		fmt.Printf("Sealed VM %q into base image %q (%s)\n", fs.Arg(0), img.Name, formatBytes(uint64(img.SizeBytes)))
		return nil

	case "rm", "delete":
		if len(rest) != 1 {
			return errors.New("usage: omamox image rm <name>")
		}
		if err := client.DeleteImage(rest[0]); err != nil {
			return err
		}
		fmt.Printf("Removed image %q\n", rest[0])
		return nil

	case "prep-script":
		script, err := client.PrepScript()
		if err != nil {
			if isRemoteAddr(addrOverride) {
				return err
			}
			script = qemu.GoldenImagePrepScript()
		}
		fmt.Print(script)
		return nil

	default:
		return fmt.Errorf("unknown image subcommand %q (expected ls, pull, update, import, seal, rm, prep-script)", sub)
	}
}

func waitForImagePull(client *api.Client, job *model.PullJob, asJSON bool) (*model.PullJob, error) {
	isTTY := !asJSON && pty.IsTerminal(os.Stdout.Fd())
	lastBucket := -1
	printProgress := func(j *model.PullJob) {
		if asJSON {
			return
		}
		if isTTY {
			if j.BytesTotal > 0 {
				fmt.Fprintf(os.Stdout, "\r\x1b[2KPulling %s: %s / %s (%.1f%%)",
					j.Name, formatBytes(uint64(max(j.BytesDone, 0))), formatBytes(uint64(j.BytesTotal)), j.Percent)
			} else {
				fmt.Fprintf(os.Stdout, "\r\x1b[2KPulling %s: %s", j.Name, formatBytes(uint64(max(j.BytesDone, 0))))
			}
			return
		}
		bucket := int(j.Percent) / 10
		if bucket > lastBucket {
			lastBucket = bucket
			if j.BytesTotal > 0 {
				fmt.Fprintf(os.Stdout, "Pulling %s: %s / %s (%.0f%%)\n",
					j.Name, formatBytes(uint64(max(j.BytesDone, 0))), formatBytes(uint64(j.BytesTotal)), j.Percent)
			} else if j.BytesDone > 0 {
				fmt.Fprintf(os.Stdout, "Pulling %s: %s\n", j.Name, formatBytes(uint64(j.BytesDone)))
			}
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	cur := job
	for cur.Status == "running" || cur.Status == "" {
		printProgress(cur)
		timer := time.NewTimer(250 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			_ = client.CancelPullJob(cur.ID)
			if isTTY {
				fmt.Fprint(os.Stdout, "\r\x1b[2K")
			}
			fmt.Fprintf(os.Stderr, "Canceled image pull %q\n", cur.Name)
			return nil, exitCodeError{code: 130}
		case <-timer.C:
		}
		next, err := client.GetPullJob(cur.ID)
		if err != nil {
			if isTTY {
				fmt.Fprintln(os.Stdout)
			}
			return nil, err
		}
		cur = next
	}

	if isTTY {
		fmt.Fprint(os.Stdout, "\r\x1b[2K")
	}
	if cur.Status == "canceled" {
		return nil, fmt.Errorf("pull image %q was canceled", cur.Name)
	}
	if cur.Status != "done" {
		msg := cur.Error
		if msg == "" {
			msg = "unknown error"
		}
		return nil, fmt.Errorf("pull image %q failed: %s", cur.Name, msg)
	}
	return cur, nil
}

func cmdImagePull(client *api.Client, args []string) error {
	fs := flag.NewFlagSet("image pull", flag.ContinueOnError)
	name := fs.String("name", "", "Target image name (auto-derived if omitted)")
	kind := fs.String("kind", "", "Image kind: base or iso (auto-detected if omitted)")
	sha := fs.String("sha256", "", "Optional expected SHA-256 hex digest")
	tinyReady := fs.Bool("tiny-ready", false, "Mark pulled image as Omarchy Tiny ready")
	desc := fs.String("desc", "", "Image description")
	asJSON := fs.Bool("json", false, "Print JSON output")
	if err := parseFlags(fs, args); err != nil {
		return err
	}

	rawURL := "omarchy-cloud"
	if fs.NArg() >= 1 {
		rawURL = strings.TrimSpace(fs.Arg(0))
	}

	job, err := client.StartImagePull(model.PullImageRequest{
		URL:         rawURL,
		Name:        strings.TrimSpace(*name),
		Kind:        model.ImageKind(strings.TrimSpace(*kind)),
		Description: strings.TrimSpace(*desc),
		TinyReady:   *tinyReady,
		SHA256:      strings.TrimSpace(*sha),
	})
	if err != nil {
		return err
	}

	cur, err := waitForImagePull(client, job, *asJSON)
	if err != nil {
		return err
	}
	if *asJSON {
		return printJSON(cur)
	}
	sizeStr := formatBytes(uint64(max(cur.BytesDone, 0)))
	fmt.Printf("Pulled image %q (%s)\n", cur.Name, sizeStr)
	return nil
}

func pruneOldCloudImages(client *api.Client, keepName string) ([]string, error) {
	imgs, err := client.ListImages()
	if err != nil {
		return nil, err
	}
	vms, err := client.ListVMs()
	if err != nil {
		return nil, err
	}
	inUse := make(map[string]bool, len(vms))
	for _, vm := range vms {
		if vm == nil {
			continue
		}
		if vm.Image != "" {
			inUse[vm.Image] = true
		}
		if vm.ISO != "" {
			inUse[vm.ISO] = true
		}
		if vm.VirtIOWinISO != "" {
			inUse[vm.VirtIOWinISO] = true
		}
	}

	var pruned []string
	for _, img := range imgs {
		if img == nil || img.Kind != model.ImageKindBase {
			continue
		}
		if !strings.HasPrefix(strings.ToLower(img.Name), "omarchy-cloud-") {
			continue
		}
		if img.Name == keepName || inUse[img.Name] {
			continue
		}
		if err := client.DeleteImage(img.Name); err != nil {
			fmt.Fprintf(os.Stderr, "omamox: skipped pruning %q: %v\n", img.Name, err)
			continue
		}
		pruned = append(pruned, img.Name)
	}
	return pruned, nil
}

func cmdImageUpdate(client *api.Client, args []string) error {
	fs := flag.NewFlagSet("image update", flag.ContinueOnError)
	checkOnly := fs.Bool("check", false, "Check for an Omarchy Cloud image update without pulling")
	pruneOld := fs.Bool("prune-old", false, "Remove superseded unused omarchy-cloud-* base images")
	asJSON := fs.Bool("json", false, "Print JSON output")
	if err := parseFlags(fs, args); err != nil {
		return err
	}

	info, err := client.CheckImageUpdate(true)
	if err != nil {
		return err
	}

	if *checkOnly {
		if *asJSON {
			return printJSON(info)
		}
		switch {
		case info.Available:
			fmt.Printf("Update available: %s -> %s (%s)\n",
				info.CurrentName, info.LatestName, formatBytes(uint64(max(info.SizeBytes, 0))))
			fmt.Println("Run 'omamox image update' to pull the latest base image.")
		case info.CurrentName != "":
			fmt.Printf("Up to date: %s\n", info.CurrentName)
		default:
			fmt.Printf("No Omarchy Cloud base image installed (latest: %s, %s).\n",
				info.LatestName, formatBytes(uint64(max(info.SizeBytes, 0))))
			fmt.Println("Run 'omamox image update' or 'omamox image pull omarchy-cloud' to pull it.")
		}
		return nil
	}

	var job *model.PullJob
	alreadyCurrent := info.LatestName != "" && info.CurrentName == info.LatestName
	if !alreadyCurrent {
		started, err := client.StartImageUpdate()
		if err != nil {
			return err
		}
		cur, err := waitForImagePull(client, started, *asJSON)
		if err != nil {
			return err
		}
		job = cur
	}

	keepName := info.LatestName
	if job != nil && job.Name != "" {
		keepName = job.Name
	}

	var pruned []string
	if *pruneOld && keepName != "" {
		pruned, err = pruneOldCloudImages(client, keepName)
		if err != nil {
			return err
		}
	}

	if *asJSON {
		out := struct {
			Updated bool           `json:"updated"`
			Latest  string         `json:"latest_name"`
			Job     *model.PullJob `json:"job,omitempty"`
			Pruned  []string       `json:"pruned,omitempty"`
		}{
			Updated: !alreadyCurrent,
			Latest:  keepName,
			Job:     job,
			Pruned:  pruned,
		}
		return printJSON(out)
	}

	if alreadyCurrent {
		fmt.Printf("Already up to date (%s)\n", info.CurrentName)
	} else {
		fmt.Printf("Updated base image to %q (%s)\n", job.Name, formatBytes(uint64(max(job.BytesDone, 0))))
	}
	if len(pruned) > 0 {
		fmt.Printf("Pruned %d old image(s): %s\n", len(pruned), strings.Join(pruned, ", "))
	}
	return nil
}

// --- Key, Logs, Doctor, Systemd ---

func cmdKey(cfg config.Config, addrOverride string, client *api.Client, args []string) error {
	fs := flag.NewFlagSet("key", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "Print JSON output")
	if err := parseFlags(fs, args); err != nil {
		return err
	}

	info, err := client.SSHKeyInfo()
	if err != nil {
		if isRemoteAddr(addrOverride) {
			return err
		}
		kp, kerr := sshkeys.Ensure(cfg.PrivateKeyPath(), cfg.PublicKeyPath())
		if kerr != nil {
			return err
		}
		var authKeys []model.AuthorizedSSHKey
		if raw, rerr := os.ReadFile(cfg.AuthorizedKeysPath()); rerr == nil {
			_ = json.Unmarshal(raw, &authKeys)
		}
		if authKeys == nil {
			authKeys = []model.AuthorizedSSHKey{}
		}
		info = model.SSHKeyInfo{
			PublicKey:      kp.PublicKey,
			Fingerprint:    kp.Fingerprint,
			PrivateKeyPath: kp.PrivateKeyPath,
			SSHConfigPath:  cfg.SSHConfigPath(),
			AuthorizedKeys: authKeys,
			HostSSHKey:     strings.TrimSpace(config.DefaultSSHPublicKey()),
		}
	}
	if *asJSON {
		return printJSON(info)
	}

	fmt.Printf("Fingerprint:  %s\n", info.Fingerprint)
	fmt.Printf("Private Key:  %s\n", info.PrivateKeyPath)
	fmt.Printf("SSH Config:   %s\n", info.SSHConfigPath)
	fmt.Printf("Public Key:\n%s\n", strings.TrimSpace(info.PublicKey))
	fmt.Println()
	if len(info.AuthorizedKeys) == 0 {
		fmt.Println("Authorized Keys: 0 (add with: omamox keys add [--label name] <pubkey-or-@file>)")
		return nil
	}
	fmt.Printf("Authorized Keys (%d):\n", len(info.AuthorizedKeys))
	tw := newTabWriter()
	fmt.Fprintln(tw, "  ID\tLABEL\tTYPE\tFINGERPRINT")
	for _, k := range info.AuthorizedKeys {
		fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\n", k.ID, k.Label, k.KeyType, k.Fingerprint)
	}
	return tw.Flush()
}

func cmdKeys(client *api.Client, args []string) error {
	sub := "ls"
	rest := args
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub, rest = args[0], args[1:]
	}

	switch sub {
	case "ls", "list":
		fs := flag.NewFlagSet("keys ls", flag.ContinueOnError)
		asJSON := fs.Bool("json", false, "Print JSON output")
		if err := parseFlags(fs, rest); err != nil {
			return err
		}
		keys, err := client.ListAuthorizedSSHKeys()
		if err != nil {
			return err
		}
		if *asJSON {
			return printJSON(keys)
		}
		if len(keys) == 0 {
			fmt.Println("No authorized SSH keys configured yet.")
			fmt.Println("Add one with: omamox keys add --label laptop @~/.ssh/id_ed25519.pub")
			return nil
		}
		tw := newTabWriter()
		fmt.Fprintln(tw, "ID\tLABEL\tTYPE\tFINGERPRINT\tADDED")
		for _, k := range keys {
			added := "-"
			if !k.AddedAt.IsZero() {
				added = k.AddedAt.Local().Format("2006-01-02 15:04")
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", k.ID, k.Label, k.KeyType, k.Fingerprint, added)
		}
		return tw.Flush()

	case "add":
		fs := flag.NewFlagSet("keys add", flag.ContinueOnError)
		label := fs.String("label", "", "Optional friendly label for the SSH key")
		asJSON := fs.Bool("json", false, "Print JSON output")
		if err := parseFlags(fs, rest); err != nil {
			return err
		}
		if fs.NArg() < 1 {
			return errors.New("usage: omamox keys add [--label name] <pubkey-or-@file>")
		}

		var pubKeyText string
		first := fs.Arg(0)
		if fs.NArg() == 1 && strings.HasPrefix(first, "@") {
			src := strings.TrimPrefix(first, "@")
			if src == "" {
				return errors.New("usage: omamox keys add [--label name] @<path-to-pubkey-file>")
			}
			var raw []byte
			var err error
			if src == "-" {
				raw, err = io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
			} else {
				raw, err = os.ReadFile(expandHome(src))
			}
			if err != nil {
				return fmt.Errorf("read SSH public key from %s: %w", src, err)
			}
			pubKeyText = string(raw)
		} else {
			pubKeyText = strings.Join(fs.Args(), " ")
		}

		added, err := client.AddAuthorizedSSHKeys(model.AddSSHKeyRequest{
			Label:     strings.TrimSpace(*label),
			PublicKey: pubKeyText,
		})
		if err != nil {
			return err
		}
		if *asJSON {
			return printJSON(added)
		}
		if len(added) == 0 {
			fmt.Println("SSH key(s) already authorized (no new keys added).")
			return nil
		}
		for _, k := range added {
			fmt.Printf("Added %s (%s, %s, %s)\n", k.ID, k.Label, k.KeyType, k.Fingerprint)
		}
		return nil

	case "rm", "delete", "remove":
		fs := flag.NewFlagSet("keys rm", flag.ContinueOnError)
		if err := parseFlags(fs, rest); err != nil {
			return err
		}
		if fs.NArg() < 1 {
			return errors.New("usage: omamox keys rm <id-or-label>")
		}
		target := fs.Arg(0)
		if err := client.DeleteAuthorizedSSHKey(target); err != nil {
			return err
		}
		fmt.Printf("Removed authorized SSH key %q\n", target)
		return nil

	default:
		return fmt.Errorf("unknown keys subcommand %q (expected ls, add, rm)", sub)
	}
}

func cmdTailscale(client *api.Client, args []string) error {
	sub := "status"
	rest := args
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub, rest = args[0], args[1:]
	}

	switch sub {
	case "status":
		fs := flag.NewFlagSet("tailscale status", flag.ContinueOnError)
		asJSON := fs.Bool("json", false, "Print JSON output")
		if err := parseFlags(fs, rest); err != nil {
			return err
		}
		st, err := client.TailscaleStatus()
		if err != nil {
			return err
		}
		if *asJSON {
			return printJSON(st)
		}
		printTailscaleStatus(st)
		return nil

	case "set-key":
		fs := flag.NewFlagSet("tailscale set-key", flag.ContinueOnError)
		tags := fs.String("tags", "", "Default comma-separated Tailscale ACL tags (e.g. tag:omarchy)")
		prefix := fs.String("prefix", "", "Optional hostname prefix for enrolled VMs (e.g. host1)")
		noSSH := fs.Bool("no-ssh", false, "Disable Tailscale SSH (--ssh) by default")
		asJSON := fs.Bool("json", false, "Print JSON output")
		if err := parseFlags(fs, rest); err != nil {
			return err
		}
		if fs.NArg() < 1 {
			return errors.New("usage: omamox tailscale set-key <auth-key> [--tags tag:omarchy] [--prefix host1] [--no-ssh]")
		}

		req := model.UpdateTailscaleRequest{AuthKey: strings.TrimSpace(fs.Arg(0))}
		applyTailscaleOptionFlags(client, fs, &req, *tags, *prefix, *noSSH)

		st, err := client.SetTailscaleConfig(req)
		if err != nil {
			return err
		}
		if *asJSON {
			return printJSON(st)
		}
		fmt.Printf("Saved Tailscale auth key (%s)\n", st.KeyHint)
		printTailscaleStatus(st)
		return nil

	case "set-oauth":
		fs := flag.NewFlagSet("tailscale set-oauth", flag.ContinueOnError)
		tags := fs.String("tags", "", "Default comma-separated Tailscale ACL tags (e.g. tag:omamox)")
		prefix := fs.String("prefix", "", "Optional hostname prefix for enrolled VMs (e.g. host1)")
		noSSH := fs.Bool("no-ssh", false, "Disable Tailscale SSH (--ssh) by default")
		asJSON := fs.Bool("json", false, "Print JSON output")
		if err := parseFlags(fs, rest); err != nil {
			return err
		}
		if fs.NArg() < 1 {
			return errors.New("usage: omamox tailscale set-oauth <client-id> [client-secret] [--tags tag:omamox] [--prefix host1] [--no-ssh]")
		}
		clientID := strings.TrimSpace(fs.Arg(0))
		clientSecret := ""
		if fs.NArg() >= 2 {
			clientSecret = strings.TrimSpace(fs.Arg(1))
		}
		if clientSecret == "" {
			clientSecret = strings.TrimSpace(os.Getenv("OMAMOX_TAILSCALE_OAUTH_SECRET"))
		}
		if clientSecret == "" && !pty.IsTerminal(os.Stdin.Fd()) {
			raw, err := io.ReadAll(io.LimitReader(os.Stdin, 1<<16))
			if err != nil {
				return fmt.Errorf("read OAuth secret from stdin: %w", err)
			}
			clientSecret = strings.TrimSpace(string(raw))
		}
		if clientSecret == "" {
			return errors.New("OAuth client secret required: set OMAMOX_TAILSCALE_OAUTH_SECRET, pipe via stdin, or pass as second argument")
		}

		req := model.UpdateTailscaleRequest{
			OAuthClientID:     clientID,
			OAuthClientSecret: clientSecret,
		}
		applyTailscaleOptionFlags(client, fs, &req, *tags, *prefix, *noSSH)

		st, err := client.SetTailscaleConfig(req)
		if err != nil {
			return err
		}
		if *asJSON {
			return printJSON(st)
		}
		fmt.Printf("Saved Tailscale OAuth client (%s)\n", st.OAuthClientIDHint)
		printTailscaleStatus(st)
		return nil

	case "set-prefix":
		fs := flag.NewFlagSet("tailscale set-prefix", flag.ContinueOnError)
		clearPrefix := fs.Bool("clear", false, "Clear hostname prefix")
		asJSON := fs.Bool("json", false, "Print JSON output")
		if err := parseFlags(fs, rest); err != nil {
			return err
		}
		if !*clearPrefix && fs.NArg() < 1 {
			return errors.New("usage: omamox tailscale set-prefix <prefix>  (or --clear)")
		}
		p := ""
		if !*clearPrefix {
			p = strings.TrimSpace(fs.Arg(0))
		}
		req := model.UpdateTailscaleRequest{
			HostnamePrefix: &p,
		}
		if cur, err := client.TailscaleStatus(); err == nil {
			req.DefaultTags = cur.DefaultTags
		}
		st, err := client.SetTailscaleConfig(req)
		if err != nil {
			return err
		}
		if *asJSON {
			return printJSON(st)
		}
		if st.HostnamePrefix == "" {
			fmt.Println("Cleared Tailscale hostname prefix.")
		} else {
			fmt.Printf("Set Tailscale hostname prefix to %q\n", st.HostnamePrefix)
		}
		printTailscaleStatus(st)
		return nil

	case "serve":
		fs := flag.NewFlagSet("tailscale serve", flag.ContinueOnError)
		asJSON := fs.Bool("json", false, "Print JSON output")
		if err := parseFlags(fs, rest); err != nil {
			return err
		}
		if fs.NArg() < 1 {
			return errors.New("usage: omamox tailscale serve on|off")
		}
		var enable bool
		switch strings.ToLower(strings.TrimSpace(fs.Arg(0))) {
		case "on", "enable", "true", "1":
			enable = true
		case "off", "disable", "false", "0":
			enable = false
		default:
			return fmt.Errorf("invalid serve state %q (expected on or off)", fs.Arg(0))
		}
		st, err := client.SetTailscaleServe(enable)
		if err != nil {
			return err
		}
		if *asJSON {
			return printJSON(st)
		}
		if st.ServeEnabled {
			if st.ServeURL != "" {
				fmt.Printf("Tailscale Serve enabled: %s\n", st.ServeURL)
			} else {
				fmt.Println("Tailscale Serve enabled.")
			}
		} else {
			fmt.Println("Tailscale Serve disabled.")
		}
		return nil

	case "clear-key":
		fs := flag.NewFlagSet("tailscale clear-key", flag.ContinueOnError)
		asJSON := fs.Bool("json", false, "Print JSON output")
		if err := parseFlags(fs, rest); err != nil {
			return err
		}
		st, err := client.ClearTailscaleKey()
		if err != nil {
			return err
		}
		if *asJSON {
			return printJSON(st)
		}
		fmt.Println("Cleared saved Tailscale auth key.")
		if st.EnvOverride {
			fmt.Println("Note: OMAMOX_TAILSCALE_AUTHKEY environment variable is still set on the daemon.")
		}
		return nil

	default:
		return fmt.Errorf("unknown tailscale subcommand %q (expected status, set-oauth, set-key, set-prefix, serve, clear-key)", sub)
	}
}

func applyTailscaleOptionFlags(client *api.Client, fs *flag.FlagSet, req *model.UpdateTailscaleRequest, tags, prefix string, noSSH bool) {
	setFlags := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { setFlags[f.Name] = true })

	if setFlags["tags"] {
		req.DefaultTags = strings.TrimSpace(tags)
	} else if cur, err := client.TailscaleStatus(); err == nil {
		req.DefaultTags = cur.DefaultTags
	}
	if setFlags["prefix"] {
		p := strings.TrimSpace(prefix)
		req.HostnamePrefix = &p
	}
	if setFlags["no-ssh"] {
		v := !noSSH
		req.TailscaleSSH = &v
	}
}

func printTailscaleStatus(st model.TailscaleConfig) {
	hostState := "not connected"
	if st.HostConnected {
		hostState = "connected"
	}
	fmt.Printf("Host Tailscale:  %s", hostState)
	if st.HostTailnet != "" {
		fmt.Printf(" (%s)", st.HostTailnet)
	}
	if st.HostTailscaleIP != "" {
		fmt.Printf(" — %s", st.HostTailscaleIP)
	}
	fmt.Println()

	if st.OAuthConfigured {
		fmt.Printf("OAuth Client:    %s (active — mints ephemeral single-use keys)\n", st.OAuthClientIDHint)
	} else {
		fmt.Printf("OAuth Client:    not configured (recommended: omamox tailscale set-oauth <id> --tags tag:omamox)\n")
	}

	if st.KeyHint != "" {
		src := "saved key"
		if st.EnvOverride {
			src = "env OMAMOX_TAILSCALE_AUTHKEY"
		}
		fmt.Printf("Auth Key:        %s (%s)\n", st.KeyHint, src)
	} else if !st.OAuthConfigured {
		fmt.Printf("Auth Key:        not configured (set with: omamox tailscale set-key tskey-auth-...)\n")
	} else {
		fmt.Printf("Auth Key:        (using OAuth client)\n")
	}
	if st.HostnamePrefix != "" {
		fmt.Printf("Hostname Prefix: %s\n", st.HostnamePrefix)
	} else {
		fmt.Printf("Hostname Prefix: (none)\n")
	}
	if st.DefaultTags != "" {
		fmt.Printf("Default Tags:    %s\n", st.DefaultTags)
	} else {
		fmt.Printf("Default Tags:    (none)\n")
	}
	fmt.Printf("Tailscale SSH:   %v\n", st.TailscaleSSH)
	if st.ServeEnabled {
		if st.ServeURL != "" {
			fmt.Printf("Tailscale Serve: enabled (%s)\n", st.ServeURL)
		} else {
			fmt.Printf("Tailscale Serve: enabled\n")
		}
	} else {
		fmt.Printf("Tailscale Serve: disabled (enable with: omamox tailscale serve on)\n")
	}
}

func cmdPool(client *api.Client, args []string) error {
	sub := "status"
	rest := args
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub, rest = args[0], args[1:]
	}

	switch sub {
	case "status":
		fs := flag.NewFlagSet("pool status", flag.ContinueOnError)
		asJSON := fs.Bool("json", false, "Print JSON output")
		if err := parseFlags(fs, rest); err != nil {
			return err
		}
		st, err := client.PoolStatus()
		if err != nil {
			return err
		}
		if *asJSON {
			return printJSON(st)
		}
		printPoolStatus(st)
		return nil

	case "set":
		fs := flag.NewFlagSet("pool set", flag.ContinueOnError)
		image := fs.String("image", "", "Base image name for standby VMs")
		mode := fs.String("mode", "", "Omarchy mode: tiny or full")
		preset := fs.String("preset", "", "Hardware preset: nano, small, medium, large")
		asJSON := fs.Bool("json", false, "Print JSON output")
		if err := parseFlags(fs, rest); err != nil {
			return err
		}
		if fs.NArg() < 1 {
			return errors.New("usage: omamox pool set <0-5> [--image base] [--preset small] [--mode tiny|full]")
		}
		target, err := strconv.Atoi(strings.TrimSpace(fs.Arg(0)))
		if err != nil || target < 0 || target > 5 {
			return fmt.Errorf("invalid pool target %q (must be an integer between 0 and 5)", fs.Arg(0))
		}

		setFlags := map[string]bool{}
		fs.Visit(func(f *flag.Flag) { setFlags[f.Name] = true })

		req := model.UpdatePoolRequest{Target: &target}
		if setFlags["image"] {
			v := strings.TrimSpace(*image)
			req.Image = &v
		}
		if setFlags["mode"] {
			v := strings.ToLower(strings.TrimSpace(*mode))
			req.Mode = &v
		}
		if setFlags["preset"] {
			v := strings.TrimSpace(*preset)
			req.Preset = &v
		}

		st, err := client.SetPoolConfig(req)
		if err != nil {
			return err
		}
		if *asJSON {
			return printJSON(st)
		}
		fmt.Printf("Updated standby pool target to %d (%s, %s, image=%s)\n", st.Target, st.Mode, st.Preset, st.Image)
		printPoolStatus(st)
		return nil

	case "drain":
		fs := flag.NewFlagSet("pool drain", flag.ContinueOnError)
		asJSON := fs.Bool("json", false, "Print JSON output")
		if err := parseFlags(fs, rest); err != nil {
			return err
		}
		st, err := client.DrainPool()
		if err != nil {
			return err
		}
		if *asJSON {
			return printJSON(st)
		}
		fmt.Println("Drained standby pool (target set to 0).")
		printPoolStatus(st)
		return nil

	default:
		return fmt.Errorf("unknown pool subcommand %q (expected status, set, drain)", sub)
	}
}

func printPoolStatus(st model.PoolStatus) {
	fmt.Printf("Standby Pool:   target=%d  ready=%d  warming=%d\n", st.Target, st.Ready, st.Warming)
	img := st.Image
	if img == "" {
		img = "(none)"
	}
	fmt.Printf("Profile:        image=%s  mode=%s  preset=%s\n", img, st.Mode, st.Preset)
	if st.LastError != "" {
		fmt.Printf("Last Error:     %s\n", st.LastError)
	}
	if len(st.Standbys) > 0 {
		fmt.Println()
		tw := newTabWriter()
		fmt.Fprintln(tw, "STANDBY\tSTATUS\tSTATE\tIMAGE\tMODE\tPRESET")
		for _, sb := range st.Standbys {
			status := "warming"
			if sb.Ready {
				status = "ready"
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", sb.Name, status, sb.State, sb.Image, sb.Mode, sb.Preset)
		}
		_ = tw.Flush()
	}
}

func cmdLogs(client *api.Client, args []string) error {
	fs := flag.NewFlagSet("logs", flag.ContinueOnError)
	lines := fs.Int("lines", 80, "Number of trailing log lines")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return errors.New("usage: omamox logs <name> [--lines 80]")
	}
	out, err := client.VMLogs(fs.Arg(0), *lines)
	if err != nil {
		return err
	}
	if out == "" {
		fmt.Println("(no logs yet)")
		return nil
	}
	fmt.Println(out)
	return nil
}

func cmdDoctor(cfg config.Config, addrOverride string, client *api.Client, args []string) error {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "Print JSON output")
	if err := parseFlags(fs, args); err != nil {
		return err
	}

	checks, err := client.Doctor()
	if err != nil {
		if isRemoteAddr(addrOverride) {
			return err
		}
		checks = qemu.Doctor(cfg.DataDir)
	}
	if *asJSON {
		return printJSON(checks)
	}

	allOK := true
	for _, c := range checks {
		icon := "✔"
		if !c.OK {
			if c.Optional {
				icon = "○"
			} else {
				icon, allOK = "✖", false
			}
		}
		fmt.Printf("  %s  %-22s %s\n", icon, c.Name, c.Detail)
		if !c.OK && c.FixHint != "" {
			fmt.Printf("     %-22s Fix: %s\n", "", c.FixHint)
		}
	}
	if allOK {
		fmt.Println("\nHost is ready to run Omarchy Tiny and Full Omarchy instances.")
	}
	return nil
}

var systemdEnvKeys = []string{
	"OMAMOX_LISTEN",
	"OMAMOX_DATA_DIR",
	"OMAMOX_RUNTIME_DIR",
	"OMAMOX_TOKEN",
	"OMAMOX_ALLOW_HOSTS",
}

func cmdSystemd(cfg config.Config, args []string) error {
	if len(args) < 1 {
		return errors.New("usage: omamox systemd print|install [--system] [--slice-mem-max 112G] [--snapshot-keep N] [--snapshot-schedule daily]")
	}
	sub, rest := args[0], args[1:]
	fs := flag.NewFlagSet("systemd "+sub, flag.ContinueOnError)
	systemMode := fs.Bool("system", false, "Install/print root system units in /etc/systemd/system (required for --isolate-network)")
	sliceMemMax := fs.String("slice-mem-max", "", "Override MemoryMax= for omamox-vms.slice in --system mode (e.g. 112G)")
	snapKeep := fs.Int("snapshot-keep", 0, "Install omamox-snapshot.timer retaining N daily disk-only snapshots per VM (--system mode)")
	snapSchedule := fs.String("snapshot-schedule", "daily", "systemd OnCalendar schedule for omamox-snapshot.timer")
	if err := parseFlags(fs, rest); err != nil {
		return err
	}

	exe, err := os.Executable()
	if err != nil {
		exe = "omamox"
	} else if resolved, rerr := filepath.EvalSymlinks(exe); rerr == nil {
		exe = resolved
	}

	if *systemMode {
		return cmdSystemdSystem(sub, exe, *sliceMemMax, *snapKeep, *snapSchedule)
	}

	unit := renderSystemdUnit(exe)
	shutdownUnit := renderSystemdShutdownUnit(exe)

	switch sub {
	case "print":
		fmt.Printf("# ~/.config/systemd/user/omamox.service\n%s\n# ~/.config/systemd/user/omamox-shutdown.service\n%s", unit, shutdownUnit)
		return nil
	case "install":
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		if envContent := renderSystemdEnvFile(os.Getenv); envContent != "" {
			envDir := filepath.Join(home, ".config", "omamox")
			if err := os.MkdirAll(envDir, 0o700); err != nil {
				return err
			}
			_ = os.Chmod(envDir, 0o700)
			envPath := filepath.Join(envDir, "daemon.env")
			if err := config.WriteFileAtomic(envPath, []byte(envContent), 0o600); err != nil {
				return fmt.Errorf("write %s: %w", envPath, err)
			}
			fmt.Printf("Wrote %s (0600)\n", envPath)
		}

		unitDir := filepath.Join(home, ".config", "systemd", "user")
		if err := os.MkdirAll(unitDir, 0o755); err != nil {
			return err
		}
		unitPath := filepath.Join(unitDir, "omamox.service")
		if err := os.WriteFile(unitPath, []byte(unit), 0o644); err != nil {
			return err
		}
		fmt.Printf("Wrote %s\n", unitPath)

		shutdownPath := filepath.Join(unitDir, "omamox-shutdown.service")
		if err := os.WriteFile(shutdownPath, []byte(shutdownUnit), 0o644); err != nil {
			return err
		}
		fmt.Printf("Wrote %s\n", shutdownPath)

		sc, err := exec.LookPath("systemctl")
		if err != nil {
			return fmt.Errorf("wrote %s and %s, but systemctl was not found in PATH", unitPath, shutdownPath)
		}
		if out, err := exec.Command(sc, "--user", "daemon-reload").CombinedOutput(); err != nil {
			return fmt.Errorf("systemctl --user daemon-reload failed: %s (%w)", strings.TrimSpace(string(out)), err)
		}
		wasActive := exec.Command(sc, "--user", "is-active", "--quiet", "omamox.service").Run() == nil
		if out, err := exec.Command(sc, "--user", "enable", "--now", "omamox.service", "omamox-shutdown.service").CombinedOutput(); err != nil {
			return fmt.Errorf("systemctl --user enable --now omamox.service omamox-shutdown.service failed: %s (%w)", strings.TrimSpace(string(out)), err)
		}
		if wasActive {
			if out, err := exec.Command(sc, "--user", "restart", "omamox.service").CombinedOutput(); err != nil {
				return fmt.Errorf("systemctl --user restart omamox.service failed: %s (%w)", strings.TrimSpace(string(out)), err)
			}
			fmt.Println("Updated and restarted omamox.service (running VMs preserved via KillMode=process) and enabled omamox-shutdown.service.")
		} else {
			fmt.Println("Enabled and started omamox.service and omamox-shutdown.service (systemd user units).")
		}
		waitForDaemonSocket(cfg.SocketPath, 5*time.Second)
		warnIfLingerDisabled()
		return nil
	default:
		return fmt.Errorf("unknown systemd subcommand %q (expected print or install)", sub)
	}
}

func defaultSystemSliceMemMax() string {
	info := qemu.HostStats("/", 0, 0, 0)
	totalGB := info.MemTotalBytes / (1 << 30)
	if totalGB > 20 {
		return fmt.Sprintf("%dG", totalGB-16)
	}
	if totalGB > 4 {
		return fmt.Sprintf("%dG", totalGB-2)
	}
	return ""
}

func cmdSystemdSystem(sub, exe, sliceMemMax string, snapKeep int, snapSchedule string) error {
	if snapKeep < 0 {
		return errors.New("--snapshot-keep must be >= 0")
	}
	if strings.TrimSpace(sliceMemMax) == "" {
		sliceMemMax = defaultSystemSliceMemMax()
	}
	dataDir := strings.TrimSpace(os.Getenv("OMAMOX_DATA_DIR"))
	if dataDir == "" {
		dataDir = "/var/lib/omamox"
	}
	runDir := strings.TrimSpace(os.Getenv("OMAMOX_RUNTIME_DIR"))
	if runDir == "" {
		runDir = "/run/omamox"
	}
	listen := strings.TrimSpace(os.Getenv("OMAMOX_LISTEN"))
	if listen == "" {
		listen = config.DefaultListenAddr
	}

	unit := renderSystemSystemdUnit(exe, dataDir, runDir, listen)
	shutdownUnit := renderSystemSystemdShutdownUnit(exe, dataDir, runDir)
	sliceUnit := renderSystemVMSliceUnit(sliceMemMax)
	var snapSvc, snapTimer string
	if snapKeep > 0 {
		snapSvc = renderSystemSnapshotServiceUnit(exe, dataDir, runDir, snapKeep)
		snapTimer = renderSystemSnapshotTimerUnit(snapSchedule)
	}

	switch sub {
	case "print":
		fmt.Printf("# /etc/systemd/system/omamox.service\n%s\n# /etc/systemd/system/omamox-shutdown.service\n%s\n# /etc/systemd/system/%s\n%s",
			unit, shutdownUnit, qemu.DefaultIsolatedSlice, sliceUnit)
		if snapKeep > 0 {
			fmt.Printf("\n# /etc/systemd/system/omamox-snapshot.service\n%s\n# /etc/systemd/system/omamox-snapshot.timer\n%s", snapSvc, snapTimer)
		}
		return nil

	case "install":
		if os.Geteuid() != 0 {
			return errors.New("omamox daemon install --system requires root privileges (run with sudo)")
		}
		const unitDir = "/etc/systemd/system"
		files := [][2]string{
			{filepath.Join(unitDir, "omamox.service"), unit},
			{filepath.Join(unitDir, "omamox-shutdown.service"), shutdownUnit},
			{filepath.Join(unitDir, qemu.DefaultIsolatedSlice), sliceUnit},
		}
		enableUnits := []string{"omamox.service", "omamox-shutdown.service"}
		if snapKeep > 0 {
			files = append(files,
				[2]string{filepath.Join(unitDir, "omamox-snapshot.service"), snapSvc},
				[2]string{filepath.Join(unitDir, "omamox-snapshot.timer"), snapTimer},
			)
			enableUnits = append(enableUnits, "omamox-snapshot.timer")
		}
		for _, f := range files {
			if err := os.WriteFile(f[0], []byte(f[1]), 0o644); err != nil {
				return fmt.Errorf("write %s: %w", f[0], err)
			}
			fmt.Printf("Wrote %s\n", f[0])
		}

		sc, err := exec.LookPath("systemctl")
		if err != nil {
			return errors.New("wrote system units to /etc/systemd/system, but systemctl was not found in PATH")
		}
		if out, err := exec.Command(sc, "daemon-reload").CombinedOutput(); err != nil {
			return fmt.Errorf("systemctl daemon-reload failed: %s (%w)", strings.TrimSpace(string(out)), err)
		}
		wasActive := exec.Command(sc, "is-active", "--quiet", "omamox.service").Run() == nil
		enArgs := append([]string{"enable", "--now"}, enableUnits...)
		if out, err := exec.Command(sc, enArgs...).CombinedOutput(); err != nil {
			return fmt.Errorf("systemctl %s failed: %s (%w)", strings.Join(enArgs, " "), strings.TrimSpace(string(out)), err)
		}
		if wasActive {
			if out, err := exec.Command(sc, "restart", "omamox.service").CombinedOutput(); err != nil {
				return fmt.Errorf("systemctl restart omamox.service failed: %s (%w)", strings.TrimSpace(string(out)), err)
			}
			fmt.Printf("Updated and restarted omamox.service (running VMs preserved via KillMode=process) and enabled %s.\n", strings.Join(enableUnits, ", "))
		} else {
			fmt.Printf("Enabled and started system units: %s.\n", strings.Join(enableUnits, ", "))
		}
		waitForDaemonSocket(filepath.Join(runDir, "omamoxd.sock"), 5*time.Second)
		return nil

	default:
		return fmt.Errorf("unknown systemd subcommand %q (expected print or install)", sub)
	}
}

func renderSystemSystemdUnit(exe, dataDir, runDir, listen string) string {
	return fmt.Sprintf(`[Unit]
Description=Omamox QEMU Hypervisor
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
Environment=OMAMOX_DATA_DIR=%s
Environment=OMAMOX_RUNTIME_DIR=%s
Environment=OMAMOX_LISTEN=%s
EnvironmentFile=-/etc/omamox/daemon.env
ExecStart=%s daemon
KillMode=process
Restart=on-failure
RestartSec=2

[Install]
WantedBy=multi-user.target
`, systemdEnvValue(dataDir), systemdEnvValue(runDir), systemdEnvValue(listen), systemdQuote(exe))
}

func renderSystemSystemdShutdownUnit(exe, dataDir, runDir string) string {
	return fmt.Sprintf(`[Unit]
Description=Gracefully shut down running Omamox VMs on host reboot/poweroff
After=omamox.service

[Service]
Type=oneshot
RemainAfterExit=yes
Environment=OMAMOX_DATA_DIR=%s
Environment=OMAMOX_RUNTIME_DIR=%s
ExecStart=/bin/true
ExecStop=%s shutdown
TimeoutStopSec=90

[Install]
WantedBy=multi-user.target
`, systemdEnvValue(dataDir), systemdEnvValue(runDir), systemdQuote(exe))
}

func renderSystemVMSliceUnit(memMax string) string {
	memLine := ""
	if strings.TrimSpace(memMax) != "" {
		memLine = "MemoryMax=" + strings.TrimSpace(memMax) + "\n"
	}
	return fmt.Sprintf(`[Unit]
Description=Aggregate resource limits for isolated Omamox VMs

[Slice]
%sCPUWeight=50
IOWeight=50
`, memLine)
}

func renderSystemSnapshotServiceUnit(exe, dataDir, runDir string, keep int) string {
	return fmt.Sprintf(`[Unit]
Description=Scheduled disk-only snapshots for running Omamox VMs
After=omamox.service

[Service]
Type=oneshot
Environment=OMAMOX_DATA_DIR=%s
Environment=OMAMOX_RUNTIME_DIR=%s
ExecStart=%s snap all --disk-only --keep %d
`, systemdEnvValue(dataDir), systemdEnvValue(runDir), systemdQuote(exe), keep)
}

func renderSystemSnapshotTimerUnit(schedule string) string {
	schedule = strings.TrimSpace(schedule)
	if schedule == "" {
		schedule = "daily"
	}
	return fmt.Sprintf(`[Unit]
Description=Scheduled Omamox VM snapshots

[Timer]
OnCalendar=%s
RandomizedDelaySec=15m
Persistent=true

[Install]
WantedBy=timers.target
`, schedule)
}

func renderSystemdEnvFile(getenv func(string) string) string {
	var b strings.Builder
	for _, k := range systemdEnvKeys {
		if v := strings.TrimSpace(getenv(k)); v != "" {
			fmt.Fprintf(&b, "%s=%s\n", k, systemdEnvValue(v))
		}
	}
	return b.String()
}

func systemdEnvValue(v string) string {
	if strings.ContainsAny(v, " \t\n\"'\\") {
		return systemdQuote(v)
	}
	return v
}

func systemdQuote(s string) string {
	replacer := strings.NewReplacer(`\`, `\\`, `"`, `\"`)
	return `"` + replacer.Replace(s) + `"`
}

func warnIfLingerDisabled() {
	lc, err := exec.LookPath("loginctl")
	if err != nil {
		return
	}
	user := strings.TrimSpace(os.Getenv("USER"))
	if user == "" {
		return
	}
	out, err := exec.Command(lc, "show-user", user, "-p", "Linger").Output()
	if err != nil {
		return
	}
	if strings.EqualFold(strings.TrimSpace(string(out)), "Linger=no") {
		fmt.Fprintf(os.Stderr, "\nNote: systemd user lingering is disabled for %s (VMs will stop on logout and won't auto-start on boot).\n", user)
		fmt.Fprintf(os.Stderr, "      Enable with: sudo loginctl enable-linger %s\n", user)
	}
}

func renderSystemdUnit(exe string) string {
	return fmt.Sprintf(`[Unit]
Description=Omamox QEMU Hypervisor & Web UI for Omarchy
After=network-online.target graphical-session.target
Wants=network-online.target

[Service]
Type=simple
EnvironmentFile=-%%h/.config/omamox/daemon.env
ExecStart=%s daemon
KillMode=process
Restart=on-failure
RestartSec=2
PassEnvironment=WAYLAND_DISPLAY DISPLAY XDG_RUNTIME_DIR HYPRLAND_INSTANCE_SIGNATURE XDG_CURRENT_DESKTOP DBUS_SESSION_BUS_ADDRESS

[Install]
WantedBy=default.target
`, systemdQuote(exe))
}

func renderSystemdShutdownUnit(exe string) string {
	return fmt.Sprintf(`[Unit]
Description=Gracefully shut down running Omamox VMs on logout/poweroff
After=omamox.service

[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=/bin/true
ExecStop=%s shutdown
TimeoutStopSec=30

[Install]
WantedBy=default.target
`, systemdQuote(exe))
}

// --- Helpers ---

type stringSliceFlag []string

func (s *stringSliceFlag) String() string { return strings.Join(*s, ",") }
func (s *stringSliceFlag) Set(val string) error {
	*s = append(*s, val)
	return nil
}

func newTabWriter() *tabwriter.Writer {
	return tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
}

// parseFlags discovers boolean flags from fs automatically, reorders flags before positional
// arguments, and parses args.
func parseFlags(fs *flag.FlagSet, args []string) error {
	boolFlags := map[string]bool{}
	fs.VisitAll(func(f *flag.Flag) {
		if bf, ok := f.Value.(interface{ IsBoolFlag() bool }); ok && bf.IsBoolFlag() {
			boolFlags[f.Name] = true
		}
	})
	return fs.Parse(reorderFlags(args, boolFlags))
}

// reorderFlags moves flags before positional arguments so Go's flag.FlagSet accepts
// both `omamox new dev1 --mode full` and `omamox new --mode full dev1`.
func reorderFlags(args []string, boolFlags map[string]bool) []string {
	var flags, pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			pos = append(pos, args[i:]...)
			break
		}
		if strings.HasPrefix(a, "-") && a != "-" && !isNegativeNumberArg(a) {
			flags = append(flags, a)
			if !strings.Contains(a, "=") {
				name := strings.TrimLeft(a, "-")
				if name != "h" && name != "help" && !boolFlags[name] && i+1 < len(args) {
					i++
					flags = append(flags, args[i])
				}
			}
			continue
		}
		pos = append(pos, a)
	}
	return append(flags, pos...)
}

func isNegativeNumberArg(s string) bool {
	if len(s) < 2 || s[0] != '-' {
		return false
	}
	return (s[1] >= '0' && s[1] <= '9') || s[1] == '.'
}

func expandHome(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			if p == "~" {
				return home
			}
			return filepath.Join(home, p[2:])
		}
	}
	return p
}

func isRemoteAddr(addrOverride string) bool {
	return strings.TrimSpace(addrOverride) != "" || strings.TrimSpace(os.Getenv("OMAMOX_ADDR")) != ""
}

func isLoopbackListenAddr(listenAddr string) bool {
	host, _, err := net.SplitHostPort(listenAddr)
	if err != nil {
		host = listenAddr
	}
	host = strings.TrimSpace(host)
	if strings.EqualFold(host, "localhost") {
		return true
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback()
	}
	return false
}

func looksLikeSharePath(s string) bool {
	return s == "~" || strings.HasPrefix(s, "~/") || strings.HasPrefix(s, "/") ||
		strings.HasPrefix(s, "./") || strings.HasPrefix(s, "../") || strings.Contains(s, "/")
}

func deriveShareTag(hostPath string, used map[string]bool) string {
	base := strings.ToLower(filepath.Base(filepath.Clean(hostPath)))
	var b strings.Builder
	prevDash := false
	for _, r := range base {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '.':
			b.WriteRune(r)
			prevDash = false
		default:
			if !prevDash && b.Len() > 0 {
				b.WriteByte('-')
				prevDash = true
			}
		}
	}
	tag := strings.Trim(strings.ReplaceAll(b.String(), "..", "-"), "-.")
	if tag == "" || !((tag[0] >= 'a' && tag[0] <= 'z') || (tag[0] >= '0' && tag[0] <= '9')) {
		tag = "share"
	}
	if len(tag) > 63 {
		tag = tag[:63]
	}
	if !used[tag] {
		used[tag] = true
		return tag
	}
	for i := 2; i < 1000; i++ {
		suffix := fmt.Sprintf("-%d", i)
		prefix := tag
		if len(prefix)+len(suffix) > 63 {
			prefix = prefix[:63-len(suffix)]
		}
		cand := prefix + suffix
		if !used[cand] {
			used[cand] = true
			return cand
		}
	}
	used[tag] = true
	return tag
}

func parseShares(raw []string) ([]model.ShareMount, error) {
	out := make([]model.ShareMount, 0, len(raw))
	usedTags := make(map[string]bool, len(raw))
	for _, spec := range raw {
		spec = strings.TrimSpace(spec)
		if spec == "" {
			return nil, fmt.Errorf("invalid --share %q (expected [tag:]/host/path[:ro])", spec)
		}
		var tag, rawPath string
		var readOnly bool
		parts := strings.Split(spec, ":")
		switch len(parts) {
		case 1:
			rawPath = parts[0]
		case 2:
			if (strings.EqualFold(parts[1], "ro") || strings.EqualFold(parts[1], "rw")) && looksLikeSharePath(parts[0]) {
				rawPath = parts[0]
				readOnly = strings.EqualFold(parts[1], "ro")
			} else {
				tag = parts[0]
				rawPath = parts[1]
			}
		case 3:
			tag = parts[0]
			rawPath = parts[1]
			readOnly = strings.EqualFold(parts[2], "ro")
		default:
			return nil, fmt.Errorf("invalid --share %q (expected [tag:]/host/path[:ro])", spec)
		}

		if strings.TrimSpace(rawPath) == "" {
			return nil, fmt.Errorf("invalid --share %q (expected [tag:]/host/path[:ro])", spec)
		}
		hostPath := expandHome(rawPath)
		if abs, err := filepath.Abs(hostPath); err == nil {
			hostPath = abs
		}
		if tag == "" {
			tag = deriveShareTag(hostPath, usedTags)
		} else {
			usedTags[tag] = true
		}
		out = append(out, model.ShareMount{
			Tag:      tag,
			HostPath: hostPath,
			ReadOnly: readOnly,
		})
	}
	return out, nil
}

func parsePorts(raw []string) ([]model.PortForward, error) {
	out := make([]model.PortForward, 0, len(raw))
	for _, spec := range raw {
		proto := "tcp"
		parts := strings.Split(spec, ":")
		if len(parts) == 3 {
			proto, parts = strings.ToLower(parts[0]), parts[1:]
		}
		if len(parts) != 2 {
			return nil, fmt.Errorf("invalid --port %q (expected [tcp|udp:]hostPort:guestPort)", spec)
		}
		if proto != "tcp" && proto != "udp" {
			return nil, fmt.Errorf("invalid --port %q (protocol must be tcp or udp)", spec)
		}
		hp, err1 := strconv.Atoi(parts[0])
		gp, err2 := strconv.Atoi(parts[1])
		if err1 != nil || err2 != nil || hp < 1 || hp > 65535 || gp < 1 || gp > 65535 {
			return nil, fmt.Errorf("invalid --port %q (ports must be between 1 and 65535)", spec)
		}
		out = append(out, model.PortForward{
			Protocol:  proto,
			HostIP:    "127.0.0.1",
			HostPort:  hp,
			GuestPort: gp,
		})
	}
	return out, nil
}

func vmMode(vm *model.VM) string {
	if vm.Mode != "" {
		return vm.Mode
	}
	if vm.TinyMode {
		return "tiny"
	}
	return "full"
}

func vmUsageCol(vm *model.VM) string {
	if vm.State == model.StateRunning && (vm.MemRSSBytes > 0 || vm.CPUPercent > 0) {
		return fmt.Sprintf("%s / %s (%.1f%%)", formatCompactMem(vm.MemRSSBytes), formatCompactMemMB(vm.MemoryMB), vm.CPUPercent)
	}
	return fmt.Sprintf("%s (%dc/%s)", vm.Preset, vm.VCPUs, formatCompactMemMB(vm.MemoryMB))
}

func formatCompactMem(bytes uint64) string {
	const (
		miB = 1024 * 1024
		giB = 1024 * miB
	)
	if bytes >= giB {
		v := float64(bytes) / float64(giB)
		if v == float64(int(v)) {
			return fmt.Sprintf("%dG", int(v))
		}
		return fmt.Sprintf("%.1fG", v)
	}
	return fmt.Sprintf("%dM", (bytes+miB/2)/miB)
}

func formatCompactMemMB(mb int) string {
	if mb >= 1024 {
		if mb%1024 == 0 {
			return fmt.Sprintf("%dG", mb/1024)
		}
		return fmt.Sprintf("%.1fG", float64(mb)/1024.0)
	}
	return fmt.Sprintf("%dM", mb)
}

func vmEndpoint(vm *model.VM) string {
	if len(vm.GuestIPs) > 0 {
		if vm.NetworkMode == "bridge" {
			return fmt.Sprintf("%s:22", vm.GuestIPs[0])
		}
		if vm.SSHPort > 0 {
			return fmt.Sprintf("%s (127.0.0.1:%d)", vm.GuestIPs[0], vm.SSHPort)
		}
		return vm.GuestIPs[0]
	}
	if vm.SSHPort > 0 {
		return fmt.Sprintf("127.0.0.1:%d", vm.SSHPort)
	}
	return "-"
}

func vmTailnetCol(vm *model.VM) string {
	if vm.TailscaleIP != "" {
		return vm.TailscaleIP
	}
	if vm.Tailscale {
		if vm.State == model.StateRunning || vm.State == model.StateStarting {
			return "enrolling"
		}
		return "enabled"
	}
	return "-"
}

func vmUptime(vm *model.VM) string {
	if vm.State != model.StateRunning || vm.StartedAt == nil || vm.StartedAt.IsZero() {
		return "-"
	}
	d := time.Since(*vm.StartedAt).Round(time.Second)
	if d < time.Minute {
		return fmt.Sprintf("%ds", int(d.Seconds()))
	}
	if d < time.Hour {
		return fmt.Sprintf("%dm%ds", int(d.Minutes()), int(d.Seconds())%60)
	}
	h, m := int(d.Hours()), int(d.Minutes())%60
	if h >= 24 {
		return fmt.Sprintf("%dd%dh", h/24, h%24)
	}
	return fmt.Sprintf("%dh%dm", h, m)
}

func formatBytes(b uint64) string {
	const (
		kiB = 1024
		miB = 1024 * kiB
		giB = 1024 * miB
	)
	switch {
	case b >= giB:
		return fmt.Sprintf("%.1f GiB", float64(b)/float64(giB))
	case b >= miB:
		return fmt.Sprintf("%.1f MiB", float64(b)/float64(miB))
	case b >= kiB:
		return fmt.Sprintf("%.1f KiB", float64(b)/float64(kiB))
	default:
		return fmt.Sprintf("%d B", b)
	}
}

func splitCSV(raw string) []string {
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if s := strings.TrimSpace(part); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func normalizeWebURL(listenAddr string) string {
	listenAddr = strings.TrimSpace(listenAddr)
	if listenAddr == "" {
		listenAddr = config.DefaultListenAddr
	}
	if strings.HasPrefix(listenAddr, "0.0.0.0:") {
		return "http://127.0.0.1:" + strings.TrimPrefix(listenAddr, "0.0.0.0:")
	}
	if strings.HasPrefix(listenAddr, "[::]:") {
		return "http://127.0.0.1:" + strings.TrimPrefix(listenAddr, "[::]:")
	}
	if strings.HasPrefix(listenAddr, ":") {
		return "http://127.0.0.1" + listenAddr
	}
	return "http://" + listenAddr
}

func waitForVMSSH(ctx context.Context, client *api.Client, vm *model.VM, timeout time.Duration, quiet bool) error {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	start := time.Now()
	deadline := start.Add(timeout)
	cur := vm

	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if latest, err := client.GetVM(cur.Name); err == nil {
			cur = latest
		}
		if cur.State != model.StateRunning && cur.State != model.StateStarting {
			return fmt.Errorf("instance %q entered state %s while waiting for SSH", cur.Name, cur.State)
		}
		if st, err := client.SSHReady(cur.Name); err == nil && st.Ready {
			if !quiet {
				fmt.Printf("SSH ready in %s — run: omamox ssh %s\n", formatDuration(time.Since(start)), cur.Name)
			}
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out after %s waiting for %s SSH (try 'omamox console %s' or 'omamox logs %s')",
				formatDuration(timeout), cur.Name, cur.Name, cur.Name)
		}
		timer := time.NewTimer(200 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func formatDuration(d time.Duration) string {
	if d < time.Second {
		return fmt.Sprintf("%dms", max(d.Milliseconds(), 1))
	}
	if d < time.Minute {
		return fmt.Sprintf("%.1fs", d.Seconds())
	}
	return d.Round(time.Second).String()
}

func printJSON(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}
