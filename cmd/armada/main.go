// Command armada is the operator command-line client for the fleet-management
// control plane. Everything it does is a thin, transparent call to the same
// REST API documented in the README — it holds no state of its own beyond the
// connection settings it reads from flags, the environment, or ~/.armada.
//
// Configuration precedence (highest first):
//
//	--url / --token / --insecure flags
//	ARMADA_URL / ARMADA_TOKEN / ARMADA_INSECURE environment variables
//	~/.armada  (KEY=VALUE lines, e.g. ARMADA_URL=https://host  ARMADA_TOKEN=secret)
//
// The token is the operator bearer token the server checks against
// ARMADA_OPERATOR_TOKEN; every operator route requires it.
package main

import (
	"fmt"
	"os"
)

// version is overridden at build time via -ldflags "-X main.version=...".
var version = "dev"

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "armada: "+err.Error())
		os.Exit(1)
	}
}

func run(argv []string) error {
	// Pull global connection flags out of the argument list wherever they appear,
	// so both "armada --url X systems" and "armada systems --url X" work.
	opts, rest, err := parseGlobals(argv)
	if err != nil {
		return err
	}

	cmd := "help"
	if len(rest) > 0 {
		cmd, rest = rest[0], rest[1:]
	}

	switch cmd {
	case "help", "-h", "--help":
		usage(os.Stdout)
		return nil
	case "version", "-v", "--version":
		fmt.Println("armada " + version)
		return nil
	}

	cfg, err := resolveConfig(opts)
	if err != nil {
		return err
	}
	client, err := newClient(cfg)
	if err != nil {
		return err
	}

	h, ok := commands[cmd]
	if !ok {
		return fmt.Errorf("unknown command %q; run 'armada help'", cmd)
	}
	return h(client, cfg, rest)
}
