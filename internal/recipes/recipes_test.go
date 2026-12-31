package recipes

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"omamox/internal/model"
)

func TestParseAndForceLoopbackPorts(t *testing.T) {
	raw := "\xef\xbb\xbf---\r\n" +
		"name: web-stack\r\n" +
		"title: \"Web Stack\"\r\n" +
		"description: 'Nginx + API box'\r\n" +
		"category: homelab\r\n" +
		"preset: SMALL\r\n" +
		"mode: TINY\r\n" +
		"image: base\r\n" +
		"ports: 8080:80, 5353:53/udp, 0.0.0.0:9000:9000/tcp\r\n" +
		"---\r\n\r\n" +
		"Some notes with a plain code snippet first:\r\n\r\n" +
		"```\r\nignored plain block\r\n```\r\n\r\n" +
		"```sh\r\n#!/bin/sh\r\necho hello\r\n```\r\n"

	r, err := Parse(raw)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if r.Name != "web-stack" || r.Title != "Web Stack" || r.Description != "Nginx + API box" ||
		r.Category != "homelab" || r.Preset != "small" || r.Mode != "tiny" || r.Image != "base" {
		t.Fatalf("unexpected parsed metadata: %+v", r)
	}
	if len(r.Ports) != 3 {
		t.Fatalf("expected 3 ports, got %+v", r.Ports)
	}
	if r.Ports[0] != (model.PortForward{Protocol: "tcp", HostIP: "127.0.0.1", HostPort: 8080, GuestPort: 80}) {
		t.Fatalf("unexpected port[0]: %+v", r.Ports[0])
	}
	if r.Ports[1] != (model.PortForward{Protocol: "udp", HostIP: "127.0.0.1", HostPort: 5353, GuestPort: 53}) {
		t.Fatalf("unexpected port[1]: %+v", r.Ports[1])
	}
	if r.Ports[2] != (model.PortForward{Protocol: "tcp", HostIP: "0.0.0.0", HostPort: 9000, GuestPort: 9000}) {
		t.Fatalf("unexpected port[2]: %+v", r.Ports[2])
	}
	if r.CloudInit != "#!/bin/sh\necho hello\n" {
		t.Fatalf("unexpected cloud_init: %q", r.CloudInit)
	}

	sanitized, err := ForceLoopbackPorts(raw)
	if err != nil {
		t.Fatalf("ForceLoopbackPorts: %v", err)
	}
	reparsed, err := Parse(sanitized)
	if err != nil {
		t.Fatalf("Parse(ForceLoopbackPorts): %v\n%s", err, sanitized)
	}
	if len(reparsed.Ports) != 3 {
		t.Fatalf("expected 3 sanitized ports, got %+v", reparsed.Ports)
	}
	for _, pf := range reparsed.Ports {
		if pf.HostIP != "127.0.0.1" {
			t.Fatalf("expected HostIP=127.0.0.1 after ForceLoopbackPorts, got %+v", pf)
		}
	}
}

func TestParseCloudConfigAndYAMLListPorts(t *testing.T) {
	raw := `---
name: cloud-cfg-box
ports:
  - 8443:443
  - 51820:51820/udp
---

` + "```yaml\n#cloud-config\npackages:\n  - htop\n```\n"

	r, err := Parse(raw)
	if err != nil {
		t.Fatalf("Parse cloud-config: %v", err)
	}
	if r.Title != "cloud-cfg-box" {
		t.Fatalf("expected title fallback to name, got %q", r.Title)
	}
	if len(r.Ports) != 2 || r.Ports[1].Protocol != "udp" || r.Ports[1].HostPort != 51820 {
		t.Fatalf("unexpected YAML list ports: %+v", r.Ports)
	}
	if !strings.HasPrefix(r.CloudInit, "#cloud-config\n") {
		t.Fatalf("unexpected cloud_init: %q", r.CloudInit)
	}
}

func TestParseValidationErrors(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{
			name: "missing frontmatter",
			raw:  "# Hello\n```bash\n#!/bin/bash\necho hi\n```\n",
			want: "frontmatter",
		},
		{
			name: "unterminated frontmatter",
			raw:  "---\nname: foo\n```bash\n#!/bin/bash\n```\n",
			want: "unterminated",
		},
		{
			name: "invalid name traversal",
			raw:  "---\nname: ../evil\n---\n```bash\n#!/bin/bash\necho hi\n```\n",
			want: "invalid recipe name",
		},
		{
			name: "invalid preset",
			raw:  "---\nname: bad-preset\npreset: huge\n---\n```bash\n#!/bin/bash\necho hi\n```\n",
			want: "invalid recipe preset",
		},
		{
			name: "invalid mode",
			raw:  "---\nname: bad-mode\nmode: server\n---\n```bash\n#!/bin/bash\necho hi\n```\n",
			want: "invalid recipe mode",
		},
		{
			name: "invalid port protocol",
			raw:  "---\nname: bad-port\nports: 8080:80/sctp\n---\n```bash\n#!/bin/bash\necho hi\n```\n",
			want: "invalid port protocol",
		},
		{
			name: "duplicate host port",
			raw:  "---\nname: dup-port\nports: 8080:80, 8080:81\n---\n```bash\n#!/bin/bash\necho hi\n```\n",
			want: "duplicate port forward",
		},
		{
			name: "missing code block",
			raw:  "---\nname: no-code\n---\nJust text.\n",
			want: "fenced bash, sh, or yaml",
		},
		{
			name: "missing shebang or cloud-config",
			raw:  "---\nname: bad-script\n---\n```bash\necho missing shebang\n```\n",
			want: "#cloud-config or a #! shebang",
		},
		{
			name: "nul byte",
			raw:  "---\nname: nul\n---\n```bash\n#!/bin/bash\necho \x00\n```\n",
			want: "NUL byte",
		},
		{
			name: "oversized",
			raw:  "---\nname: big\n---\n```bash\n#!/bin/bash\n" + strings.Repeat("a", maxRecipeBytes+10) + "\n```\n",
			want: "exceeds",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse(tc.raw)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Parse(%s): got err=%v, want substring %q", tc.name, err, tc.want)
			}
		})
	}
}

func TestLoadAllUserRecipesAndMissingDir(t *testing.T) {
	// Non-existent user dir returns an empty list without error.
	missing := filepath.Join(t.TempDir(), "does-not-exist")
	baseList, err := LoadAll(missing)
	if err != nil {
		t.Fatalf("LoadAll missing dir: %v", err)
	}
	if len(baseList) != 0 {
		t.Fatalf("expected 0 recipes by default, got %d", len(baseList))
	}

	userDir := t.TempDir()
	// Add two custom recipes + hidden/non-md/corrupt files that should be ignored.
	customOne := "---\nname: dev-box\ntitle: Dev Box\npreset: medium\n---\n```bash\n#!/bin/bash\necho dev-box\n```\n"
	customTwo := "---\nname: my-app\ntitle: My App\npreset: small\n---\n```bash\n#!/bin/bash\necho my-app\n```\n"
	if err := os.WriteFile(filepath.Join(userDir, "dev-box.md"), []byte(customOne), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(userDir, "my-app.md"), []byte(customTwo), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(userDir, ".ignored.md"), []byte("broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(userDir, "notes.txt"), []byte("not a recipe"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Corrupt user recipe should be skipped with a warning rather than breaking LoadAll
	if err := os.WriteFile(filepath.Join(userDir, "corrupt.md"), []byte("not valid frontmatter"), 0o600); err != nil {
		t.Fatal(err)
	}

	loaded, err := LoadAll(userDir)
	if err != nil {
		t.Fatalf("LoadAll user dir: %v", err)
	}
	if len(loaded) != 2 {
		t.Fatalf("expected 2 user recipes, got %d", len(loaded))
	}
	if loaded[0].Name != "dev-box" || loaded[0].BuiltIn || loaded[0].Title != "Dev Box" || loaded[0].Preset != "medium" {
		t.Fatalf("unexpected recipe[0]: %+v", loaded[0])
	}
	if loaded[1].Name != "my-app" || loaded[1].BuiltIn || loaded[1].Title != "My App" {
		t.Fatalf("unexpected recipe[1]: %+v", loaded[1])
	}
}
