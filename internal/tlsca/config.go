package tlsca

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// Standard file names inside a TLS material directory (see EnsureFiles).
const (
	FileCACert     = "ca.crt"
	FileCAKey      = "ca.key"
	FileServerCert = "server.crt"
	FileServerKey  = "server.key"
)

// Files names the PEM files a process loads its TLS identity from.
type Files struct {
	CACert     string // trust anchor: verifies the peer
	CAKey      string // server only: signs agent client certs at join
	ServerCert string
	ServerKey  string
	ClientCert string // agent only
	ClientKey  string // agent only
}

// MinVersion is the floor for every Armada TLS connection. TLS 1.2 keeps the
// `wget | sh` installers and older curl builds working; 1.3 is negotiated
// whenever the peer supports it (every Armada binary does).
const MinVersion = tls.VersionTLS12

// ServerTLS builds the control plane's TLS configuration.
//
// When clientCAPEM is supplied, client certificates are verified *if presented*
// rather than required outright: a device joining for the first time has no
// certificate yet, and the /manage installer routes are fetched by plain wget.
// Requiring a certificate on the authenticated agent routes is enforced a layer
// up, per-route, once the connection's peer chain is known.
func ServerTLS(certPEM, keyPEM, clientCAPEM []byte) (*tls.Config, error) {
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return nil, fmt.Errorf("server keypair: %w", err)
	}
	cfg := &tls.Config{
		Certificates: []tls.Certificate{pair},
		MinVersion:   MinVersion,
	}
	if len(clientCAPEM) > 0 {
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(clientCAPEM) {
			return nil, errors.New("tlsca: no certificates found in client CA PEM")
		}
		cfg.ClientCAs = pool
		cfg.ClientAuth = tls.VerifyClientCertIfGiven
	}
	return cfg, nil
}

// ClientTLS builds an agent/CLI TLS configuration: it trusts caPEM (or the host
// roots when caPEM is empty) and presents a client certificate when one is
// supplied.
//
// insecure disables verification entirely and exists only for local
// development; callers are expected to warn loudly when it is set.
func ClientTLS(caPEM, certPEM, keyPEM []byte, insecure bool) (*tls.Config, error) {
	cfg := &tls.Config{MinVersion: MinVersion}
	if insecure {
		cfg.InsecureSkipVerify = true
	}
	if len(caPEM) > 0 {
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(caPEM) {
			return nil, errors.New("tlsca: no certificates found in CA PEM")
		}
		cfg.RootCAs = pool
	}
	if len(certPEM) > 0 && len(keyPEM) > 0 {
		pair, err := tls.X509KeyPair(certPEM, keyPEM)
		if err != nil {
			return nil, fmt.Errorf("client keypair: %w", err)
		}
		cfg.Certificates = []tls.Certificate{pair}
	}
	return cfg, nil
}

// EnsureFiles makes dir a usable TLS material directory: it generates a CA and
// a server certificate for hosts if they are not already present, and leaves
// existing files untouched. It returns the resulting file paths.
//
// This is what lets an operator turn on encrypted transport with one setting
// instead of a certificate ceremony; `armada tls init` is the explicit,
// scriptable form of the same thing.
func EnsureFiles(dir string, hosts []string, caTTL, serverTTL time.Duration) (Files, error) {
	f := Files{
		CACert:     filepath.Join(dir, FileCACert),
		CAKey:      filepath.Join(dir, FileCAKey),
		ServerCert: filepath.Join(dir, FileServerCert),
		ServerKey:  filepath.Join(dir, FileServerKey),
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return f, fmt.Errorf("create TLS dir: %w", err)
	}

	// 1. CA — generated once; regenerating it would invalidate every agent.
	if !exists(f.CACert) || !exists(f.CAKey) {
		if exists(f.CACert) || exists(f.CAKey) {
			return f, fmt.Errorf("tlsca: %s and %s must both exist or both be absent", f.CACert, f.CAKey)
		}
		certPEM, keyPEM, err := GenerateCA("Armada CA", caTTL)
		if err != nil {
			return f, err
		}
		if err := writeFile(f.CACert, certPEM, 0o644); err != nil {
			return f, err
		}
		if err := writeFile(f.CAKey, keyPEM, 0o600); err != nil {
			return f, err
		}
	}

	// 2. Server certificate — issued from that CA for the given hosts.
	if !exists(f.ServerCert) || !exists(f.ServerKey) {
		ca, err := LoadCAFiles(f.CACert, f.CAKey)
		if err != nil {
			return f, err
		}
		if len(hosts) == 0 {
			hosts = []string{"localhost", "127.0.0.1"}
		}
		certPEM, keyPEM, err := ca.IssueServer(hosts, serverTTL)
		if err != nil {
			return f, err
		}
		if err := writeFile(f.ServerCert, certPEM, 0o644); err != nil {
			return f, err
		}
		if err := writeFile(f.ServerKey, keyPEM, 0o600); err != nil {
			return f, err
		}
	}
	return f, nil
}

// LoadCAFiles loads a CA from its certificate and key files.
func LoadCAFiles(certPath, keyPath string) (*CA, error) {
	certPEM, err := os.ReadFile(certPath)
	if err != nil {
		return nil, fmt.Errorf("read CA cert: %w", err)
	}
	keyPEM, err := os.ReadFile(keyPath)
	if err != nil {
		return nil, fmt.Errorf("read CA key: %w", err)
	}
	return LoadCA(certPEM, keyPEM)
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// writeFile writes PEM material, refusing to clobber an existing file so a
// half-populated directory can never silently rotate a live CA.
func writeFile(path string, data []byte, perm os.FileMode) error {
	if exists(path) {
		return fmt.Errorf("tlsca: refusing to overwrite existing %s", path)
	}
	if err := os.WriteFile(path, data, perm); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}
