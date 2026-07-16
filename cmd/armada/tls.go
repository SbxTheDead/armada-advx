package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/SbxTheDead/armada/internal/tlsca"
)

// runTLS dispatches the `tls` subcommands.
func runTLS(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: armada tls <init|issue-client>")
	}
	switch args[0] {
	case "init":
		return runTLSInit(ctx, args[1:])
	case "issue-client":
		return runTLSIssueClient(ctx, args[1:])
	default:
		return fmt.Errorf("unknown tls subcommand %q", args[0])
	}
}

// runTLSInit provisions a CA and a server certificate for the control plane.
// It is the explicit, scriptable form of what ARMADA_TLS_DIR does on first boot.
func runTLSInit(_ context.Context, args []string) error {
	fs := flag.NewFlagSet("tls init", flag.ContinueOnError)
	dir := fs.String("dir", "tls", "directory to write TLS material into")
	hosts := fs.String("host", "", "comma-separated DNS names/IPs the server is reached at (e.g. armada.example.com,10.0.0.5)")
	caTTL := fs.Duration("ca-ttl", tlsca.DefaultCATTL, "CA certificate lifetime")
	certTTL := fs.Duration("cert-ttl", tlsca.DefaultServerTTL, "server certificate lifetime")
	if err := fs.Parse(args); err != nil {
		return err
	}

	hostList := splitCSV(*hosts)
	if len(hostList) == 0 {
		return fmt.Errorf("--host is required: list every DNS name or IP agents will use to reach the control plane\n" +
			"  e.g. armada tls init --host armada.example.com,10.0.0.5")
	}

	files, err := tlsca.EnsureFiles(*dir, hostList, *caTTL, *certTTL)
	if err != nil {
		return err
	}

	fmt.Printf("TLS material in %s:\n", *dir)
	fmt.Printf("  %-14s CA certificate — the trust anchor agents verify the control plane with\n", filepath.Base(files.CACert))
	fmt.Printf("  %-14s CA private key — KEEP SECRET; it signs every agent's certificate\n", filepath.Base(files.CAKey))
	fmt.Printf("  %-14s server certificate for %s\n", filepath.Base(files.ServerCert), strings.Join(hostList, ", "))
	fmt.Printf("  %-14s server private key — KEEP SECRET\n\n", filepath.Base(files.ServerKey))
	fmt.Println("Run the control plane with it:")
	fmt.Printf("  ARMADA_TLS_DIR=%s ARMADA_TLS_REQUIRE_CLIENT_CERT=true armada-server\n\n", *dir)
	fmt.Println("Agents receive the CA and their own client certificate automatically at join.")
	return nil
}

// runTLSIssueClient issues a client certificate out of band. Agents normally get
// one automatically at join; this covers relays, tests, and any client that
// needs a certificate without going through enrollment.
func runTLSIssueClient(_ context.Context, args []string) error {
	fs := flag.NewFlagSet("tls issue-client", flag.ContinueOnError)
	dir := fs.String("dir", "tls", "directory holding the CA (ca.crt/ca.key)")
	cn := fs.String("cn", "", "certificate common name — must equal the system ID the control plane knows")
	org := fs.String("tenant", "", "tenant ID to record as the certificate's organization")
	out := fs.String("out", ".", "directory to write <cn>.crt and <cn>.key into")
	ttl := fs.Duration("ttl", tlsca.DefaultClientTTL, "certificate lifetime")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *cn == "" {
		return fmt.Errorf("--cn is required (the system ID this certificate authenticates)")
	}

	ca, err := tlsca.LoadCAFiles(filepath.Join(*dir, tlsca.FileCACert), filepath.Join(*dir, tlsca.FileCAKey))
	if err != nil {
		return fmt.Errorf("%w\n(run 'armada tls init --host ...' first, or point --dir at the CA)", err)
	}
	var orgs []string
	if *org != "" {
		orgs = []string{*org}
	}
	certPEM, keyPEM, err := ca.IssueClient(*cn, orgs, *ttl)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(*out, 0o700); err != nil {
		return err
	}
	certPath := filepath.Join(*out, *cn+".crt")
	keyPath := filepath.Join(*out, *cn+".key")
	if err := os.WriteFile(certPath, certPEM, 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(keyPath, keyPEM, 0o600); err != nil {
		return err
	}

	fmt.Printf("issued client certificate for %q (valid %s)\n", *cn, ttl.String())
	fmt.Printf("  %s\n  %s\n\n", certPath, keyPath)
	fmt.Println("Use it:")
	fmt.Printf("  ARMADA_TLS_CA_CERT=%s \\\n", filepath.Join(*dir, tlsca.FileCACert))
	fmt.Printf("  ARMADA_TLS_CLIENT_CERT=%s \\\n", certPath)
	fmt.Printf("  ARMADA_TLS_CLIENT_KEY=%s armada-agent\n", keyPath)
	return nil
}

// splitCSV splits a comma-separated flag value, trimming spaces and dropping
// empties.
func splitCSV(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if v := strings.TrimSpace(p); v != "" {
			out = append(out, v)
		}
	}
	return out
}
