package bootanim

import (
	"strings"
	"testing"
	"time"
)

func TestRenderFrameAdaptsToTerminalSize(t *testing.T) {
	wide := RenderFrame("Waiting for megabox to boot", 2500*time.Millisecond, 4, 120, 32)
	if !strings.Contains(wide, "Waiting for megabox to boot") || !strings.Contains(wide, "2.5s") {
		t.Fatalf("wide frame missing status label:\n%s", wide)
	}
	if !strings.Contains(wide, "██████████") {
		t.Fatalf("wide frame should include full Omarchy block logo")
	}

	med := RenderFrame("Waiting for dev to boot", time.Second, 7, 60, 14)
	if !strings.Contains(med, "Waiting for dev to boot") || !strings.Contains(med, "▄▀▀▀▄") {
		t.Fatalf("medium frame should use compact logo:\n%s", med)
	}

	tiny := RenderFrame("Waiting for dev to boot", 300*time.Millisecond, 1, 30, 8)
	if !strings.Contains(tiny, "Waiting for dev to boot") || strings.Contains(tiny, "▄▀▀▀▄") {
		t.Fatalf("tiny frame should fall back to single-line status:\n%s", tiny)
	}
}

func TestRenderFrameAnimatesAcrossFrames(t *testing.T) {
	f0 := RenderFrame("Waiting for dev to boot", 0, 0, 100, 24)
	f5 := RenderFrame("Waiting for dev to boot", 300*time.Millisecond, 5, 100, 24)
	if f0 == f5 {
		t.Fatal("expected distinct animation frames")
	}
}
