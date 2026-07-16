package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/SbxTheDead/armada/internal/signing"
)

// runKeygen generates a module-signing keypair.
func runKeygen(_ context.Context, _ []string) error {
	pub, priv, err := signing.GenerateKey()
	if err != nil {
		return err
	}
	fmt.Println("Module signing keypair (Ed25519, base64):")
	fmt.Printf("\n  public  (give to agents):   %s\n", pub)
	fmt.Printf("  private (keep secret):      %s\n\n", priv)
	fmt.Println("Distribute the PUBLIC key to agents:")
	fmt.Printf("  ARMADA_MODULE_PUBKEYS=%s\n\n", pub)
	fmt.Println("Sign modules with the PRIVATE key:  armada module sign <path> --key <private>")
	return nil
}

// runModuleSign signs a module file (or every file in a directory tree),
// writing a detached <file>.sig next to each. The server serves .sig files and
// agents verify them before executing.
func runModuleSign(_ context.Context, args []string) error {
	// The path is the first token; flags follow it (Go's flag package stops at
	// the first positional).
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return fmt.Errorf("usage: armada module sign <file|dir> --key <private-key>")
	}
	target := args[0]

	fs := flag.NewFlagSet("module sign", flag.ContinueOnError)
	key := fs.String("key", os.Getenv("ARMADA_SIGNING_KEY"), "base64 private key (or ARMADA_SIGNING_KEY)")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if *key == "" {
		return fmt.Errorf("usage: armada module sign <file|dir> --key <private-key>")
	}

	var files []string
	info, err := os.Stat(target)
	if err != nil {
		return err
	}
	if info.IsDir() {
		err = filepath.WalkDir(target, func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() || filepath.Ext(p) == ".sig" {
				return err
			}
			files = append(files, p)
			return nil
		})
		if err != nil {
			return err
		}
	} else {
		files = []string{target}
	}

	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			return err
		}
		sig, err := signing.Sign(*key, data)
		if err != nil {
			return err
		}
		if err := os.WriteFile(f+".sig", []byte(sig), 0o644); err != nil {
			return err
		}
		fmt.Printf("signed %s -> %s.sig\n", f, f)
	}
	return nil
}

// runModule dispatches the `module` subcommands (currently: sign).
func runModule(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: armada module <sign>")
	}
	switch args[0] {
	case "sign":
		return runModuleSign(ctx, args[1:])
	default:
		return fmt.Errorf("unknown module subcommand %q", args[0])
	}
}
