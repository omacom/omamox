package bootanim

import (
	"fmt"
	"strings"
	"time"
)

const (
	EnterAltScreen = "\x1b[?1049h\x1b[?25l\x1b[2J"
	LeaveAltScreen = "\x1b[0m\x1b[?25h\x1b[?1049l"
)

// Full Omarchy block-letter logo (81 cols x 10 rows).
var fullLogo = []string{
	"                 ▄▄▄                                                             ",
	" ▄█████▄    ▄███████████▄    ▄███████   ▄███████   ▄███████   ▄█   █▄    ▄█   █▄ ",
	"███   ███  ███   ███   ███  ███   ███  ███   ███  ███   ███  ███   ███  ███   ███",
	"███   ███  ███   ███   ███  ███   ███  ███   ███  ███   █▀   ███   ███  ███   ███",
	"███   ███  ███   ███   ███ ▄███▄▄▄███ ▄███▄▄▄██▀  ███       ▄███▄▄▄███▄ ███▄▄▄███",
	"███   ███  ███   ███   ███ ▀███▀▀▀███ ▀███▀▀▀▀    ███      ▀▀███▀▀▀███  ▀▀▀▀▀▀███",
	"███   ███  ███   ███   ███  ███   ███ ██████████  ███   █▄   ███   ███  ▄██   ███",
	"███   ███  ███   ███   ███  ███   ███  ███   ███  ███   ███  ███   ███  ███   ███",
	" ▀█████▀    ▀█   ███   █▀   ███   █▀   ███   ███  ███████▀   ███   █▀    ▀█████▀ ",
	"                                       ███   █▀                                  ",
}

// Compact OMAMOX block mark for narrower terminals (38 cols x 5 rows).
var compactLogo = []string{
	"▄▀▀▀▄ ▄   ▄ ▄▀▀▀▄ ▄   ▄ ▄▀▀▀▄ ▀▄ ▄▀",
	"█   █ ██▄██ █▀▀▀█ ██▄██ █   █   █  ",
	"▀▄▄▄▀ █ ▀ █ █   █ █ ▀ █ ▀▄▄▄▀ ▄▀ ▀▄",
}

var spinnerFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

// RenderFrame renders one flicker-free ANSI frame centered inside a cols x rows terminal.
// Uses standard ANSI palette codes so it adapts to every dark and light Omarchy theme.
func RenderFrame(label string, elapsed time.Duration, frame, cols, rows int) string {
	if cols <= 0 {
		cols = 80
	}
	if rows <= 0 {
		rows = 24
	}

	spin := spinnerFrames[frame%len(spinnerFrames)]
	statusPlain := fmt.Sprintf("%s  %s  %.1fs", spin, label, elapsed.Seconds())

	// Very small terminal: single centered/inline animated line without alt-screen art overflow.
	if cols < 40 || rows < 10 {
		return fmt.Sprintf("\x1b[H\x1b[2K\x1b[1;36m%s\x1b[0m  %s  \x1b[2m%.1fs\x1b[0m\x1b[J",
			spin, label, elapsed.Seconds())
	}

	var logo []string
	var beamWidth int
	if cols >= 85 && rows >= 16 {
		logo = fullLogo
		beamWidth = 44
	} else {
		logo = compactLogo
		beamWidth = 30
	}

	logoWidth := runeLen(logo[0])
	blockHeight := len(logo) + 4 // logo + blank + beam + blank + status
	topPad := (rows - blockHeight) / 2
	if topPad < 1 {
		topPad = 1
	}

	var b strings.Builder
	b.Grow(4096)
	b.WriteString("\x1b[H")
	for i := 0; i < topPad; i++ {
		b.WriteString("\x1b[2K\r\n")
	}

	// Sweep a diagonal shimmer wave smoothly across the block logo.
	leftPad := max((cols-logoWidth)/2, 0)
	waveSpan := logoWidth + 28
	wavePos := (frame * 2) % waveSpan

	for rowIdx, line := range logo {
		b.WriteString("\x1b[2K")
		if leftPad > 0 {
			b.WriteString(strings.Repeat(" ", leftPad))
		}
		lastTier := -1
		col := 0
		for _, r := range line {
			if r == ' ' {
				if lastTier != 0 {
					b.WriteString("\x1b[0m")
					lastTier = 0
				}
				b.WriteRune(' ')
				col++
				continue
			}
			// Diagonal wave distance
			d := (col + rowIdx*2) - (wavePos - 10)
			if d < 0 {
				d = -d
			}
			tier := 1 // dim base
			switch {
			case d <= 2:
				tier = 4 // bright white/fg core
			case d <= 6:
				tier = 3 // bold accent
			case d <= 11:
				tier = 2 // accent
			}
			if tier != lastTier {
				switch tier {
				case 1:
					b.WriteString("\x1b[0;2m")
				case 2:
					b.WriteString("\x1b[0;36m")
				case 3:
					b.WriteString("\x1b[1;36m")
				case 4:
					b.WriteString("\x1b[1m")
				}
				lastTier = tier
			}
			b.WriteRune(r)
			col++
		}
		b.WriteString("\x1b[0m\r\n")
	}

	// Blank spacer
	b.WriteString("\x1b[2K\r\n")

	// Gliding scanner pulse beam
	beamPad := max((cols-beamWidth)/2, 0)
	b.WriteString("\x1b[2K")
	if beamPad > 0 {
		b.WriteString(strings.Repeat(" ", beamPad))
	}
	b.WriteString(renderBeam(beamWidth, frame))
	b.WriteString("\x1b[0m\r\n")

	// Blank spacer
	b.WriteString("\x1b[2K\r\n")

	// Centered status line
	statusPad := max((cols-runeLen(statusPlain))/2, 0)
	b.WriteString("\x1b[2K")
	if statusPad > 0 {
		b.WriteString(strings.Repeat(" ", statusPad))
	}
	fmt.Fprintf(&b, "\x1b[1;36m%s\x1b[0m  %s  \x1b[2m%.1fs\x1b[0m\x1b[J",
		spin, label, elapsed.Seconds())

	return b.String()
}

func renderBeam(width, frame int) string {
	// Bounce smoothly back and forth across [0, width-1]
	period := 2 * (width - 1)
	pos := frame % period
	if pos >= width {
		pos = period - pos
	}

	var b strings.Builder
	lastTier := -1
	for i := 0; i < width; i++ {
		d := i - pos
		if d < 0 {
			d = -d
		}
		var ch rune
		var tier int
		switch {
		case d == 0:
			ch, tier = '█', 4
		case d == 1:
			ch, tier = '▓', 3
		case d == 2:
			ch, tier = '▒', 2
		case d == 3:
			ch, tier = '░', 2
		default:
			ch, tier = '─', 1
		}
		if tier != lastTier {
			switch tier {
			case 1:
				b.WriteString("\x1b[0;2m")
			case 2:
				b.WriteString("\x1b[0;36m")
			case 3:
				b.WriteString("\x1b[1;36m")
			case 4:
				b.WriteString("\x1b[1m")
			}
			lastTier = tier
		}
		b.WriteRune(ch)
	}
	return b.String()
}

func runeLen(s string) int {
	n := 0
	for range s {
		n++
	}
	return n
}
