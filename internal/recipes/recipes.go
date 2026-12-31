package recipes

import (
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"omamox/internal/model"
	"omamox/internal/qemu"
)

const maxRecipeBytes = 256 * 1024

var validNameRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,62}$`)

// Parse parses a single-file Markdown recipe containing YAML-like key:value
// frontmatter delimited by `---` lines and a fenced code block (bash, sh, or yaml)
// holding a valid `#cloud-config` or `#!...` script.
func Parse(raw string) (*model.Recipe, error) {
	if len(raw) > maxRecipeBytes {
		return nil, fmt.Errorf("recipe exceeds %d KiB limit", maxRecipeBytes/1024)
	}
	if strings.ContainsRune(raw, 0) {
		return nil, errors.New("recipe must be valid UTF-8 text (contains NUL byte)")
	}

	norm := strings.TrimPrefix(raw, "\xef\xbb\xbf")
	norm = strings.ReplaceAll(norm, "\r\n", "\n")
	lines := strings.Split(norm, "\n")

	// Skip optional leading blank lines before opening frontmatter fence.
	start := 0
	for start < len(lines) && strings.TrimSpace(lines[start]) == "" {
		start++
	}
	if start >= len(lines) || strings.TrimSpace(lines[start]) != "---" {
		return nil, errors.New("recipe must start with '---' frontmatter")
	}

	end := -1
	for i := start + 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "---" {
			end = i
			break
		}
	}
	if end < 0 {
		return nil, errors.New("unterminated '---' frontmatter")
	}

	r := &model.Recipe{}
	var portTokens []string
	inPortsList := false

	for i := start + 1; i < end; i++ {
		line := lines[i]
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if inPortsList && strings.HasPrefix(trimmed, "-") {
			item := unquoteScalar(strings.TrimSpace(strings.TrimPrefix(trimmed, "-")))
			if item != "" {
				portTokens = append(portTokens, item)
			}
			continue
		}
		inPortsList = false

		k, v, ok := strings.Cut(trimmed, ":")
		if !ok {
			return nil, fmt.Errorf("invalid frontmatter line %d: %q", i+1, trimmed)
		}
		key := strings.ToLower(strings.TrimSpace(k))
		val := strings.TrimSpace(v)

		switch key {
		case "name":
			r.Name = unquoteScalar(val)
		case "title":
			r.Title = unquoteScalar(val)
		case "description":
			r.Description = unquoteScalar(val)
		case "category":
			r.Category = unquoteScalar(val)
		case "preset":
			r.Preset = strings.ToLower(unquoteScalar(val))
		case "mode":
			r.Mode = strings.ToLower(unquoteScalar(val))
		case "image":
			r.Image = unquoteScalar(val)
		case "ports":
			if val == "" {
				inPortsList = true
				continue
			}
			val = strings.TrimSpace(val)
			if strings.HasPrefix(val, "[") && strings.HasSuffix(val, "]") {
				val = strings.TrimSpace(val[1 : len(val)-1])
			} else {
				val = unquoteScalar(val)
			}
			for _, part := range strings.Split(val, ",") {
				tok := unquoteScalar(strings.TrimSpace(part))
				if tok != "" {
					portTokens = append(portTokens, tok)
				}
			}
		}
	}

	if err := ValidateName(r.Name); err != nil {
		return nil, err
	}
	if r.Title == "" {
		r.Title = r.Name
	}
	if r.Preset != "" {
		switch r.Preset {
		case "nano", "small", "medium", "large", "custom":
		default:
			return nil, fmt.Errorf("invalid recipe preset %q (use nano, small, medium, large, or custom)", r.Preset)
		}
	}
	if r.Mode != "" && r.Mode != model.ModeTiny && r.Mode != model.ModeFull {
		return nil, fmt.Errorf("invalid recipe mode %q (use %q or %q)", r.Mode, model.ModeTiny, model.ModeFull)
	}
	if r.Image != "" {
		if err := ValidateName(r.Image); err != nil {
			return nil, fmt.Errorf("invalid recipe image %q", r.Image)
		}
	}

	if len(portTokens) > 0 {
		ports, err := parsePortTokens(portTokens)
		if err != nil {
			return nil, err
		}
		r.Ports = ports
	}

	code, err := extractFirstCodeBlock(lines[end+1:])
	if err != nil {
		return nil, err
	}
	kind, normalizedCI, err := qemu.ValidateCustomCloudInit(code)
	if err != nil {
		return nil, fmt.Errorf("invalid recipe cloud-init block: %w", err)
	}
	if kind == "" {
		return nil, errors.New("recipe code block must contain a #cloud-config or #! script")
	}
	r.CloudInit = normalizedCI

	rawOut := strings.TrimRight(norm, "\n") + "\n"
	r.Raw = rawOut
	return r, nil
}

// ValidateName verifies that a recipe name is safe and matches Omamox naming rules.
func ValidateName(name string) error {
	if name == "" || !validNameRe.MatchString(name) || strings.Contains(name, "..") {
		return fmt.Errorf("invalid recipe name %q (use letters, digits, '-', '_', '.')", name)
	}
	return nil
}

// ForceLoopbackPorts parses raw and rewrites any non-loopback port forwards
// in its frontmatter to 127.0.0.1 so pulled recipes cannot bind LAN/0.0.0.0 ports.
func ForceLoopbackPorts(raw string) (string, error) {
	r, err := Parse(raw)
	if err != nil {
		return "", err
	}
	needsRewrite := false
	for _, pf := range r.Ports {
		if pf.HostIP != "127.0.0.1" {
			needsRewrite = true
			break
		}
	}
	if !needsRewrite {
		return r.Raw, nil
	}

	loopbackTokens := make([]string, 0, len(r.Ports))
	for _, pf := range r.Ports {
		tok := fmt.Sprintf("127.0.0.1:%d:%d", pf.HostPort, pf.GuestPort)
		if pf.Protocol != "" && pf.Protocol != "tcp" {
			tok += "/" + pf.Protocol
		}
		loopbackTokens = append(loopbackTokens, tok)
	}

	lines := strings.Split(r.Raw, "\n")
	start := 0
	for start < len(lines) && strings.TrimSpace(lines[start]) == "" {
		start++
	}
	end := -1
	for i := start + 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "---" {
			end = i
			break
		}
	}
	if end < 0 {
		return r.Raw, nil
	}

	out := make([]string, 0, len(lines))
	out = append(out, lines[:start+1]...)
	skipList := false
	for i := start + 1; i < end; i++ {
		trimmed := strings.TrimSpace(lines[i])
		if skipList {
			if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "-") {
				continue
			}
			skipList = false
		}
		if k, v, ok := strings.Cut(trimmed, ":"); ok && strings.EqualFold(strings.TrimSpace(k), "ports") {
			if strings.TrimSpace(v) == "" {
				skipList = true
			}
			continue
		}
		out = append(out, lines[i])
	}
	out = append(out, "ports: "+strings.Join(loopbackTokens, ", "))
	out = append(out, lines[end:]...)
	return strings.Join(out, "\n"), nil
}

// LoadAll returns user-saved recipes from userDir sorted by name.
func LoadAll(userDir string) ([]*model.Recipe, error) {
	byName := make(map[string]*model.Recipe)

	if strings.TrimSpace(userDir) != "" {
		entries, err := os.ReadDir(userDir)
		if err != nil {
			if !os.IsNotExist(err) {
				return nil, fmt.Errorf("read user recipes dir %s: %w", userDir, err)
			}
		} else {
			for _, e := range entries {
				name := e.Name()
				if e.IsDir() || strings.HasPrefix(name, ".") || !strings.HasSuffix(strings.ToLower(name), ".md") {
					continue
				}
				fullPath := filepath.Join(userDir, name)
				data, err := os.ReadFile(fullPath)
				if err != nil {
					log.Printf("warning: skipping unreadable user recipe %s: %v", name, err)
					continue
				}
				r, err := Parse(string(data))
				if err != nil {
					log.Printf("warning: skipping invalid user recipe %s: %v", name, err)
					continue
				}
				r.BuiltIn = false
				byName[r.Name] = r
			}
		}
	}

	out := make([]*model.Recipe, 0, len(byName))
	for _, r := range byName {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func extractFirstCodeBlock(lines []string) (string, error) {
	for i := 0; i < len(lines); i++ {
		trimmed := strings.TrimSpace(lines[i])
		if !strings.HasPrefix(trimmed, "```") {
			continue
		}
		fenceLen := 0
		for fenceLen < len(trimmed) && trimmed[fenceLen] == '`' {
			fenceLen++
		}
		info := strings.TrimSpace(trimmed[fenceLen:])
		lang := ""
		if fields := strings.Fields(info); len(fields) > 0 {
			lang = strings.ToLower(fields[0])
		}
		if lang != "bash" && lang != "sh" && lang != "yaml" && lang != "yml" {
			// Skip non-matching fenced block cleanly until its closing fence.
			for j := i + 1; j < len(lines); j++ {
				if isClosingFence(lines[j], fenceLen) {
					i = j
					break
				}
			}
			continue
		}

		var body []string
		closed := false
		for j := i + 1; j < len(lines); j++ {
			if isClosingFence(lines[j], fenceLen) {
				closed = true
				break
			}
			body = append(body, lines[j])
		}
		if !closed {
			return "", errors.New("unterminated fenced code block in recipe")
		}
		return strings.Join(body, "\n") + "\n", nil
	}
	return "", errors.New("recipe must contain a fenced bash, sh, or yaml code block")
}

func isClosingFence(line string, minTicks int) bool {
	trimmed := strings.TrimSpace(line)
	if len(trimmed) < minTicks {
		return false
	}
	for i := 0; i < len(trimmed); i++ {
		if trimmed[i] != '`' {
			return false
		}
	}
	return true
}

func unquoteScalar(s string) string {
	if len(s) >= 2 {
		if (s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'') {
			return s[1 : len(s)-1]
		}
	}
	return s
}

func parsePortTokens(tokens []string) ([]model.PortForward, error) {
	out := make([]model.PortForward, 0, len(tokens))
	seen := make(map[string]bool, len(tokens))
	for _, raw := range tokens {
		pf, err := parsePortSpec(raw)
		if err != nil {
			return nil, err
		}
		key := fmt.Sprintf("%s:%d", pf.Protocol, pf.HostPort)
		if seen[key] {
			return nil, fmt.Errorf("duplicate port forward %s in recipe", key)
		}
		seen[key] = true
		out = append(out, pf)
	}
	return out, nil
}

func parsePortSpec(raw string) (model.PortForward, error) {
	spec := strings.TrimSpace(raw)
	proto := "tcp"
	if base, p, ok := strings.Cut(spec, "/"); ok {
		spec = strings.TrimSpace(base)
		proto = strings.ToLower(strings.TrimSpace(p))
		if proto != "tcp" && proto != "udp" {
			return model.PortForward{}, fmt.Errorf("invalid port protocol %q in %q (use tcp or udp)", p, raw)
		}
	}

	hostIP := "127.0.0.1"
	var hostPortStr, guestPortStr string

	parts := strings.Split(spec, ":")
	switch len(parts) {
	case 2:
		hostPortStr, guestPortStr = parts[0], parts[1]
	case 3:
		hostIP = strings.TrimSpace(parts[0])
		if hostIP == "" {
			hostIP = "127.0.0.1"
		} else if net.ParseIP(hostIP) == nil {
			return model.PortForward{}, fmt.Errorf("invalid port host IP %q in %q", hostIP, raw)
		}
		hostPortStr, guestPortStr = parts[1], parts[2]
	default:
		return model.PortForward{}, fmt.Errorf("invalid port spec %q (expected host:guest[/proto] or ip:host:guest[/proto])", raw)
	}

	hostPort, err := strconv.Atoi(strings.TrimSpace(hostPortStr))
	if err != nil || hostPort < 1 || hostPort > 65535 {
		return model.PortForward{}, fmt.Errorf("invalid host port in %q", raw)
	}
	guestPort, err := strconv.Atoi(strings.TrimSpace(guestPortStr))
	if err != nil || guestPort < 1 || guestPort > 65535 {
		return model.PortForward{}, fmt.Errorf("invalid guest port in %q", raw)
	}
	return model.PortForward{
		Protocol:  proto,
		HostIP:    hostIP,
		HostPort:  hostPort,
		GuestPort: guestPort,
	}, nil
}
