package api

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"omamox/internal/bootanim"
	"omamox/internal/config"
	"omamox/internal/manager"
	"omamox/internal/model"
	"omamox/internal/pty"
	"omamox/internal/qemu"
	"omamox/internal/qr"
	"omamox/internal/theme"
	"omamox/internal/ws"
)

const (
	sessionCookieName   = "omamox_session"
	sessionCookieMaxAge = 2592000 // 30 days
	maxPendingTermInput = 4096
)

type unixConnCtxKey struct{}

// AuthStatus reports whether the current transport requires token auth and whether
// the caller is currently authenticated.
type AuthStatus struct {
	AuthRequired  bool   `json:"auth_required"`
	Authenticated bool   `json:"authenticated"`
	ListenAddr    string `json:"listen_addr,omitempty"`
}

// SSHReadyStatus reports whether a VM's SSH daemon is accepting connections from the host.
type SSHReadyStatus struct {
	Ready bool   `json:"ready"`
	Host  string `json:"host"`
	Port  int    `json:"port"`
}

// AuthQR contains the phone unlock URL, pure-SVG QR code, and Tailscale Serve status.
type AuthQR struct {
	URL          string `json:"url"`
	SVG          string `json:"svg"`
	ServeEnabled bool   `json:"serve_enabled"`
	ServeURL     string `json:"serve_url"`
}

// ShutdownResult reports the outcome of POST /api/v1/system/shutdown.
type ShutdownResult struct {
	Stopped bool     `json:"stopped"`
	Errors  []string `json:"errors"`
}

// EnsureAPIToken loads an existing API token from path (enforcing 0600 permissions)
// or generates a new 32-byte random hex token atomically on first startup.
func EnsureAPIToken(path string) (string, error) {
	if raw, err := os.ReadFile(path); err == nil {
		if tok := strings.TrimSpace(string(raw)); tok != "" {
			_ = os.Chmod(path, 0o600)
			return tok, nil
		}
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("create api token dir: %w", err)
	}
	_ = os.Chmod(dir, 0o700)
	tok, err := generateRandomToken()
	if err != nil {
		return "", err
	}
	if err := config.WriteFileAtomic(path, []byte(tok+"\n"), 0o600); err != nil {
		return "", fmt.Errorf("write api token: %w", err)
	}
	return tok, nil
}

func generateRandomToken() (string, error) {
	var buf [32]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", fmt.Errorf("generate api token: %w", err)
	}
	return hex.EncodeToString(buf[:]), nil
}

// Backend is the manager contract consumed by the HTTP/WebSocket API server.
// *manager.Manager implements this interface directly.
type Backend interface {
	Config() config.Config
	Subscribe() (<-chan model.Event, func())
	HostInfo() model.HostInfo
	HostGPUs() []model.HostGPU
	Doctor() []model.DoctorCheck
	Presets() []model.Preset
	SSHKeyInfo() model.SSHKeyInfo
	ListAuthorizedSSHKeys() []model.AuthorizedSSHKey
	AddAuthorizedSSHKeys(req model.AddSSHKeyRequest) ([]model.AuthorizedSSHKey, error)
	DeleteAuthorizedSSHKey(id string) error
	TailscaleStatus() model.TailscaleConfig
	SetTailscaleConfig(req model.UpdateTailscaleRequest) (model.TailscaleConfig, error)
	SetTailscaleServe(enable bool, listenAddr string) (model.TailscaleConfig, error)
	ClearTailscaleKey() error
	PoolStatus() model.PoolStatus
	SetPoolConfig(req model.UpdatePoolRequest) (model.PoolStatus, error)
	DrainPool() (model.PoolStatus, error)
	GetDefaults() model.HostDefaults
	SetDefaults(req model.UpdateHostDefaultsRequest) (model.HostDefaults, error)
	ListRecipes() ([]*model.Recipe, error)
	GetRecipe(name string) (*model.Recipe, error)
	SaveRecipe(raw string) (*model.Recipe, error)
	PullRecipe(rawURL string, force bool) (*model.Recipe, error)
	DeleteRecipe(name string) error
	ListVMs() []*model.VM
	GetVM(name string) (*model.VM, error)
	CreateVM(req model.CreateVMRequest) (*model.VM, error)
	UpdateVM(name string, req model.UpdateVMRequest) (*model.VM, error)
	DeleteVM(name string) error
	StartVM(name string) (*model.VM, error)
	StopVM(name string, force bool) (*model.VM, error)
	RestartVM(name string) (*model.VM, error)
	PauseVM(name string) (*model.VM, error)
	ResumeVM(name string) (*model.VM, error)
	CloneVM(src string, req model.CloneVMRequest) (*model.VM, error)
	SealVM(name string, req model.SealVMRequest) (*model.Image, error)
	ExecVM(name string, req model.ExecRequest) (*model.ExecResult, error)
	ScreenshotVM(name string) ([]byte, error)
	SendKeysVM(name string, keys []string) error
	TypeTextVM(name string, text string) error
	MouseVM(name string, req model.MouseRequest) error
	WaitVM(ctx context.Context, name string, req model.WaitRequest) (*model.WaitResult, error)
	ReadGuestFile(name, path string, asBase64 bool) (*model.GuestFileResponse, error)
	WriteGuestFile(name string, req model.GuestFileRequest) (*model.GuestFileResponse, error)
	StartRecording(name, outPath string, fps int) (model.RecordingStatus, error)
	StopRecording(name string) (model.RecordingStatus, error)
	RecordingStatus(name string) model.RecordingStatus
	ListRecordings(name string) ([]model.RecordingStatus, error)
	ExportVMToWriter(name string, w io.Writer) error
	ImportVM(archivePath, newName string) (*model.VM, error)
	StopAllVMs() []error
	VMLogs(name string, lines int) (string, error)
	VMPaths(name string) qemu.VMPaths
	GliffInfo(name string) (*model.GliffInfo, error)
	LaunchGliff(name string, headless bool) (*model.GliffInfo, error)
	ListSnapshots(name string) ([]model.Snapshot, error)
	CreateSnapshot(name, snapName string) (model.Snapshot, error)
	CreateSnapshotWithOptions(name, snapName string, diskOnly bool, keep int) (model.Snapshot, error)
	PruneSnapshots(name string, keep int) ([]string, error)
	RestoreSnapshot(name, snapName string) error
	DeleteSnapshot(name, snapName string) error
	ListImages() []*model.Image
	ImportImage(req model.ImportImageRequest) (*model.Image, error)
	StartImagePull(req model.PullImageRequest) (*model.PullJob, error)
	ListPullJobs() []*model.PullJob
	GetPullJob(id string) (*model.PullJob, error)
	CancelPullJob(id string) error
	CheckImageUpdate(refresh bool) (*model.ImageUpdateInfo, error)
	StartImageUpdate() (*model.PullJob, error)
	DeleteImage(name string) error
	PrepScript() string
}

// Server serves the Omamox REST API, WebSockets, and embedded Web UI over TCP and Unix sockets.
type Server struct {
	mgr           Backend
	ui            http.Handler
	mux           *http.ServeMux
	token         string
	tokenExplicit bool

	hostsMu       sync.RWMutex
	allowedHosts  map[string]struct{}
	hostname      string
	shortHostname string
	allowLocalIPs bool

	stopCh         chan struct{}
	stopOnce       sync.Once
	sshWaitTimeout time.Duration
}

// NewServer constructs an HTTP/WebSocket server backed by mgr and serving ui at /.
// TCP authentication is always enabled (defaulting to a random in-memory token until
// SetToken or ListenAndServe configures a persistent token).
func NewServer(mgr Backend, ui http.Handler) *Server {
	tok, err := generateRandomToken()
	if err != nil {
		panic(err)
	}
	s := &Server{
		mgr:            mgr,
		ui:             ui,
		mux:            http.NewServeMux(),
		token:          tok,
		allowedHosts:   map[string]struct{}{},
		stopCh:         make(chan struct{}),
		sshWaitTimeout: defaultSSHWaitTimeout,
	}
	s.initAllowedHosts()
	s.registerRoutes()
	return s
}

func (s *Server) initAllowedHosts() {
	s.allowedHosts["localhost"] = struct{}{}
	s.allowedHosts["127.0.0.1"] = struct{}{}
	s.allowedHosts["::1"] = struct{}{}

	if hn, err := os.Hostname(); err == nil {
		hn = normalizeHostToken(hn)
		if hn != "" {
			s.hostname = hn
			s.allowedHosts[hn] = struct{}{}
			if short, _, ok := strings.Cut(hn, "."); ok && short != "" {
				s.shortHostname = short
				s.allowedHosts[short] = struct{}{}
			} else {
				s.shortHostname = hn
			}
		}
	}

	if listenAddr := strings.TrimSpace(s.mgr.Config().ListenAddr); listenAddr != "" {
		host := normalizeHostHeader(listenAddr)
		switch host {
		case "", "0.0.0.0", "::", "*":
			s.allowLocalIPs = true
		default:
			s.allowedHosts[host] = struct{}{}
		}
	}
}

// SetToken configures the bearer/cookie token enforced on TCP /api/* requests.
// Empty values are ignored so TCP authentication cannot be accidentally disabled.
// Local Unix socket clients bypass token auth.
func (s *Server) SetToken(token string) {
	if tok := strings.TrimSpace(token); tok != "" {
		s.token = tok
		s.tokenExplicit = true
	}
}

// Token returns the active TCP API authentication token.
func (s *Server) Token() string {
	return s.token
}

// SetAllowedHosts adds extra hostnames or IPs permitted in the HTTP Host header on TCP requests.
func (s *Server) SetAllowedHosts(hosts []string) {
	s.hostsMu.Lock()
	defer s.hostsMu.Unlock()
	for _, raw := range hosts {
		if h := normalizeHostHeader(raw); h != "" {
			s.allowedHosts[h] = struct{}{}
		}
	}
}

// Handler returns the TCP HTTP handler with DNS-rebinding Host allowlist, token/cookie auth, and CSRF protection.
func (s *Server) Handler() http.Handler {
	return s.hostAllowlistMiddleware(s.tokenMiddleware(s.csrfMiddleware(s.mux)))
}

func (s *Server) unixHandler() http.Handler {
	return s.unixContextMiddleware(s.csrfMiddleware(s.mux))
}

func (s *Server) unixContextMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := context.WithValue(r.Context(), unixConnCtxKey{}, true)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func isUnixRequest(r *http.Request) bool {
	v, _ := r.Context().Value(unixConnCtxKey{}).(bool)
	return v
}

func (s *Server) hostAllowlistMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.isAllowedHost(r.Host) {
			writeError(w, http.StatusForbidden, "forbidden: host header not allowed")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) isAllowedHost(rawHost string) bool {
	host := normalizeHostHeader(rawHost)
	if host == "" {
		return false
	}

	s.hostsMu.RLock()
	_, ok := s.allowedHosts[host]
	allowLocal := s.allowLocalIPs
	shortHN := s.shortHostname
	fullHN := s.hostname
	s.hostsMu.RUnlock()
	if ok {
		return true
	}

	if allowLocal {
		if ip := net.ParseIP(host); ip != nil && isLocalInterfaceIP(ip) {
			return true
		}
	}

	// Dynamic Tailscale IP and MagicDNS check (cached 60s in qemu.DetectHostTailscale).
	ts := s.mgr.TailscaleStatus()
	if tsIP := normalizeHostToken(ts.HostTailscaleIP); tsIP != "" && host == tsIP {
		return true
	}
	if tailnet := normalizeHostToken(ts.HostTailnet); tailnet != "" {
		if shortHN != "" && host == shortHN+"."+tailnet {
			return true
		}
		if fullHN != "" && host == fullHN+"."+tailnet {
			return true
		}
	}
	if ts.ServeURL != "" {
		if u, err := url.Parse(ts.ServeURL); err == nil {
			if sh := normalizeHostToken(u.Hostname()); sh != "" && host == sh {
				return true
			}
		}
	}
	return false
}

func normalizeHostHeader(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if h, _, err := net.SplitHostPort(raw); err == nil {
		return normalizeHostToken(h)
	}
	if strings.HasPrefix(raw, "[") && strings.HasSuffix(raw, "]") {
		return normalizeHostToken(raw[1 : len(raw)-1])
	}
	// Bare IPv6 address without port is valid; any other colon without brackets is malformed.
	if strings.Contains(raw, ":") && net.ParseIP(raw) == nil {
		return ""
	}
	return normalizeHostToken(raw)
}

func normalizeHostToken(h string) string {
	return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(h), "."))
}

func isLocalInterfaceIP(ip net.IP) bool {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return false
	}
	for _, a := range addrs {
		var ifaceIP net.IP
		switch v := a.(type) {
		case *net.IPNet:
			ifaceIP = v.IP
		case *net.IPAddr:
			ifaceIP = v.IP
		}
		if ifaceIP != nil && ifaceIP.Equal(ip) {
			return true
		}
	}
	return false
}

func (s *Server) csrfMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") && isMutatingMethod(r.Method) {
			if strings.EqualFold(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")), "cross-site") {
				writeError(w, http.StatusForbidden, "cross-site request blocked")
				return
			}
			if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" && !ws.SameOriginHost(origin, r.Host) {
				writeError(w, http.StatusForbidden, "cross-origin request blocked")
				return
			}
			if r.Method != http.MethodDelete && (r.ContentLength > 0 || len(r.TransferEncoding) > 0) {
				mediaType, _, err := mime.ParseMediaType(strings.TrimSpace(r.Header.Get("Content-Type")))
				if err != nil || !strings.EqualFold(mediaType, "application/json") {
					writeError(w, http.StatusUnsupportedMediaType, "Content-Type must be application/json")
					return
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}

func isPublicAPIRoute(path string) bool {
	return path == "/api/v1/auth/status" ||
		path == "/api/v1/auth/login" ||
		path == "/api/v1/auth/logout" ||
		path == "/api/v1/theme.css"
}

func (s *Server) isAuthenticated(r *http.Request) bool {
	if s.token == "" {
		return false
	}
	tokenBytes := []byte(s.token)
	if auth := strings.TrimSpace(r.Header.Get("Authorization")); len(auth) > 7 && strings.EqualFold(auth[:7], "Bearer ") {
		if subtle.ConstantTimeCompare([]byte(strings.TrimSpace(auth[7:])), tokenBytes) == 1 {
			return true
		}
	}
	if qtok := strings.TrimSpace(r.URL.Query().Get("token")); qtok != "" {
		if subtle.ConstantTimeCompare([]byte(qtok), tokenBytes) == 1 {
			return true
		}
	}
	if c, err := r.Cookie(sessionCookieName); err == nil && c.Value != "" {
		if subtle.ConstantTimeCompare([]byte(strings.TrimSpace(c.Value)), tokenBytes) == 1 {
			return true
		}
	}
	return false
}

func isHTTPSRequest(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	proto := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Proto"), ",")[0])
	return strings.EqualFold(proto, "https")
}

func (s *Server) tokenMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") && !isPublicAPIRoute(r.URL.Path) {
			if !s.isAuthenticated(r) {
				w.Header().Set("WWW-Authenticate", `Bearer realm="omamox"`)
				writeError(w, http.StatusUnauthorized, "unauthorized: valid API token required")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func isMutatingMethod(method string) bool {
	return method == http.MethodPost || method == http.MethodPatch || method == http.MethodPut || method == http.MethodDelete
}

func (s *Server) registerRoutes() {
	// Authentication & theme (auth status/login/logout and theme.css are exempt from tokenMiddleware)
	s.mux.HandleFunc("GET /api/v1/theme.css", s.handleThemeCSS)
	s.mux.HandleFunc("GET /api/v1/auth/status", s.handleAuthStatus)
	s.mux.HandleFunc("POST /api/v1/auth/login", s.handleAuthLogin)
	s.mux.HandleFunc("POST /api/v1/auth/logout", s.handleAuthLogout)
	s.mux.HandleFunc("GET /api/v1/auth/qr", s.handleAuthQR)

	// Host & diagnostics
	s.mux.HandleFunc("GET /api/v1/host", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, http.StatusOK, s.mgr.HostInfo()) })
	s.mux.HandleFunc("GET /api/v1/host/gpus", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, http.StatusOK, nonNilSlice(s.mgr.HostGPUs())) })
	s.mux.HandleFunc("GET /api/v1/doctor", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, http.StatusOK, nonNilSlice(s.mgr.Doctor())) })
	s.mux.HandleFunc("GET /api/v1/presets", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, http.StatusOK, nonNilSlice(s.mgr.Presets())) })
	s.mux.HandleFunc("GET /api/v1/ssh-key", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, http.StatusOK, s.mgr.SSHKeyInfo()) })
	s.mux.HandleFunc("GET /api/v1/ssh-keys", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, nonNilSlice(s.mgr.ListAuthorizedSSHKeys()))
	})
	s.mux.HandleFunc("POST /api/v1/ssh-keys", jsonHandler(http.StatusCreated, func(_ *http.Request, req model.AddSSHKeyRequest) ([]model.AuthorizedSSHKey, error) {
		added, err := s.mgr.AddAuthorizedSSHKeys(req)
		return nonNilSlice(added), err
	}))
	s.mux.HandleFunc("DELETE /api/v1/ssh-keys/{id}", func(w http.ResponseWriter, r *http.Request) {
		if err := s.mgr.DeleteAuthorizedSSHKey(r.PathValue("id")); err != nil {
			writeBackendError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	s.mux.HandleFunc("GET /api/v1/tailscale", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, http.StatusOK, s.mgr.TailscaleStatus()) })
	s.mux.HandleFunc("PUT /api/v1/tailscale", jsonHandler(http.StatusOK, func(_ *http.Request, req model.UpdateTailscaleRequest) (model.TailscaleConfig, error) {
		return s.mgr.SetTailscaleConfig(req)
	}))
	s.mux.HandleFunc("POST /api/v1/tailscale/serve", s.handleTailscaleServe)
	s.mux.HandleFunc("DELETE /api/v1/tailscale", func(w http.ResponseWriter, _ *http.Request) {
		if err := s.mgr.ClearTailscaleKey(); err != nil {
			writeBackendError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, s.mgr.TailscaleStatus())
	})
	s.mux.HandleFunc("POST /api/v1/system/shutdown", s.handleSystemShutdown)

	// Warm standby pool
	s.mux.HandleFunc("GET /api/v1/pool", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, s.mgr.PoolStatus())
	})
	s.mux.HandleFunc("PUT /api/v1/pool", jsonHandler(http.StatusOK, func(_ *http.Request, req model.UpdatePoolRequest) (model.PoolStatus, error) {
		return s.mgr.SetPoolConfig(req)
	}))
	s.mux.HandleFunc("POST /api/v1/pool/drain", func(w http.ResponseWriter, _ *http.Request) {
		st, err := s.mgr.DrainPool()
		writeResult(w, http.StatusOK, st, err)
	})

	// Host defaults & recipes
	s.mux.HandleFunc("GET /api/v1/defaults", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, s.mgr.GetDefaults())
	})
	s.mux.HandleFunc("PUT /api/v1/defaults", jsonHandler(http.StatusOK, func(_ *http.Request, req model.UpdateHostDefaultsRequest) (model.HostDefaults, error) {
		return s.mgr.SetDefaults(req)
	}))
	s.mux.HandleFunc("GET /api/v1/recipes", func(w http.ResponseWriter, _ *http.Request) {
		list, err := s.mgr.ListRecipes()
		writeResult(w, http.StatusOK, nonNilSlice(list), err)
	})
	s.mux.HandleFunc("POST /api/v1/recipes", jsonHandler(http.StatusCreated, func(_ *http.Request, req struct {
		Raw string `json:"raw"`
	}) (*model.Recipe, error) {
		return s.mgr.SaveRecipe(req.Raw)
	}))
	s.mux.HandleFunc("POST /api/v1/recipes/pull", jsonHandler(http.StatusCreated, func(_ *http.Request, req struct {
		URL   string `json:"url"`
		Force bool   `json:"force"`
	}) (*model.Recipe, error) {
		return s.mgr.PullRecipe(req.URL, req.Force)
	}))
	s.mux.HandleFunc("GET /api/v1/recipes/{name}", func(w http.ResponseWriter, r *http.Request) {
		rec, err := s.mgr.GetRecipe(r.PathValue("name"))
		writeResult(w, http.StatusOK, rec, err)
	})
	s.mux.HandleFunc("DELETE /api/v1/recipes/{name}", func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		writeResult(w, http.StatusOK, map[string]any{"ok": true, "deleted": name}, s.mgr.DeleteRecipe(name))
	})

	// VMs CRUD & lifecycle
	s.mux.HandleFunc("GET /api/v1/vms", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, http.StatusOK, nonNilSlice(s.mgr.ListVMs())) })
	s.mux.HandleFunc("POST /api/v1/vms", jsonHandler(http.StatusCreated, func(_ *http.Request, req model.CreateVMRequest) (*model.VM, error) {
		return s.mgr.CreateVM(req)
	}))
	s.mux.HandleFunc("POST /api/v1/vms/import", jsonHandler(http.StatusCreated, func(_ *http.Request, req model.ImportVMRequest) (*model.VM, error) {
		return s.mgr.ImportVM(req.ArchivePath, req.Name)
	}))
	s.mux.HandleFunc("GET /api/v1/vms/{name}", vmActionHandler(s.mgr.GetVM))
	s.mux.HandleFunc("PATCH /api/v1/vms/{name}", jsonHandler(http.StatusOK, func(r *http.Request, req model.UpdateVMRequest) (*model.VM, error) {
		return s.mgr.UpdateVM(r.PathValue("name"), req)
	}))
	s.mux.HandleFunc("DELETE /api/v1/vms/{name}", s.handleDeleteVM)

	s.mux.HandleFunc("POST /api/v1/vms/{name}/start", vmActionHandler(s.mgr.StartVM))
	s.mux.HandleFunc("POST /api/v1/vms/{name}/stop", s.handleStopVM)
	s.mux.HandleFunc("POST /api/v1/vms/{name}/restart", vmActionHandler(s.mgr.RestartVM))
	s.mux.HandleFunc("POST /api/v1/vms/{name}/pause", vmActionHandler(s.mgr.PauseVM))
	s.mux.HandleFunc("POST /api/v1/vms/{name}/resume", vmActionHandler(s.mgr.ResumeVM))
	s.mux.HandleFunc("POST /api/v1/vms/{name}/clone", jsonHandler(http.StatusCreated, func(r *http.Request, req model.CloneVMRequest) (*model.VM, error) {
		return s.mgr.CloneVM(r.PathValue("name"), req)
	}))
	s.mux.HandleFunc("POST /api/v1/vms/{name}/seal", jsonHandler(http.StatusCreated, func(r *http.Request, req model.SealVMRequest) (*model.Image, error) {
		return s.mgr.SealVM(r.PathValue("name"), req)
	}))
	s.mux.HandleFunc("POST /api/v1/vms/{name}/exec", jsonHandler(http.StatusOK, func(r *http.Request, req model.ExecRequest) (*model.ExecResult, error) {
		return s.mgr.ExecVM(r.PathValue("name"), req)
	}))
	s.mux.HandleFunc("GET /api/v1/vms/{name}/screenshot", s.handleScreenshotVM)
	s.mux.HandleFunc("POST /api/v1/vms/{name}/keys", s.handleSendKeysVM)
	s.mux.HandleFunc("POST /api/v1/vms/{name}/mouse", s.handleMouseVM)
	s.mux.HandleFunc("POST /api/v1/vms/{name}/wait", s.handleWaitVM)
	s.mux.HandleFunc("GET /api/v1/vms/{name}/file", s.handleReadGuestFile)
	s.mux.HandleFunc("POST /api/v1/vms/{name}/file", s.handleWriteGuestFile)
	s.mux.HandleFunc("GET /api/v1/vms/{name}/record", s.handleRecordingStatus)
	s.mux.HandleFunc("GET /api/v1/vms/{name}/recordings", s.handleListRecordings)
	s.mux.HandleFunc("POST /api/v1/vms/{name}/record/start", s.handleStartRecording)
	s.mux.HandleFunc("POST /api/v1/vms/{name}/record/stop", s.handleStopRecording)
	s.mux.HandleFunc("GET /api/v1/recordings/{filename}", s.handleServeRecording)
	s.mux.HandleFunc("GET /api/v1/vms/{name}/export", s.handleExportVM)

	// Gliff, logs & SSH readiness
	s.mux.HandleFunc("GET /api/v1/vms/{name}/gliff", func(w http.ResponseWriter, r *http.Request) {
		info, err := s.mgr.GliffInfo(r.PathValue("name"))
		writeResult(w, http.StatusOK, info, err)
	})
	s.mux.HandleFunc("POST /api/v1/vms/{name}/gliff", s.handleLaunchGliff)
	s.mux.HandleFunc("GET /api/v1/vms/{name}/logs", s.handleVMLogs)
	s.mux.HandleFunc("GET /api/v1/vms/{name}/ssh-ready", s.handleVMSSHReady)

	// Snapshots
	s.mux.HandleFunc("GET /api/v1/vms/{name}/snapshots", func(w http.ResponseWriter, r *http.Request) {
		snaps, err := s.mgr.ListSnapshots(r.PathValue("name"))
		writeResult(w, http.StatusOK, nonNilSlice(snaps), err)
	})
	s.mux.HandleFunc("POST /api/v1/vms/{name}/snapshots", s.handleCreateSnapshot)
	s.mux.HandleFunc("POST /api/v1/vms/{name}/snapshots/prune", s.handlePruneSnapshots)
	s.mux.HandleFunc("POST /api/v1/vms/{name}/snapshots/{snap}/restore", func(w http.ResponseWriter, r *http.Request) {
		name, snap := r.PathValue("name"), r.PathValue("snap")
		writeResult(w, http.StatusOK, map[string]any{"ok": true, "vm": name, "restored": snap}, s.mgr.RestoreSnapshot(name, snap))
	})
	s.mux.HandleFunc("DELETE /api/v1/vms/{name}/snapshots/{snap}", func(w http.ResponseWriter, r *http.Request) {
		name, snap := r.PathValue("name"), r.PathValue("snap")
		writeResult(w, http.StatusOK, map[string]any{"ok": true, "vm": name, "deleted": snap}, s.mgr.DeleteSnapshot(name, snap))
	})

	// Images
	s.mux.HandleFunc("GET /api/v1/images", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, http.StatusOK, nonNilSlice(s.mgr.ListImages())) })
	s.mux.HandleFunc("POST /api/v1/images/import", jsonHandler(http.StatusCreated, func(_ *http.Request, req model.ImportImageRequest) (*model.Image, error) {
		return s.mgr.ImportImage(req)
	}))
	s.mux.HandleFunc("POST /api/v1/images/pull", s.handleStartImagePull)
	s.mux.HandleFunc("GET /api/v1/images/updates", func(w http.ResponseWriter, r *http.Request) {
		info, err := s.mgr.CheckImageUpdate(queryBool(r, "refresh"))
		writeResult(w, http.StatusOK, info, err)
	})
	s.mux.HandleFunc("POST /api/v1/images/update", func(w http.ResponseWriter, _ *http.Request) {
		job, err := s.mgr.StartImageUpdate()
		writeResult(w, http.StatusAccepted, job, err)
	})
	s.mux.HandleFunc("GET /api/v1/images/pulls", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, nonNilSlice(s.mgr.ListPullJobs()))
	})
	s.mux.HandleFunc("GET /api/v1/images/pulls/{id}", func(w http.ResponseWriter, r *http.Request) {
		job, err := s.mgr.GetPullJob(r.PathValue("id"))
		writeResult(w, http.StatusOK, job, err)
	})
	s.mux.HandleFunc("DELETE /api/v1/images/pulls/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		writeResult(w, http.StatusOK, map[string]any{"ok": true, "canceled": id}, s.mgr.CancelPullJob(id))
	})
	s.mux.HandleFunc("DELETE /api/v1/images/{name}", func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		writeResult(w, http.StatusOK, map[string]any{"ok": true, "deleted": name}, s.mgr.DeleteImage(name))
	})
	s.mux.HandleFunc("GET /api/v1/images/prep-script", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"script": s.mgr.PrepScript()})
	})

	// WebSockets
	s.mux.HandleFunc("GET /api/v1/ws/events", s.handleWSEvents)
	s.mux.HandleFunc("GET /api/v1/vms/{name}/ws/terminal", s.handleWSTerminal)
	s.mux.HandleFunc("GET /api/v1/vms/{name}/ws/vnc", s.handleWSVNC)

	// Embedded Web UI SPA (keeping unknown /api/ paths as JSON 404s)
	s.mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			writeError(w, http.StatusNotFound, "api endpoint not found")
			return
		}
		if s.ui == nil {
			http.NotFound(w, r)
			return
		}
		s.ui.ServeHTTP(w, r)
	})
}

// ListenAndServe starts both the TCP HTTP listener and the local Unix domain socket listener,
// blocking until ctx is canceled or a listener fails.
func (s *Server) ListenAndServe(ctx context.Context) error {
	cfg := s.mgr.Config()
	if !s.tokenExplicit && cfg.DataDir != "" {
		tok, err := EnsureAPIToken(cfg.APITokenPath())
		if err != nil {
			return fmt.Errorf("ensure API token: %w", err)
		}
		s.SetToken(tok)
	}

	tcpLn, err := net.Listen("tcp", cfg.ListenAddr)
	if err != nil {
		return fmt.Errorf("listen tcp %s: %w", cfg.ListenAddr, err)
	}
	defer tcpLn.Close()

	var unixLn net.Listener
	if cfg.SocketPath != "" {
		sockDir := filepath.Dir(cfg.SocketPath)
		if err := os.MkdirAll(sockDir, 0o700); err != nil {
			return fmt.Errorf("create socket dir: %w", err)
		}
		_ = os.Chmod(sockDir, 0o700)
		if conn, dialErr := net.DialTimeout("unix", cfg.SocketPath, 300*time.Millisecond); dialErr == nil {
			_ = conn.Close()
			return fmt.Errorf("another omamox daemon is already listening on %s", cfg.SocketPath)
		}
		_ = os.Remove(cfg.SocketPath)
		unixLn, err = net.Listen("unix", cfg.SocketPath)
		if err != nil {
			return fmt.Errorf("listen unix %s: %w", cfg.SocketPath, err)
		}
		_ = os.Chmod(cfg.SocketPath, 0o600)
		defer func() {
			_ = unixLn.Close()
			_ = os.Remove(cfg.SocketPath)
		}()
	}

	tcpSrv := &http.Server{Handler: s.Handler(), ReadHeaderTimeout: 15 * time.Second}
	unixSrv := &http.Server{Handler: s.unixHandler(), ReadHeaderTimeout: 15 * time.Second}

	errCh := make(chan error, 2)
	go func() {
		if err := tcpSrv.Serve(tcpLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- fmt.Errorf("tcp serve: %w", err)
		}
	}()
	if unixLn != nil {
		go func() {
			if err := unixSrv.Serve(unixLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errCh <- fmt.Errorf("unix serve: %w", err)
			}
		}()
	}

	shutdownAll := func(timeout time.Duration) {
		s.stopOnce.Do(func() { close(s.stopCh) })
		shutCtx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		_ = tcpSrv.Shutdown(shutCtx)
		if unixLn != nil {
			_ = unixSrv.Shutdown(shutCtx)
		}
	}

	select {
	case <-ctx.Done():
		shutdownAll(5 * time.Second)
		return nil
	case err := <-errCh:
		shutdownAll(3 * time.Second)
		return err
	}
}

// --- Auth & Custom REST Handlers ---

func (s *Server) handleAuthStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if isUnixRequest(r) {
		writeJSON(w, http.StatusOK, AuthStatus{
			AuthRequired:  false,
			Authenticated: true,
			ListenAddr:    localListenHostPort(s.mgr.Config().ListenAddr),
		})
		return
	}
	writeJSON(w, http.StatusOK, AuthStatus{AuthRequired: true, Authenticated: s.isAuthenticated(r)})
}

func (s *Server) handleAuthLogin(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var req struct {
		Token string `json:"token"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !isUnixRequest(r) {
		if s.token == "" || subtle.ConstantTimeCompare([]byte(strings.TrimSpace(req.Token)), []byte(s.token)) != 1 {
			writeError(w, http.StatusUnauthorized, "invalid API token")
			return
		}
	}
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    s.token,
		Path:     "/",
		MaxAge:   sessionCookieMaxAge,
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   isHTTPSRequest(r),
	})
	writeJSON(w, http.StatusOK, map[string]bool{"authenticated": true})
}

func (s *Server) handleAuthLogout(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   isHTTPSRequest(r),
	})
	writeJSON(w, http.StatusOK, map[string]bool{"authenticated": false})
}

func (s *Server) handleThemeCSS(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, theme.RenderCSS())
}

func (s *Server) handleAuthQR(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	tsCfg := s.mgr.TailscaleStatus()
	var baseURL string
	if tsCfg.ServeEnabled && strings.TrimSpace(tsCfg.ServeURL) != "" {
		baseURL = strings.TrimRight(strings.TrimSpace(tsCfg.ServeURL), "/") + "/"
	} else if !isUnixRequest(r) && strings.TrimSpace(r.Host) != "" && !strings.EqualFold(strings.TrimSpace(r.Host), "omamox.local") {
		scheme := "http"
		if isHTTPSRequest(r) {
			scheme = "https"
		}
		baseURL = scheme + "://" + strings.TrimSpace(r.Host) + "/"
	} else {
		baseURL = normalizeHTTPURL(s.mgr.Config().ListenAddr) + "/"
	}

	unlockURL := baseURL + "#unlock=" + s.token
	svg, err := qr.RenderSVG(unlockURL)
	if err != nil {
		writeError(w, http.StatusInternalServerError, fmt.Sprintf("render QR code: %v", err))
		return
	}
	writeJSON(w, http.StatusOK, AuthQR{
		URL:          unlockURL,
		SVG:          svg,
		ServeEnabled: tsCfg.ServeEnabled,
		ServeURL:     tsCfg.ServeURL,
	})
}

func (s *Server) handleTailscaleServe(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Enable bool `json:"enable"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	cfg, err := s.mgr.SetTailscaleServe(body.Enable, localListenHostPort(s.mgr.Config().ListenAddr))
	writeResult(w, http.StatusOK, cfg, err)
}

func (s *Server) handleStartImagePull(w http.ResponseWriter, r *http.Request) {
	var req model.PullImageRequest
	if err := decodeOptionalJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	job, err := s.mgr.StartImagePull(req)
	writeResult(w, http.StatusAccepted, job, err)
}

type exportResponseWriter struct {
	w           http.ResponseWriter
	filename    string
	wroteHeader bool
}

func (e *exportResponseWriter) Write(p []byte) (int, error) {
	if !e.wroteHeader {
		e.wroteHeader = true
		e.w.Header().Set("Content-Type", "application/gzip")
		e.w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, e.filename))
		e.w.Header().Set("Cache-Control", "no-store")
		e.w.WriteHeader(http.StatusOK)
	}
	return e.w.Write(p)
}

func sanitizeDownloadFilename(name string) string {
	var b strings.Builder
	for _, r := range name {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "vm"
	}
	return b.String()
}

func (s *Server) handleExportVM(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	ew := &exportResponseWriter{
		w:        w,
		filename: sanitizeDownloadFilename(name) + ".omamox.tar.gz",
	}
	if err := s.mgr.ExportVMToWriter(name, ew); err != nil {
		if !ew.wroteHeader {
			writeBackendError(w, err)
		} else {
			log.Printf("omamox api: export vm %q interrupted: %v", name, err)
		}
	}
}

func (s *Server) handleSystemShutdown(w http.ResponseWriter, _ *http.Request) {
	errs := s.mgr.StopAllVMs()
	errMsgs := make([]string, 0, len(errs))
	for _, err := range errs {
		if err != nil {
			errMsgs = append(errMsgs, err.Error())
		}
	}
	writeJSON(w, http.StatusOK, ShutdownResult{
		Stopped: len(errMsgs) == 0,
		Errors:  errMsgs,
	})
}

func localListenHostPort(listenAddr string) string {
	addr := strings.TrimSpace(listenAddr)
	addr = strings.TrimPrefix(addr, "http://")
	addr = strings.TrimPrefix(addr, "https://")
	addr = strings.TrimRight(addr, "/")
	if addr == "" {
		return config.DefaultListenAddr
	}
	switch {
	case strings.HasPrefix(addr, "0.0.0.0:"):
		return "127.0.0.1:" + strings.TrimPrefix(addr, "0.0.0.0:")
	case strings.HasPrefix(addr, "[::]:"):
		return "127.0.0.1:" + strings.TrimPrefix(addr, "[::]:")
	case strings.HasPrefix(addr, ":"):
		return "127.0.0.1" + addr
	default:
		return addr
	}
}

func (s *Server) handleVMSSHReady(w http.ResponseWriter, r *http.Request) {
	vm, err := s.mgr.GetVM(r.PathValue("name"))
	if err != nil {
		writeBackendError(w, err)
		return
	}
	st := SSHReadyStatus{}
	if vm.State == model.StateRunning || vm.State == model.StateStarting {
		host, port := vmSSHHostPort(vm)
		st.Host = host
		st.Port = port
		if host != "" && port > 0 {
			st.Ready = ProbeSSHReady(net.JoinHostPort(host, strconv.Itoa(port)), 350*time.Millisecond)
		}
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleDeleteVM(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	// DeleteVM stops the guest under the same lock. A separate stop would
	// already remove a disposable VM before the delete runs.
	writeResult(w, http.StatusOK, map[string]any{"ok": true, "deleted": name}, s.mgr.DeleteVM(name))
}

func (s *Server) handleStopVM(w http.ResponseWriter, r *http.Request) {
	force := queryBool(r, "force")
	if !force {
		var body struct {
			Force bool `json:"force"`
		}
		if err := decodeOptionalJSON(r, &body); err == nil && body.Force {
			force = true
		}
	}
	vm, err := s.mgr.StopVM(r.PathValue("name"), force)
	writeResult(w, http.StatusOK, vm, err)
}

func (s *Server) handleLaunchGliff(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Headless bool `json:"headless"`
	}
	if err := decodeOptionalJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	info, err := s.mgr.LaunchGliff(r.PathValue("name"), body.Headless)
	if err != nil && info != nil && !info.GliffAvailable {
		writeJSON(w, http.StatusOK, info)
		return
	}
	writeResult(w, http.StatusOK, info, err)
}

func (s *Server) handleVMLogs(w http.ResponseWriter, r *http.Request) {
	lines := parseClampedInt(r.URL.Query().Get("lines"), 200, 1, 2000)
	logs, err := s.mgr.VMLogs(r.PathValue("name"), lines)
	writeResult(w, http.StatusOK, map[string]string{"logs": logs}, err)
}

func (s *Server) handleCreateSnapshot(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name     string `json:"name"`
		DiskOnly bool   `json:"disk_only"`
		Keep     int    `json:"keep"`
	}
	if err := decodeOptionalJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	var (
		snap model.Snapshot
		err  error
	)
	if body.DiskOnly || body.Keep > 0 {
		snap, err = s.mgr.CreateSnapshotWithOptions(r.PathValue("name"), body.Name, body.DiskOnly, body.Keep)
	} else {
		snap, err = s.mgr.CreateSnapshot(r.PathValue("name"), body.Name)
	}
	writeResult(w, http.StatusCreated, snap, err)
}

func (s *Server) handlePruneSnapshots(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Keep int `json:"keep"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	deleted, err := s.mgr.PruneSnapshots(r.PathValue("name"), body.Keep)
	if err != nil {
		writeBackendError(w, err)
		return
	}
	if deleted == nil {
		deleted = []string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": deleted})
}

func (s *Server) handleScreenshotVM(w http.ResponseWriter, r *http.Request) {
	pngBytes, err := s.mgr.ScreenshotVM(r.PathValue("name"))
	if err != nil {
		writeBackendError(w, err)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(pngBytes)
}

func (s *Server) handleSendKeysVM(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Keys []string `json:"keys"`
		Text string   `json:"text"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if len(body.Keys) == 0 && body.Text == "" {
		writeError(w, http.StatusBadRequest, "keys or text is required")
		return
	}
	name := r.PathValue("name")
	if len(body.Keys) > 0 {
		if err := s.mgr.SendKeysVM(name, body.Keys); err != nil {
			writeBackendError(w, err)
			return
		}
	}
	if body.Text != "" {
		if err := s.mgr.TypeTextVM(name, body.Text); err != nil {
			writeBackendError(w, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "vm": name})
}

func (s *Server) handleMouseVM(w http.ResponseWriter, r *http.Request) {
	var req model.MouseRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	name := r.PathValue("name")
	if err := s.mgr.MouseVM(name, req); err != nil {
		writeBackendError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "vm": name, "action": req.Action})
}

func (s *Server) handleWaitVM(w http.ResponseWriter, r *http.Request) {
	var req model.WaitRequest
	if err := decodeOptionalJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	res, err := s.mgr.WaitVM(r.Context(), r.PathValue("name"), req)
	writeResult(w, http.StatusOK, res, err)
}

func (s *Server) handleReadGuestFile(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimSpace(r.URL.Query().Get("path"))
	if path == "" {
		writeError(w, http.StatusBadRequest, "path query parameter is required")
		return
	}
	res, err := s.mgr.ReadGuestFile(r.PathValue("name"), path, queryBool(r, "base64"))
	writeResult(w, http.StatusOK, res, err)
}

func (s *Server) handleWriteGuestFile(w http.ResponseWriter, r *http.Request) {
	var req model.GuestFileRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	res, err := s.mgr.WriteGuestFile(r.PathValue("name"), req)
	writeResult(w, http.StatusOK, res, err)
}

func (s *Server) handleRecordingStatus(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if _, err := s.mgr.GetVM(name); err != nil {
		writeBackendError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, s.mgr.RecordingStatus(name))
}

func (s *Server) handleListRecordings(w http.ResponseWriter, r *http.Request) {
	recs, err := s.mgr.ListRecordings(r.PathValue("name"))
	writeResult(w, http.StatusOK, nonNilSlice(recs), err)
}

func (s *Server) handleStartRecording(w http.ResponseWriter, r *http.Request) {
	var body struct {
		OutPath string `json:"out_path"`
		FPS     int    `json:"fps"`
	}
	if err := decodeOptionalJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	outPath := strings.TrimSpace(body.OutPath)
	if outPath != "" && !isUnixRequest(r) {
		recDir := filepath.Clean(s.mgr.Config().RecordingsDir())
		candidate := outPath
		if !filepath.IsAbs(candidate) {
			candidate = filepath.Join(recDir, candidate)
		}
		candidate = filepath.Clean(candidate)
		rel, err := filepath.Rel(recDir, candidate)
		if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			writeError(w, http.StatusBadRequest, "out_path must stay inside the daemon recordings directory for remote requests")
			return
		}
		outPath = candidate
	}
	st, err := s.mgr.StartRecording(r.PathValue("name"), outPath, body.FPS)
	writeResult(w, http.StatusOK, st, err)
}

func (s *Server) handleStopRecording(w http.ResponseWriter, r *http.Request) {
	st, err := s.mgr.StopRecording(r.PathValue("name"))
	writeResult(w, http.StatusOK, st, err)
}

func (s *Server) handleServeRecording(w http.ResponseWriter, r *http.Request) {
	filename := r.PathValue("filename")
	if filename == "" ||
		filename != filepath.Base(filename) ||
		strings.ContainsAny(filename, "/\\\x00") ||
		strings.Contains(filename, "..") ||
		!strings.HasSuffix(strings.ToLower(filename), ".mp4") {
		writeError(w, http.StatusBadRequest, "invalid recording filename")
		return
	}
	recDir := filepath.Clean(s.mgr.Config().RecordingsDir())
	fullPath := filepath.Clean(filepath.Join(recDir, filename))
	if !strings.HasPrefix(fullPath, recDir+string(filepath.Separator)) {
		writeError(w, http.StatusBadRequest, "invalid recording path")
		return
	}
	fi, err := os.Lstat(fullPath)
	if err != nil {
		if os.IsNotExist(err) {
			writeError(w, http.StatusNotFound, "recording not found")
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
		writeError(w, http.StatusBadRequest, "invalid recording file")
		return
	}
	f, err := os.Open(fullPath)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", "video/mp4")
	w.Header().Set("Cache-Control", "no-store")
	http.ServeContent(w, r, filename, fi.ModTime(), f)
}

// --- WebSocket Handlers ---

func (s *Server) handleWSEvents(w http.ResponseWriter, r *http.Request) {
	conn, err := ws.Upgrade(w, r)
	if err != nil {
		return
	}
	defer conn.Close()

	evCh, unsub := s.mgr.Subscribe()
	defer unsub()

	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}()

	sendHostStats := func() error {
		return conn.WriteJSON(model.Event{
			Type:      "host.stats",
			Timestamp: time.Now().UTC(),
			Payload:   s.mgr.HostInfo(),
		})
	}
	if err := sendHostStats(); err != nil {
		return
	}

	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-done:
			return
		case <-s.stopCh:
			return
		case ev, ok := <-evCh:
			if !ok || conn.WriteJSON(ev) != nil {
				return
			}
		case <-ticker.C:
			if sendHostStats() != nil {
				return
			}
		}
	}
}

type terminalControlMsg struct {
	Type string `json:"type"`
	Cols int    `json:"cols"`
	Rows int    `json:"rows"`
}

type wsFrame struct {
	op   byte
	data []byte
	err  error
}

func (s *Server) handleWSTerminal(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	mode := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("mode")))
	if mode == "" {
		mode = "ssh"
	}
	cols := parseClampedInt(r.URL.Query().Get("cols"), 120, 20, 500)
	rows := parseClampedInt(r.URL.Query().Get("rows"), 36, 5, 200)

	conn, err := ws.Upgrade(w, r)
	if err != nil {
		return
	}
	defer conn.Close()

	vm, err := s.mgr.GetVM(name)
	if err != nil {
		_ = conn.WriteBinary([]byte(fmt.Sprintf("\r\n\x1b[1;31m✖ Instance %q not found.\x1b[0m\r\n", name)))
		return
	}

	switch mode {
	case "serial":
		s.bridgeSerialTerminal(conn, vm)
	case "ssh":
		s.bridgeSSHTerminal(conn, vm, uint16(cols), uint16(rows))
	default:
		_ = conn.WriteBinary([]byte(fmt.Sprintf("\r\n\x1b[1;31m✖ Unknown terminal mode %q (expected ssh or serial).\x1b[0m\r\n", mode)))
	}
}

func (s *Server) bridgeSerialTerminal(conn *ws.Conn, vm *model.VM) {
	paths := s.mgr.VMPaths(vm.Name)
	sock, err := net.DialTimeout("unix", paths.SerialSock, 2*time.Second)
	if err != nil {
		msg := fmt.Sprintf(
			"\r\n\x1b[1;33m● Serial console unavailable for %q\x1b[0m\r\n"+
				"\x1b[2m  State: %s (%v)\x1b[0m\r\n"+
				"\x1b[36m  Tip:\x1b[0m Start the instance if stopped, or close any other attached serial console.\r\n",
			vm.Name, vm.State, err,
		)
		_ = conn.WriteBinary([]byte(msg))
		return
	}
	defer sock.Close()
	s.bridgeStream(conn, sock, 16384, isTerminalControl)
}

func (s *Server) bridgeSSHTerminal(conn *ws.Conn, vm *model.VM, cols, rows uint16) {
	if vm.State != model.StateRunning && vm.State != model.StateStarting {
		msg := fmt.Sprintf(
			"\r\n\x1b[1;33m● Instance %q is currently %s.\x1b[0m\r\n"+
				"\x1b[2m  Start the instance first, then click Reconnect.\x1b[0m\r\n",
			vm.Name, vm.State,
		)
		_ = conn.WriteBinary([]byte(msg))
		return
	}

	sshBin, err := exec.LookPath("ssh")
	if err != nil {
		msg := "\r\n\x1b[1;31m✖ OpenSSH client (`ssh`) not found on host.\x1b[0m\r\n" +
			"\x1b[36m  Fix:\x1b[0m sudo pacman -S openssh  (or switch to Serial Console)\r\n"
		_ = conn.WriteBinary([]byte(msg))
		return
	}

	// Pump inbound WebSocket frames into a channel so we can cancel the boot-wait
	// immediately on disconnect and capture live terminal resizes before SSH spawns.
	wsCh := make(chan wsFrame, 16)
	readerDone := make(chan struct{})
	readerExited := make(chan struct{})
	go func() {
		defer close(readerExited)
		defer close(wsCh)
		for {
			op, data, rerr := conn.ReadMessage()
			select {
			case wsCh <- wsFrame{op: op, data: data, err: rerr}:
			case <-readerDone:
				return
			}
			if rerr != nil {
				return
			}
		}
	}()
	defer func() {
		close(readerDone)
		_ = conn.Close()
		<-readerExited
	}()

	// Zero-friction auto-connect: wait up to 20s for bridge IP + SSH port to accept
	// before spawning ssh, showing an inline spinner only when the port isn't immediately ready.
	var ready bool
	var pendingInput []byte
	ready, cols, rows, pendingInput = s.waitForSSHReady(conn, vm, cols, rows, wsCh)
	if !ready {
		return
	}

	sshCfgPath := s.mgr.SSHKeyInfo().SSHConfigPath
	alias := "omamox-" + vm.Name

	args := []string{"-tt"}
	if sshCfgPath != "" {
		args = append(args, "-F", sshCfgPath)
	}
	args = append(args,
		"-o", "ConnectTimeout=5",
		"-o", "ServerAliveInterval=15",
		"-o", "ServerAliveCountMax=3",
		"-o", "StrictHostKeyChecking=no",
		"-o", "UserKnownHostsFile=/dev/null",
		alias,
	)

	cmd := exec.Command(sshBin, args...)
	cmd.Env = append(filterEnv(os.Environ(), "TERM", "COLORTERM"),
		"TERM=xterm-256color",
		"COLORTERM=truecolor",
	)

	startedAt := time.Now()
	master, err := pty.Start(cmd, cols, rows)
	if err != nil {
		_ = conn.WriteBinary([]byte(fmt.Sprintf("\r\n\x1b[1;31m✖ Failed to allocate PTY for SSH: %v\x1b[0m\r\n", err)))
		return
	}
	_ = conn.WriteJSON(map[string]string{"type": "ready"})
	if len(pendingInput) > 0 {
		_, _ = master.Write(pendingInput)
	}

	var closeOnce sync.Once
	cleanup := func() {
		closeOnce.Do(func() {
			if cmd.Process != nil {
				pid := cmd.Process.Pid
				_ = syscall.Kill(-pid, syscall.SIGHUP)
				_ = syscall.Kill(-pid, syscall.SIGTERM)
			}
			_ = master.Close()
		})
	}
	defer cleanup()
	defer s.watchStop(func() { cleanup(); _ = conn.Close() })()

	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		buf := make([]byte, 16384)
		for {
			n, rerr := master.Read(buf)
			if n > 0 && conn.WriteBinary(buf[:n]) != nil {
				cleanup()
				return
			}
			if rerr != nil {
				return
			}
		}
	}()

	waitDone := make(chan error, 1)
	go func() {
		err := cmd.Wait()
		<-readDone
		if err != nil && time.Since(startedAt) < 10*time.Second {
			hint := fmt.Sprintf(
				"\r\n\x1b[1;33m● SSH session to %s ended (%v)\x1b[0m\r\n"+
					"\x1b[2m  The VM may still be booting sshd or waiting for first-boot provisioning.\x1b[0m\r\n"+
					"\x1b[36m  Tip:\x1b[0m Switch to \x1b[1mSerial Console\x1b[0m to watch boot progress, or click \x1b[1mReconnect\x1b[0m in a few seconds.\r\n",
				alias, err,
			)
			_ = conn.WriteBinary([]byte(hint))
		}
		_ = conn.Close()
		waitDone <- err
	}()

	stopChild := func() {
		cleanup()
		if cmd.Process != nil {
			select {
			case <-waitDone:
			case <-time.After(1500 * time.Millisecond):
				_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
				<-waitDone
			}
		}
	}

	for {
		msg, ok := <-wsCh
		if !ok || msg.err != nil {
			stopChild()
			return
		}
		if msg.op == ws.OpText && len(msg.data) > 0 && msg.data[0] == '{' {
			var ctrl terminalControlMsg
			if json.Unmarshal(msg.data, &ctrl) == nil {
				switch ctrl.Type {
				case "resize":
					if ctrl.Cols > 0 && ctrl.Rows > 0 {
						c := min(max(ctrl.Cols, 20), 500)
						r := min(max(ctrl.Rows, 5), 200)
						_ = pty.SetSize(master, uint16(c), uint16(r))
					}
					continue
				case "ping":
					_ = conn.WriteJSON(map[string]string{"type": "pong"})
					continue
				}
			}
		}
		if len(msg.data) > 0 {
			if _, werr := master.Write(msg.data); werr != nil {
				stopChild()
				return
			}
		}
	}
}

const defaultSSHWaitTimeout = 20 * time.Second

func (s *Server) waitForSSHReady(
	conn *ws.Conn,
	vm *model.VM,
	cols, rows uint16,
	wsCh <-chan wsFrame,
) (bool, uint16, uint16, []byte) {
	// Fast path: if SSH is already answering, connect immediately with zero spinner output.
	if addr := vmSSHAddr(vm); addr != "" && ProbeSSHReady(addr, 350*time.Millisecond) {
		return true, cols, rows, nil
	}

	waitTimeout := s.sshWaitTimeout
	if waitTimeout <= 0 {
		waitTimeout = defaultSSHWaitTimeout
	}

	start := time.Now()
	deadline := start.Add(waitTimeout)
	ticker := time.NewTicker(80 * time.Millisecond)
	defer ticker.Stop()

	frameIdx := 0
	showedSpinner := false
	lastProbe := time.Time{}
	cur := vm
	var pending []byte

	leaveAnim := func() {
		if showedSpinner {
			_ = conn.WriteBinary([]byte(bootanim.LeaveAltScreen))
			showedSpinner = false
		}
	}

	for {
		if frameIdx%5 == 0 {
			if latest, err := s.mgr.GetVM(cur.Name); err == nil {
				cur = latest
			}
		}
		if cur.State != model.StateRunning && cur.State != model.StateStarting {
			leaveAnim()
			_ = conn.WriteBinary([]byte(fmt.Sprintf("\r\n\x1b[1;33m● Instance %q is %s.\x1b[0m\r\n", cur.Name, cur.State)))
			return false, cols, rows, nil
		}

		if lastProbe.IsZero() || time.Since(lastProbe) >= 400*time.Millisecond {
			lastProbe = time.Now()
			if addr := vmSSHAddr(cur); addr != "" && ProbeSSHReady(addr, 250*time.Millisecond) {
				leaveAnim()
				return true, cols, rows, pending
			}
		}

		if time.Now().After(deadline) {
			leaveAnim()
			hint := fmt.Sprintf(
				"\r\n\x1b[1;33m● %s SSH did not respond within %s.\x1b[0m\r\n"+
					"\x1b[36m  Tip:\x1b[0m Switch to \x1b[1mSerial Console\x1b[0m to inspect boot progress, or click \x1b[1mReconnect\x1b[0m.\r\n",
				cur.Name, waitTimeout.Round(time.Second),
			)
			if cur.NetworkMode == "bridge" && len(cur.GuestIPs) == 0 {
				hint = fmt.Sprintf(
					"\r\n\x1b[1;33m● Guest IP for bridge-mode instance %q not yet reported by qemu-guest-agent.\x1b[0m\r\n"+
						"\x1b[36m  Tip:\x1b[0m Switch to \x1b[1mSerial Console\x1b[0m or click \x1b[1mReconnect\x1b[0m once booted.\r\n",
					cur.Name,
				)
			}
			_ = conn.WriteBinary([]byte(hint))
			return false, cols, rows, nil
		}

		label := "SSH"
		if cur.NetworkMode == "bridge" && len(cur.GuestIPs) == 0 {
			label = "guest IP"
		}
		frame := bootanim.RenderFrame(fmt.Sprintf("Waiting for %s %s", cur.Name, label), time.Since(start), frameIdx, int(cols), int(rows))
		if !showedSpinner {
			frame = bootanim.EnterAltScreen + frame
			showedSpinner = true
		}
		if err := conn.WriteBinary([]byte(frame)); err != nil {
			return false, cols, rows, nil
		}
		frameIdx++

		select {
		case <-s.stopCh:
			return false, cols, rows, nil
		case msg, ok := <-wsCh:
			if !ok || msg.err != nil {
				return false, cols, rows, nil
			}
			if msg.op == ws.OpText && len(msg.data) > 0 && msg.data[0] == '{' {
				var ctrl terminalControlMsg
				if json.Unmarshal(msg.data, &ctrl) == nil {
					if ctrl.Type == "resize" && ctrl.Cols > 0 && ctrl.Rows > 0 {
						cols = uint16(min(max(ctrl.Cols, 20), 500))
						rows = uint16(min(max(ctrl.Rows, 5), 200))
						continue
					}
					if ctrl.Type == "ping" {
						_ = conn.WriteJSON(map[string]string{"type": "pong"})
						continue
					}
				}
			}
			if len(msg.data) > 0 && len(pending) < maxPendingTermInput {
				remain := maxPendingTermInput - len(pending)
				pending = append(pending, msg.data[:min(len(msg.data), remain)]...)
			}
		case <-ticker.C:
		}
	}
}

func vmSSHHostPort(vm *model.VM) (string, int) {
	if vm == nil {
		return "", 0
	}
	if vm.NetworkMode == "bridge" {
		if len(vm.GuestIPs) == 0 {
			return "", 0
		}
		return vm.GuestIPs[0], 22
	}
	if vm.SSHPort > 0 {
		return "127.0.0.1", vm.SSHPort
	}
	if vm.TailscaleIP != "" {
		return vm.TailscaleIP, 22
	}
	if vm.TailscaleDNS != "" {
		return vm.TailscaleDNS, 22
	}
	return "", 0
}

// vmSSHAddr returns the TCP host:port of a VM's SSH endpoint, or "" if not yet known.
func vmSSHAddr(vm *model.VM) string {
	host, port := vmSSHHostPort(vm)
	if host == "" || port <= 0 {
		return ""
	}
	return net.JoinHostPort(host, strconv.Itoa(port))
}

// ProbeSSHReady dials addr over TCP and verifies an OpenSSH banner ("SSH-") is emitted,
// which reliably distinguishes an active guest sshd from QEMU user-mode slirp port forwarding
// closing immediately while the guest is still booting.
func ProbeSSHReady(addr string, timeout time.Duration) bool {
	if addr == "" {
		return false
	}
	conn, err := net.DialTimeout("tcp", addr, timeout)
	if err != nil {
		return false
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(timeout))
	var hdr [4]byte
	n, err := io.ReadFull(conn, hdr[:])
	return err == nil && n == 4 && string(hdr[:]) == "SSH-"
}

func (s *Server) handleWSVNC(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if _, err := s.mgr.GetVM(name); err != nil {
		writeBackendError(w, err)
		return
	}

	vncConn, err := net.DialTimeout("unix", s.mgr.VMPaths(name).VNCSock, 3*time.Second)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, fmt.Sprintf("vnc socket unavailable for %s: %v", name, err))
		return
	}
	defer vncConn.Close()

	wsConn, err := ws.Upgrade(w, r)
	if err != nil {
		return
	}
	defer wsConn.Close()
	s.bridgeStream(wsConn, vncConn, 32768, nil)
}

// bridgeStream pumps binary WebSocket frames bidirectionally with rw, tearing down cleanly on
// either peer closing or daemon shutdown. If onText returns true, that text frame is swallowed.
func (s *Server) bridgeStream(conn *ws.Conn, rw io.ReadWriteCloser, bufSize int, onText func([]byte) bool) {
	var once sync.Once
	closeBoth := func() {
		once.Do(func() {
			_ = rw.Close()
			_ = conn.Close()
		})
	}
	defer s.watchStop(closeBoth)()

	go func() {
		defer closeBoth()
		buf := make([]byte, bufSize)
		for {
			n, err := rw.Read(buf)
			if n > 0 && conn.WriteBinary(buf[:n]) != nil {
				return
			}
			if err != nil {
				return
			}
		}
	}()

	for {
		op, data, err := conn.ReadMessage()
		if err != nil {
			closeBoth()
			return
		}
		if op == ws.OpText && onText != nil && onText(data) {
			continue
		}
		if len(data) > 0 {
			if _, werr := rw.Write(data); werr != nil {
				closeBoth()
				return
			}
		}
	}
}

// watchStop invokes fn if the server shuts down before the returned cancel function is called.
func (s *Server) watchStop(fn func()) func() {
	done := make(chan struct{})
	go func() {
		select {
		case <-s.stopCh:
			fn()
		case <-done:
		}
	}()
	return func() { close(done) }
}

// --- Helpers ---

func vmActionHandler(fn func(string) (*model.VM, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		vm, err := fn(r.PathValue("name"))
		writeResult(w, http.StatusOK, vm, err)
	}
}

func jsonHandler[Req, Resp any](status int, fn func(*http.Request, Req) (Resp, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req Req
		if err := decodeJSON(r, &req); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		resp, err := fn(r, req)
		writeResult(w, status, resp, err)
	}
}

func nonNilSlice[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

func writeResult(w http.ResponseWriter, status int, v any, err error) {
	if err != nil {
		writeBackendError(w, err)
		return
	}
	writeJSON(w, status, v)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Printf("omamox api: encode json: %v", err)
	}
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func writeBackendError(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	switch {
	case errors.Is(err, manager.ErrNotFound):
		status = http.StatusNotFound
	case errors.Is(err, manager.ErrExists), errors.Is(err, manager.ErrConflict):
		status = http.StatusConflict
	case errors.Is(err, manager.ErrInvalid):
		status = http.StatusBadRequest
	case errors.Is(err, manager.ErrTimeout):
		status = http.StatusGatewayTimeout
	}
	writeError(w, status, err.Error())
}

func queryBool(r *http.Request, key string) bool {
	v := r.URL.Query().Get(key)
	return v == "true" || v == "1"
}

func decodeJSON(r *http.Request, dst any) error {
	defer r.Body.Close()
	if err := json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(dst); err != nil {
		return fmt.Errorf("invalid JSON body: %w", err)
	}
	return nil
}

func decodeOptionalJSON(r *http.Request, dst any) error {
	if r.Body == nil {
		return nil
	}
	defer r.Body.Close()
	data, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		return err
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return nil
	}
	if err := json.Unmarshal(data, dst); err != nil {
		return fmt.Errorf("invalid JSON body: %w", err)
	}
	return nil
}

func isTerminalControl(data []byte) bool {
	if len(data) == 0 || data[0] != '{' {
		return false
	}
	var ctrl terminalControlMsg
	return json.Unmarshal(data, &ctrl) == nil && (ctrl.Type == "resize" || ctrl.Type == "ping")
}

func parseClampedInt(raw string, def, minVal, maxVal int) int {
	if raw == "" {
		return def
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return def
	}
	return min(max(n, minVal), maxVal)
}

func filterEnv(env []string, dropKeys ...string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		drop := false
		for _, k := range dropKeys {
			if strings.HasPrefix(kv, k+"=") {
				drop = true
				break
			}
		}
		if !drop {
			out = append(out, kv)
		}
	}
	return out
}
