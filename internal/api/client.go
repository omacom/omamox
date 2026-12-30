package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"omamox/internal/config"
	"omamox/internal/model"
)

const (
	shortTimeout = 60 * time.Second
	longTimeout  = 30 * time.Minute // multi-GB disk import/seal/clone/snapshot ops
)

// Client talks to the Omamox daemon over its local Unix socket (preferred) or TCP HTTP URL.
type Client struct {
	httpClient *http.Client
	longClient *http.Client
	baseURL    string
	webURL     string
	endpoint   string
	token      string
}

// NewClient creates an API client. When addrOverride (or OMAMOX_ADDR) is set, it connects
// over TCP; otherwise it prefers cfg.SocketPath if present and falls back to cfg.ListenAddr.
func NewClient(cfg config.Config, addrOverride string) *Client {
	addr := strings.TrimSpace(addrOverride)
	if addr == "" {
		addr = strings.TrimSpace(os.Getenv("OMAMOX_ADDR"))
	}

	if addr == "" && cfg.SocketPath != "" {
		if _, err := os.Stat(cfg.SocketPath); err == nil {
			sockPath := cfg.SocketPath
			tr := &http.Transport{
				DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
					var d net.Dialer
					return d.DialContext(ctx, "unix", sockPath)
				},
			}
			return &Client{
				httpClient: &http.Client{Transport: tr, Timeout: shortTimeout},
				longClient: &http.Client{Transport: tr, Timeout: longTimeout},
				baseURL:    "http://omamox.local",
				webURL:     normalizeHTTPURL(cfg.ListenAddr),
				endpoint:   "unix://" + sockPath,
			}
		}
	}

	if addr == "" {
		addr = cfg.ListenAddr
	}
	base := normalizeHTTPURL(addr)
	tok := strings.TrimSpace(os.Getenv("OMAMOX_TOKEN"))
	if tok == "" && cfg.DataDir != "" && isLoopbackURL(base) {
		if raw, err := os.ReadFile(cfg.APITokenPath()); err == nil {
			tok = strings.TrimSpace(string(raw))
		}
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	// Allow enough headroom for first-time Tailscale Serve Let's Encrypt ACME cert provisioning.
	tr.TLSHandshakeTimeout = 30 * time.Second
	return &Client{
		httpClient: &http.Client{Transport: tr, Timeout: shortTimeout},
		longClient: &http.Client{Transport: tr, Timeout: longTimeout},
		baseURL:    base,
		webURL:     base,
		endpoint:   base,
		token:      tok,
	}
}

func isLoopbackURL(rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "localhost" {
		return true
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback()
	}
	return false
}

// NewClientWithToken creates an API client with an explicit bearer token override
// (e.g., for named remote hosts loaded from config.LoadHosts()).
func NewClientWithToken(cfg config.Config, addrOverride, tokenOverride string) *Client {
	c := NewClient(cfg, addrOverride)
	if tok := strings.TrimSpace(tokenOverride); tok != "" {
		c.SetToken(tok)
	}
	return c
}

// SetToken overrides the bearer token sent on HTTP API requests.
func (c *Client) SetToken(token string) { c.token = strings.TrimSpace(token) }

// BaseURL returns the normalized HTTP/HTTPS daemon base URL.
func (c *Client) BaseURL() string { return c.baseURL }

// Token returns the configured bearer token, if any.
func (c *Client) Token() string { return c.token }

// WebURL returns the browser-accessible HTTP URL for the Omamox Web UI.
func (c *Client) WebURL() string { return c.webURL }

func normalizeHTTPURL(addr string) string {
	addr = strings.TrimSpace(addr)
	if !strings.HasPrefix(addr, "http://") && !strings.HasPrefix(addr, "https://") {
		addr = "http://" + localListenHostPort(addr)
	}
	return strings.TrimRight(addr, "/")
}

func (c *Client) doWithClient(hc *http.Client, method, path string, reqBody any, respBody any) error {
	var bodyReader io.Reader
	if reqBody != nil {
		data, err := json.Marshal(reqBody)
		if err != nil {
			return err
		}
		bodyReader = bytes.NewReader(data)
	}

	req, err := http.NewRequest(method, c.baseURL+path, bodyReader)
	if err != nil {
		return err
	}
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}

	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("cannot reach omamox daemon (%s): %w\nHint: start it with 'omamox daemon' or 'omamox systemd install'", c.endpoint, err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 400 {
		var apiErr struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(raw, &apiErr) == nil && apiErr.Error != "" {
			return fmt.Errorf("%s", apiErr.Error)
		}
		return fmt.Errorf("daemon returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	if respBody != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, respBody); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
	}
	return nil
}

func doVal[T any](c *Client, long bool, method, path string, reqBody any) (T, error) {
	var out T
	hc := c.httpClient
	if long {
		hc = c.longClient
	}
	err := c.doWithClient(hc, method, path, reqBody, &out)
	return out, err
}

func doPtr[T any](c *Client, long bool, method, path string, reqBody any) (*T, error) {
	out, err := doVal[T](c, long, method, path, reqBody)
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func vmPath(name, suffix string) string {
	return "/api/v1/vms/" + url.PathEscape(name) + suffix
}

func (c *Client) HostInfo() (model.HostInfo, error) {
	return doVal[model.HostInfo](c, false, http.MethodGet, "/api/v1/host", nil)
}

func (c *Client) HostGPUs() ([]model.HostGPU, error) {
	return doVal[[]model.HostGPU](c, false, http.MethodGet, "/api/v1/host/gpus", nil)
}

func (c *Client) Doctor() ([]model.DoctorCheck, error) {
	return doVal[[]model.DoctorCheck](c, false, http.MethodGet, "/api/v1/doctor", nil)
}

func (c *Client) Presets() ([]model.Preset, error) {
	return doVal[[]model.Preset](c, false, http.MethodGet, "/api/v1/presets", nil)
}

func (c *Client) SSHKeyInfo() (model.SSHKeyInfo, error) {
	return doVal[model.SSHKeyInfo](c, false, http.MethodGet, "/api/v1/ssh-key", nil)
}

func (c *Client) ListAuthorizedSSHKeys() ([]model.AuthorizedSSHKey, error) {
	return doVal[[]model.AuthorizedSSHKey](c, false, http.MethodGet, "/api/v1/ssh-keys", nil)
}

func (c *Client) AddAuthorizedSSHKeys(req model.AddSSHKeyRequest) ([]model.AuthorizedSSHKey, error) {
	return doVal[[]model.AuthorizedSSHKey](c, false, http.MethodPost, "/api/v1/ssh-keys", req)
}

func (c *Client) DeleteAuthorizedSSHKey(id string) error {
	return c.doWithClient(c.httpClient, http.MethodDelete, "/api/v1/ssh-keys/"+url.PathEscape(id), nil, nil)
}

func (c *Client) TailscaleStatus() (model.TailscaleConfig, error) {
	return doVal[model.TailscaleConfig](c, false, http.MethodGet, "/api/v1/tailscale", nil)
}

func (c *Client) SetTailscaleConfig(req model.UpdateTailscaleRequest) (model.TailscaleConfig, error) {
	return doVal[model.TailscaleConfig](c, false, http.MethodPut, "/api/v1/tailscale", req)
}

func (c *Client) SetTailscaleServe(enable bool) (model.TailscaleConfig, error) {
	return doVal[model.TailscaleConfig](c, false, http.MethodPost, "/api/v1/tailscale/serve", map[string]bool{"enable": enable})
}

func (c *Client) ClearTailscaleKey() (model.TailscaleConfig, error) {
	return doVal[model.TailscaleConfig](c, false, http.MethodDelete, "/api/v1/tailscale", nil)
}

func (c *Client) AuthStatus() (AuthStatus, error) {
	return doVal[AuthStatus](c, false, http.MethodGet, "/api/v1/auth/status", nil)
}

func (c *Client) AuthQR() (AuthQR, error) {
	return doVal[AuthQR](c, false, http.MethodGet, "/api/v1/auth/qr", nil)
}

func (c *Client) ThemeCSS() (string, error) {
	req, err := http.NewRequest(http.MethodGet, c.baseURL+"/api/v1/theme.css", nil)
	if err != nil {
		return "", err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("cannot reach omamox daemon (%s): %w\nHint: start it with 'omamox daemon' or 'omamox systemd install'", c.endpoint, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode >= 400 {
		return "", fmt.Errorf("daemon returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return string(raw), nil
}

func (c *Client) ShutdownAll() (ShutdownResult, error) {
	return doVal[ShutdownResult](c, true, http.MethodPost, "/api/v1/system/shutdown", nil)
}

func (c *Client) PoolStatus() (model.PoolStatus, error) {
	return doVal[model.PoolStatus](c, false, http.MethodGet, "/api/v1/pool", nil)
}

func (c *Client) SetPoolConfig(req model.UpdatePoolRequest) (model.PoolStatus, error) {
	return doVal[model.PoolStatus](c, false, http.MethodPut, "/api/v1/pool", req)
}

func (c *Client) DrainPool() (model.PoolStatus, error) {
	return doVal[model.PoolStatus](c, false, http.MethodPost, "/api/v1/pool/drain", nil)
}

func (c *Client) GetDefaults() (*model.HostDefaults, error) {
	return doPtr[model.HostDefaults](c, false, http.MethodGet, "/api/v1/defaults", nil)
}

func (c *Client) SetDefaults(req model.UpdateHostDefaultsRequest) (*model.HostDefaults, error) {
	return doPtr[model.HostDefaults](c, false, http.MethodPut, "/api/v1/defaults", req)
}

func (c *Client) ListRecipes() ([]*model.Recipe, error) {
	return doVal[[]*model.Recipe](c, false, http.MethodGet, "/api/v1/recipes", nil)
}

func (c *Client) GetRecipe(name string) (*model.Recipe, error) {
	return doPtr[model.Recipe](c, false, http.MethodGet, "/api/v1/recipes/"+url.PathEscape(name), nil)
}

func (c *Client) SaveRecipe(raw string) (*model.Recipe, error) {
	return doPtr[model.Recipe](c, false, http.MethodPost, "/api/v1/recipes", map[string]string{"raw": raw})
}

func (c *Client) PullRecipe(rawURL string, force ...bool) (*model.Recipe, error) {
	body := map[string]any{"url": rawURL}
	if len(force) > 0 && force[0] {
		body["force"] = true
	}
	return doPtr[model.Recipe](c, false, http.MethodPost, "/api/v1/recipes/pull", body)
}

func (c *Client) DeleteRecipe(name string) error {
	return c.doWithClient(c.httpClient, http.MethodDelete, "/api/v1/recipes/"+url.PathEscape(name), nil, nil)
}

func (c *Client) ListVMs() ([]*model.VM, error) {
	return doVal[[]*model.VM](c, false, http.MethodGet, "/api/v1/vms", nil)
}

func (c *Client) GetVM(name string) (*model.VM, error) {
	return doPtr[model.VM](c, false, http.MethodGet, vmPath(name, ""), nil)
}

func (c *Client) CreateVM(req model.CreateVMRequest) (*model.VM, error) {
	return doPtr[model.VM](c, true, http.MethodPost, "/api/v1/vms", req)
}

func (c *Client) UpdateVM(name string, req model.UpdateVMRequest) (*model.VM, error) {
	return doPtr[model.VM](c, true, http.MethodPatch, vmPath(name, ""), req)
}

func (c *Client) DeleteVM(name string) error {
	return c.doWithClient(c.httpClient, http.MethodDelete, vmPath(name, ""), nil, nil)
}

func (c *Client) StartVM(name string) (*model.VM, error) {
	return doPtr[model.VM](c, false, http.MethodPost, vmPath(name, "/start"), nil)
}

func (c *Client) StopVM(name string, force bool) (*model.VM, error) {
	suffix := "/stop"
	if force {
		suffix += "?force=true"
	}
	return doPtr[model.VM](c, false, http.MethodPost, vmPath(name, suffix), nil)
}

func (c *Client) RestartVM(name string) (*model.VM, error) {
	return doPtr[model.VM](c, false, http.MethodPost, vmPath(name, "/restart"), nil)
}

func (c *Client) PauseVM(name string) (*model.VM, error) {
	return doPtr[model.VM](c, false, http.MethodPost, vmPath(name, "/pause"), nil)
}

func (c *Client) ResumeVM(name string) (*model.VM, error) {
	return doPtr[model.VM](c, false, http.MethodPost, vmPath(name, "/resume"), nil)
}

func (c *Client) CloneVM(src string, req model.CloneVMRequest) (*model.VM, error) {
	return doPtr[model.VM](c, true, http.MethodPost, vmPath(src, "/clone"), req)
}

func (c *Client) SealVM(name string, req model.SealVMRequest) (*model.Image, error) {
	return doPtr[model.Image](c, true, http.MethodPost, vmPath(name, "/seal"), req)
}

func (c *Client) ExecVM(name string, req model.ExecRequest) (*model.ExecResult, error) {
	return doPtr[model.ExecResult](c, true, http.MethodPost, vmPath(name, "/exec"), req)
}

func (c *Client) ScreenshotVM(name string) ([]byte, error) {
	req, err := http.NewRequest(http.MethodGet, c.baseURL+vmPath(name, "/screenshot"), nil)
	if err != nil {
		return nil, err
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("cannot reach omamox daemon (%s): %w\nHint: start it with 'omamox daemon' or 'omamox systemd install'", c.endpoint, err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		var apiErr struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(raw, &apiErr) == nil && apiErr.Error != "" {
			return nil, fmt.Errorf("%s", apiErr.Error)
		}
		return nil, fmt.Errorf("daemon returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return raw, nil
}

func (c *Client) SendKeysVM(name string, keys []string, text string) error {
	body := struct {
		Keys []string `json:"keys,omitempty"`
		Text string   `json:"text,omitempty"`
	}{
		Keys: keys,
		Text: text,
	}
	hc := c.httpClient
	if text != "" {
		hc = c.longClient // returns when the text is typed, 20-40 ms per character
	}
	return c.doWithClient(hc, http.MethodPost, vmPath(name, "/keys"), body, nil)
}

func (c *Client) MouseVM(name string, req model.MouseRequest) error {
	return c.doWithClient(c.httpClient, http.MethodPost, vmPath(name, "/mouse"), req, nil)
}

func (c *Client) WaitVM(name string, req model.WaitRequest) (*model.WaitResult, error) {
	return doPtr[model.WaitResult](c, true, http.MethodPost, vmPath(name, "/wait"), req)
}

func (c *Client) ReadGuestFile(name, path string, asBase64 bool) (*model.GuestFileResponse, error) {
	q := url.Values{}
	q.Set("path", path)
	if asBase64 {
		q.Set("base64", "true")
	}
	return doPtr[model.GuestFileResponse](c, false, http.MethodGet, vmPath(name, "/file?"+q.Encode()), nil)
}

func (c *Client) WriteGuestFile(name string, req model.GuestFileRequest) (*model.GuestFileResponse, error) {
	return doPtr[model.GuestFileResponse](c, false, http.MethodPost, vmPath(name, "/file"), req)
}

func (c *Client) StartRecording(name, outPath string, fps int) (*model.RecordingStatus, error) {
	body := struct {
		OutPath string `json:"out_path,omitempty"`
		FPS     int    `json:"fps,omitempty"`
	}{
		OutPath: outPath,
		FPS:     fps,
	}
	return doPtr[model.RecordingStatus](c, false, http.MethodPost, vmPath(name, "/record/start"), body)
}

func (c *Client) StopRecording(name string) (*model.RecordingStatus, error) {
	return doPtr[model.RecordingStatus](c, true, http.MethodPost, vmPath(name, "/record/stop"), nil)
}

func (c *Client) RecordingStatus(name string) (*model.RecordingStatus, error) {
	return doPtr[model.RecordingStatus](c, false, http.MethodGet, vmPath(name, "/record"), nil)
}

func (c *Client) ListRecordings(name string) ([]model.RecordingStatus, error) {
	return doVal[[]model.RecordingStatus](c, false, http.MethodGet, vmPath(name, "/recordings"), nil)
}

func (c *Client) ExportVMToWriter(name string, w io.Writer) error {
	req, err := http.NewRequest(http.MethodGet, c.baseURL+vmPath(name, "/export"), nil)
	if err != nil {
		return err
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.longClient.Do(req)
	if err != nil {
		return fmt.Errorf("cannot reach omamox daemon (%s): %w\nHint: start it with 'omamox daemon' or 'omamox systemd install'", c.endpoint, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		var apiErr struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(raw, &apiErr) == nil && apiErr.Error != "" {
			return fmt.Errorf("%s", apiErr.Error)
		}
		return fmt.Errorf("daemon returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	_, err = io.Copy(w, resp.Body)
	return err
}

func (c *Client) ImportVM(req model.ImportVMRequest) (*model.VM, error) {
	return doPtr[model.VM](c, true, http.MethodPost, "/api/v1/vms/import", req)
}

func (c *Client) GliffInfo(name string) (*model.GliffInfo, error) {
	return doPtr[model.GliffInfo](c, false, http.MethodGet, vmPath(name, "/gliff"), nil)
}

func (c *Client) LaunchGliff(name string, headless bool) (*model.GliffInfo, error) {
	return doPtr[model.GliffInfo](c, false, http.MethodPost, vmPath(name, "/gliff"), map[string]bool{"headless": headless})
}

func (c *Client) VMLogs(name string, lines int) (string, error) {
	return c.GetLogs(name, lines)
}

func (c *Client) GetLogs(name string, tailLines int) (string, error) {
	out, err := doVal[struct {
		Logs string `json:"logs"`
	}](c, false, http.MethodGet, fmt.Sprintf("%s?lines=%d", vmPath(name, "/logs"), tailLines), nil)
	return out.Logs, err
}

func (c *Client) SSHReady(name string) (SSHReadyStatus, error) {
	return doVal[SSHReadyStatus](c, false, http.MethodGet, vmPath(name, "/ssh-ready"), nil)
}

func (c *Client) ListSnapshots(name string) ([]model.Snapshot, error) {
	return doVal[[]model.Snapshot](c, false, http.MethodGet, vmPath(name, "/snapshots"), nil)
}

func (c *Client) CreateSnapshot(vmName, snapName string) (*model.Snapshot, error) {
	return c.CreateSnapshotWithOptions(vmName, snapName, false, 0)
}

func (c *Client) CreateSnapshotWithOptions(vmName, snapName string, diskOnly bool, keep int) (*model.Snapshot, error) {
	body := struct {
		Name     string `json:"name,omitempty"`
		DiskOnly bool   `json:"disk_only,omitempty"`
		Keep     int    `json:"keep,omitempty"`
	}{
		Name:     snapName,
		DiskOnly: diskOnly,
		Keep:     keep,
	}
	return doPtr[model.Snapshot](c, true, http.MethodPost, vmPath(vmName, "/snapshots"), body)
}

func (c *Client) PruneSnapshots(vmName string, keep int) ([]string, error) {
	out, err := doVal[struct {
		Deleted []string `json:"deleted"`
	}](c, true, http.MethodPost, vmPath(vmName, "/snapshots/prune"), map[string]int{"keep": keep})
	if err != nil {
		return nil, err
	}
	if out.Deleted == nil {
		return []string{}, nil
	}
	return out.Deleted, nil
}

func (c *Client) RestoreSnapshot(name, snapName string) error {
	return c.doWithClient(c.longClient, http.MethodPost, vmPath(name, "/snapshots/"+url.PathEscape(snapName)+"/restore"), nil, nil)
}

func (c *Client) DeleteSnapshot(name, snapName string) error {
	return c.doWithClient(c.longClient, http.MethodDelete, vmPath(name, "/snapshots/"+url.PathEscape(snapName)), nil, nil)
}

func (c *Client) ListImages() ([]*model.Image, error) {
	return doVal[[]*model.Image](c, false, http.MethodGet, "/api/v1/images", nil)
}

func (c *Client) ImportImage(req model.ImportImageRequest) (*model.Image, error) {
	return doPtr[model.Image](c, true, http.MethodPost, "/api/v1/images/import", req)
}

func (c *Client) StartImagePull(req model.PullImageRequest) (*model.PullJob, error) {
	return doPtr[model.PullJob](c, false, http.MethodPost, "/api/v1/images/pull", req)
}

func (c *Client) CheckImageUpdate(refresh bool) (*model.ImageUpdateInfo, error) {
	p := "/api/v1/images/updates"
	if refresh {
		p += "?refresh=1"
	}
	return doPtr[model.ImageUpdateInfo](c, false, http.MethodGet, p, nil)
}

func (c *Client) StartImageUpdate() (*model.PullJob, error) {
	return doPtr[model.PullJob](c, false, http.MethodPost, "/api/v1/images/update", nil)
}

func (c *Client) ListPullJobs() ([]*model.PullJob, error) {
	return doVal[[]*model.PullJob](c, false, http.MethodGet, "/api/v1/images/pulls", nil)
}

func (c *Client) GetPullJob(id string) (*model.PullJob, error) {
	return doPtr[model.PullJob](c, false, http.MethodGet, "/api/v1/images/pulls/"+url.PathEscape(id), nil)
}

func (c *Client) CancelPullJob(id string) error {
	return c.doWithClient(c.httpClient, http.MethodDelete, "/api/v1/images/pulls/"+url.PathEscape(id), nil, nil)
}

func (c *Client) DeleteImage(name string) error {
	return c.doWithClient(c.httpClient, http.MethodDelete, "/api/v1/images/"+url.PathEscape(name), nil, nil)
}

func (c *Client) PrepScript() (string, error) {
	out, err := doVal[struct{ Script string `json:"script"` }](c, false, http.MethodGet, "/api/v1/images/prep-script", nil)
	return out.Script, err
}
