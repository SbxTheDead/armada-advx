// Package banner prints the Armada control-plane startup banner. It is used only
// by the operator-facing binaries (armada-server, armada CLI) — never by the
// agent, which stays visually plain so it blends in as an ordinary management
// process on the devices it runs on.
//
// Color is emitted only to a real terminal (and never when NO_COLOR is set), so
// piping a binary's output to a file or log keeps clean, escape-free ASCII.
package banner

import (
	"fmt"
	"os"
)

var art = []string{
	"          ▄▄███████▄▄",
	"       ▄█▓▓▓▓▓▓▓▓▓▓▓▓▓█▄",
	"      █▓▓▓░░░░░░░░░░░▓▓▓█",
	"     █▓▓░░   ▄     ▄   ░░▓▓█",
	"     █▓▓░░  ▐█▌   ▐█▌  ░░▓▓█",
	"     █▓▓░░░    ▀▀▀    ░░░▓▓█",
	"      █▓▓▓░░  ═════  ░░▓▓▓█",
	"       ▀█▓▓▓▓▓▓▓▓▓▓▓▓▓█▀",
	"          ▀▀███████▀▀",
}

// Show prints the banner for an operator binary to w, tagged with subtitle
// (e.g. "control plane" or "operator console").
func Show(w *os.File, subtitle string) {
	c := useColor(w)
	blood := pick(c, "\x1b[1;31m")
	toxic := pick(c, "\x1b[1;32m")
	bone := pick(c, "\x1b[2;37m")
	reset := pick(c, "\x1b[0m")

	fmt.Fprintln(w)
	for _, line := range art {
		fmt.Fprintln(w, blood+line+reset)
	}
	fmt.Fprintln(w, toxic+"           A R M A D A"+reset)
	fmt.Fprintln(w, bone+"        ░ "+subtitle+" ░"+reset)
	fmt.Fprintln(w)
}

// useColor reports whether w is an interactive terminal that should get ANSI
// color. NO_COLOR (https://no-color.org) disables it unconditionally.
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

func pick(on bool, code string) string {
	if on {
		return code
	}
	return ""
}
