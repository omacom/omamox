# Omamox

**A lean, single-binary QEMU hypervisor and native desktop app for Omarchy Tiny and Full Omarchy.**

Run Omamox on your daily-driver **Omarchy** desktop as a personal workstation hypervisor, or deploy the single `omamox` Go binary on a headless **Omarchy Tiny** server as a shared DevBox hypervisor for your team or homelab. Everything you can do in the native desktop app can also be done from the CLI, the embedded Web UI, or the built-in MCP server for AI agents.

![Virtual Omarchy — Native Qt6 App with Terminal and Agent Chat Drawer](docs/screenshots/app-agent-dark.png)

## Highlights

- **Single Go binary, zero external Go deps**: Daemon, CLI, WebSocket server, Linux PTY bridge, NoCloud ISO9660 generator, Ed25519 SSH key manager, pure-Go QR & PPM→PNG encoder, stdio MCP server, live Omarchy theme sync, and offline Web UI compiled into one `omamox` binary (`x86_64` & `aarch64`).
- **Native Qt6 Desktop App (`omamox-app`)**: GPU-accelerated embedded terminal (`libghostty-vt`), embedded **Screen** view (native **Gliff** H.264 stream with automatic QEMU VNC fallback), collapsible right-side **Agent Chat drawer** (Claude Code, Codex, Antigravity, OpenCode, Pi, Local), multi-host switcher, live dark/light Omarchy theme sync, and **hold `Alt`** in New VM to launch disposable instances.
- **Omarchy Cloud Tiny & Full**: Pulls nightly `omarchy-cloud` (`x86_64` & `aarch64`) straight from `nightly.omarchy.org` with SHA-256 verification. Defaults to lean **Tiny** (~350 MB idle) in sudoless mode, or switch to **Full (Quickshell)** with `--full` (or live inside the guest via `omarchy system tiny off`).
- **Instant Scratch VMs & Warm Standby**: Keep a pre-booted, paused Tiny standby ready for <1s disposable launches from the CLI (`omamox run --rm`, `omamox run --rm --control`) or the native Omarchy bar panel.
- **Complete Agentic Driving (CLI & MCP)**: Built-in stdio MCP server (`omamox mcp [--vm <name>]`), `omamox agent <vm>`, QEMU Guest Agent `exec` and `file read|write`, QMP `screenshot`, `click`/`mouse`, `send-key`, `type`, `wait`, `logs`, and H.264 MP4 display recording (`omamox record`).
- **Shared DevBox Isolation**: Network isolation (`--isolate-network`), zero-secret Tailscale OAuth minting, Pure Tailscale SSH (`--pure-tailscale-ssh` / `--no-ssh-forward`), `--no-accept-routes`, host-wide defaults, and named remote hosts (`--host`).
- **Templates, Shareable Markdown Recipes & Fleet Ops**: Seal VMs into Layer-2 base templates (`omamox template save`), launch repeatable setups from single-file Markdown recipes (`omamox recipe`), and run parallel updates across hosts (`omamox fleet update --snapshot-before`).

## Screenshots

| Embedded Screen (Gliff / VNC) | Light Theme + Agent Chat |
|---|---|
| ![Embedded Screen](docs/screenshots/app-screen.png) | ![Light Theme](docs/screenshots/app-agent-light.png) |

| Streamlined New VM | Omarchy Bar Panel |
|---|---|
| ![New VM Dialog](docs/screenshots/app-new-vm.png) | ![Omarchy Bar Panel](docs/screenshots/bar-panel.png) |

## Personal Workstation

```bash
# 1. Check KVM, QEMU, OVMF, and host readiness
omamox daemon doctor

# 2. Install & enable the systemd user service
omamox daemon install

# 3. Pull the latest Omarchy Cloud image (x86_64 or aarch64)
omamox image pull omarchy-cloud

# 4. Launch the native desktop app (or embedded Web UI with 'omamox open')
omamox-app

# 5. Launch disposable scratch instances (auto-deleted on exit)
omamox run --rm              # SSH terminal
omamox run --rm --control    # Native desktop via Gliff
```

Every `omamox` subcommand is also available natively as **`omarchy vm ...`** via the `omarchy-vm` wrapper, and the native Quickshell Omarchy bar panel lives in [`packaging/omarchy-panel/`](packaging/omarchy-panel/).

**TCP authentication is enabled automatically** with a `0600` token at `~/.local/share/omamox/keys/api.token` to protect the host against QEMU guest loopback access (`10.0.2.2`) and DNS rebinding. Local CLI commands use the Unix socket (`omamoxd.sock`) with zero prompts; `omamox open` auto-unlocks the browser.

## Shared DevBox Hypervisor

Turn a bare-metal **Omarchy Tiny** server into a locked-down multi-VM DevBox host:

```bash
# 1. Install system units (omamox.service, omamox-shutdown.service, omamox-vms.slice, and optional daily snapshots)
sudo omamox daemon install --system --snapshot-keep 6

# 2. Configure zero-secret Tailscale OAuth (or pass per-VM one-shot --tailscale-key from ops) & Tailscale Serve HTTPS
OMAMOX_TAILSCALE_OAUTH_SECRET=tskey-client-... \
  omamox tailscale set-oauth kClientId --tags tag:omamox --prefix devbox1
omamox tailscale serve on

# 3. Enforce host-wide isolation, headless display, Pure Tailscale SSH, sizing, and quotas for all new VMs
omamox defaults set \
  --isolate-network \
  --pure-tailscale-ssh \
  --no-accept-routes \
  --headless \
  --vcpus 8 --mem 16384 --disk 150 \
  --host-mem-reserve 16384 --host-disk-reserve 50 \
  --snapshot-keep 6 \
  --cloud-init ./team-base.sh

# 4. Register the remote hypervisor on your ops workstation / laptop
omamox host add devbox https://devbox1.<tailnet>.ts.net --token <api-token> --default
omamox ls                      # Queries devbox over HTTPS
omamox ssh dev1                # Connects directly via tailscale ssh
omamox console dev1            # Streams serial console remotely over HTTPS WebSocket
omamox snap create dev1 --disk-only --keep 6  # Quiesced live disk-only snapshot + prune
```

- **`--isolate-network`**: Launches each VM in a hardened transient system systemd service (`omamox-vms.slice`) under a dedicated per-VM unprivileged Linux user (`60100–60999`), QEMU seccomp `-sandbox`, strict filesystem/device/socket sandboxing, per-VM `MemoryMax`/`TasksMax`, and cgroup v2 BPF `IPAddressDeny` blocking loopback, RFC1918, CGNAT/Tailscale, link-local, and host subnets while keeping outbound internet and Tailscale working.
- **`--pure-tailscale-ssh` / `--no-ssh-forward`**: Disables host loopback SSH forwarding (`SSHPort = 0`) and masks `sshd` inside the guest; access flows exclusively through Tailscale SSH ACLs.
- **`--no-accept-routes`**: Passes `--accept-routes=false` to `tailscale up` so guests cannot reach advertised corporate/LAN subnets.
- **`--headless`**: Runs QEMU with `-vga none -display none` (no `virtio-vga`, VNC, or USB tablet/kbd devices), requiring only `qemu-base` on headless servers.

## Agentic Driving, MCP & Video Recording

Drive any VM from the right-side **Agent** drawer (`Ctrl+Shift+A`) in `omamox-app`, directly from the CLI, or via the built-in stdio **MCP server** (`omamox mcp`):

```bash
# Drive a VM directly with your configured Omarchy coding agent
omamox agent ls
omamox agent dev1 --agent claude "Install Postgres and run the test suite"

# Run the built-in stdio MCP server (pre-bound to a VM or targeting a remote host)
omamox mcp [--vm dev1] [--host devbox]

# Direct CLI primitives (full GUI parity)
omamox wait dev1 --for agent --timeout 60
omamox exec dev1 -- systemctl --failed
omamox file read dev1 /etc/hostname
omamox file write dev1 /tmp/hello.txt --from ./hello.txt
omamox screenshot dev1 --out shot.png
omamox click dev1 640 400
omamox mouse dev1 scroll 640 400 --scroll-y 3
omamox send-key dev1 ctrl alt f2
omamox type dev1 "ls -la" --enter
omamox record start dev1 --out demo.mp4 --fps 10
omamox record stop dev1

# Ephemeral recorded run (auto-stops & saves MP4 before cleanup)
omamox run --rm --record demo.mp4
```

## Templates, Shareable Recipes & Fleet Updates

**Layer-2 Templates** seal any customized VM into a reusable copy-on-write base image:

```bash
omamox template save dev1 team-base --desc "Omarchy Cloud + team tools"
omamox template ls
omamox new alice --image team-base
```

**Recipes** are single-file Markdown blueprints (YAML frontmatter + `#cloud-config` or `#!/bin/bash` fenced block):

```bash
omamox recipe ls
omamox recipe show pihole
omamox recipe pull https://example.com/recipes/dev-sandbox.md
omamox new dns1 --recipe pihole
omamox new custom1 --cloud-init ./setup.sh --disposable
```

**Fleet Operations** span `local` and all saved remote hosts in `~/.config/omamox/hosts.json`:

```bash
omamox fleet ls                                        # Unified HOST / VM / STATE / IP / TAILSCALE table
omamox fleet exec -- uname -r                          # Bounded parallel exec via QEMU Guest Agent
omamox fleet update --snapshot-before                  # Snapshot pre-update-YYYYMMDD-HHMM + run updates
omamox fleet update --host devbox --snapshot-before    # Scope to one hypervisor
```

## Windows 11, Dual-GPU VFIO Gaming & Disposable Masters

Omamox supports **Windows 11** VMs with Hyper-V enlightenments, NVIDIA Code 43 bypass, UEFI Secure Boot, `swtpm` TPM 2.0, dual-GPU VFIO passthrough (e.g. ROG Zephyrus G14 / hybrid laptops), Looking Glass IVSHMEM, unattended `Autounattend.xml` installs, and **disposable master templates** that preserve Secure Boot `OVMF_VARS` + TPM 2.0 state:

```bash
omamox gpu ls
omamox image pull virtio-win
omamox image import win11-iso ~/Downloads/Win11_x64.iso
omamox new win11-setup --windows --iso win11-iso --virtio-iso virtio-win \
  --vcpus 8 --mem 16384 --disk 80 --user gamer --password "changeme"
omamox template save win11-setup win11-master --sysprep --desc "Clean Windows 11 gaming master"
omamox run --rm --windows --image win11-master \
  --vcpus 8 --mem 16384 --pci 01:00.0,01:00.1 --looking-glass 64
```

Requires `swtpm`, `edk2-ovmf`, and IOMMU + `vfio-pci` binding for secondary GPU passthrough.

## Requirements & Building from Source

On Arch / Omarchy:

```bash
# Headless server / CLI with native UEFI firmware
case $(uname -m) in
  aarch64) sudo pacman -S --needed qemu-base edk2-aarch64 openssh ;;
  x86_64)  sudo pacman -S --needed qemu-base edk2-ovmf openssh ;;
esac

# Additional QEMU display modules for non-headless VNC/Screen VMs
sudo pacman -S --needed qemu-hw-display-virtio-vga qemu-hw-display-virtio-gpu qemu-hw-display-virtio-gpu-pci

# Native Qt6 desktop app (additional)
sudo pacman -S --needed qt6-base qt6-declarative qt6-wayland libghostty-vt ffmpeg cmake
```

Optional: `gliff` (native Hyprland remote desktop), `tailscale` (Tailnet enrollment & Serve).

Build and install from source (Go 1.24+):

```bash
make build
make app          # Builds app/build/omamox-app via CMake (-j4)
make test
sudo make install PREFIX=/usr   # Installs omamox + omarchy-vm (enables 'omarchy vm ...')
```

Arch packaging files (`PKGBUILD`, `omarchy-vm`, `omamox.service`, `omamox-shutdown.service`, `virtual-omarchy.desktop`) live in [`packaging/arch/`](packaging/arch/).

### Environment Variables

| Variable | Default | Purpose |
|---|---|---|
| `OMAMOX_HOST` | *(local or default host)* | Saved remote host name from `~/.config/omamox/hosts.json` |
| `OMAMOX_LISTEN` | `127.0.0.1:8090` | Daemon HTTP + WebSocket listen address |
| `OMAMOX_TOKEN` | *(auto-generated `0600`)* | Override TCP API token (defaults to `~/.local/share/omamox/keys/api.token`) |
| `OMAMOX_ALLOW_HOSTS` | *(loopback, host, Tailnet)* | Extra comma-separated `Host` headers allowed on TCP requests |
| `OMAMOX_ADDR` | *(Unix socket)* | Direct daemon URL override (`https://host` or `http://host:8090`) |
| `OMAMOX_DATA_DIR` | `~/.local/share/omamox` | State, images, VMs, recipes, recordings, keys, and `ssh_config` |
| `OMAMOX_RUNTIME_DIR` | `$XDG_RUNTIME_DIR/omamox` | Daemon and QEMU runtime sockets |
| `OMAMOX_TAILSCALE_AUTHKEY` | *(empty)* | Env override for VM Tailscale auth key |
| `OMAMOX_TAILSCALE_OAUTH_SECRET` | *(empty)* | Tailscale OAuth client secret read by `omamox tailscale set-oauth` |
| `OMAMOX_CLOUD_IMAGE_URL` | *(manifest)* | Override HTTPS URL used by `omamox image pull omarchy-cloud` |

## License

[MIT](LICENSE)
