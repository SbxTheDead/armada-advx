// Package banner prints the Armada startup banner for the operator-facing
// binaries. It is intentionally plain and honest: a wordmark and a subtitle,
// nothing that hides, menaces, or pretends to be something it is not.
//
// On an interactive terminal it prints a small colored wordmark. When output is
// not a terminal (piped to a file, a systemd journal, NO_COLOR), it degrades to
// a single plain line with no escape codes — so logs stay clean.
package banner

import (
	"fmt"
	"os"
)

const (
	cReset = "\x1b[0m"
	cInk   = "\x1b[1;38;5;39m"  // wordmark (calm blue)
	cMuted = "\x1b[38;5;244m"   // subtitle
)

// wordmark is a plain, readable ASCII logotype — no skull, no theatrics.
var wordmark = []string{
	"  __ _ _ __ _ __ ___   __ _  __| | __ _",
	" / _` | '__| '_ ` _ \\ / _` |/ _` |/ _` |",
	"| (_| | |  | | | | | | (_| | (_| | (_| |",
	" \\__,_|_|  |_| |_| |_|\\__,_|\\__,_|\\__,_|",
}

// Show prints the banner to w, tagged with subtitle (e.g. "personal daemon").
func Show(w *os.File, subtitle string) {
	if !useColor(w) {
		fmt.Fprintf(w, "armada :: %s\n", subtitle) // clean, escape-free for logs
		return
	}
	fmt.Fprintln(w)
	for _, line := range wordmark {
		fmt.Fprintln(w, "  "+cInk+line+cReset)
	}
	fmt.Fprintln(w, "  "+cMuted+"a machine that is yours — "+subtitle+cReset)
	fmt.Fprintln(w)
}

// useColor reports whether w is an interactive terminal that should get ANSI
// color. NO_COLOR (https://no-color.org) disables it.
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
