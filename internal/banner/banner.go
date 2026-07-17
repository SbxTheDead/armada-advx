// Package banner prints the Armada control-plane startup banner. It is used only
// by the operator-facing binaries (armada-server, armada CLI) — never by the
// agent, which stays visually plain so it blends in as an ordinary management
// process on the devices it runs on.
//
// On an interactive terminal it clears the screen and reveals an animated,
// blood-red skull with a typed boot sequence. When output is not a terminal
// (piped to a file, a systemd journal, NO_COLOR), it degrades to a single plain
// line with no escape codes, no screen-clear, and no delay — so logs stay clean.
package banner

import (
	"fmt"
	"os"
	"time"
)

// 256-color escapes for a blood/bone palette.
const (
	cReset   = "\x1b[0m"
	cCrimson = "\x1b[38;5;124m" // skull body
	cBlood   = "\x1b[1;38;5;196m"
	cDark    = "\x1b[38;5;52m" // shadow
	cBone    = "\x1b[38;5;250m"
	cAsh     = "\x1b[38;5;240m"
	cGlow    = "\x1b[1;5;38;5;196m" // blinking bright red (eyes)

	clearScreen = "\x1b[2J\x1b[3J\x1b[H"
	hideCursor  = "\x1b[?25l"
	showCursor  = "\x1b[?25h"
)

// skull is the art, revealed one line at a time. Eye rows glow, tooth rows are
// bone-white, the rim is shadowed — see the color switch in Show.
var skull = []string{
	"                 ______",
	"              .-\"      \"-.",
	"             /            \\",
	"            |,  .-.  .-.  ,|",
	"            | )(__/  \\__)( |",
	"            |/     /\\     \\|",
	"            (_     ^^     _)",
	"             \\__|IIIIII|__/",
	"              | \\IIIIII/ |",
	"              \\          /",
	"               `--------`",
}

// Row roles for coloring.
const (
	eyeRowA   = 3
	eyeRowB   = 4
	teethRowA = 7
	teethRowB = 8
)

// Show prints the banner for an operator binary to w, tagged with subtitle
// (e.g. "control plane" or "operator console").
func Show(w *os.File, subtitle string) {
	if !useColor(w) {
		fmt.Fprintf(w, "armada :: %s\n", subtitle) // clean, escape-free for logs
		return
	}

	fmt.Fprint(w, clearScreen, hideCursor)
	defer fmt.Fprint(w, showCursor)

	fmt.Fprint(w, "\n\n")
	for i, line := range skull {
		color := cCrimson
		switch i {
		case eyeRowA, eyeRowB:
			color = cGlow
		case teethRowA, teethRowB:
			color = cBone
		case 0, 1, len(skull) - 1, len(skull) - 2:
			color = cDark
		}
		fmt.Fprintln(w, "     "+color+line+cReset)
		time.Sleep(28 * time.Millisecond) // line-by-line reveal
	}

	fmt.Fprintln(w)
	fmt.Fprintln(w, "          "+cBlood+"▄▀█ █▀█ █▀▄▀█ ▄▀█ █▀▄ ▄▀█"+cReset)
	fmt.Fprintln(w, "          "+cBlood+"█▀█ █▀▄ █░▀░█ █▀█ █▄▀ █▀█"+cReset)
	fmt.Fprintln(w, "             "+cAsh+"░▒▓ "+cBone+subtitle+cAsh+" ▓▒░"+cReset)
	fmt.Fprintln(w)

	// Typed boot sequence for drama.
	boot := []string{
		cAsh + "  [" + cBlood + "✓" + cAsh + "] binding fleet to the void",
		cAsh + "  [" + cBlood + "✓" + cAsh + "] arming modules",
		cBlood + "  the fleet is awake. it is watching.",
	}
	for _, line := range boot {
		typeLine(w, line+cReset, 14*time.Millisecond)
		time.Sleep(120 * time.Millisecond)
	}
	fmt.Fprintln(w)
}

// typeLine writes s one rune at a time for a typewriter effect. Escape sequences
// embedded in s are emitted whole (they are multi-byte but printed via the same
// loop; terminals apply them the instant they arrive), so color still works.
func typeLine(w *os.File, s string, d time.Duration) {
	for _, r := range s {
		fmt.Fprintf(w, "%c", r)
		if r != '\x1b' && r != '[' && (r < '0' || r > '9') && r != ';' && r != 'm' {
			time.Sleep(d) // only pause on visible characters, not escape bytes
		}
	}
	fmt.Fprintln(w)
}

// useColor reports whether w is an interactive terminal that should get ANSI
// color and animation. NO_COLOR (https://no-color.org) disables it.
func useColor(w *os.File) bool {
	if os.Getenv("NO_COLOR") != "" {
		return false
	}
	info, err := w.Stat()
	if err != nil {
		return false
	}
	return info.Mode()&os.ModeCharDevice != 0
}
