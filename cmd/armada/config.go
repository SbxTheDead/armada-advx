package main

import (
	"crypto/tls"
	"flag"
	"fmt"
	"os"
	"strconv"

	"github.com/SbxTheDead/armada/internal/opclient"
	"github.com/SbxTheDead/armada/internal/tlsca"
)

// stringSlice is a repeatable string flag, e.g. --tag a --tag b.
type stringSlice []string

func (s *stringSlice) String() string { return fmt.Sprint([]string(*s)) }
func (s *stringSlice) Set(v string) error {
	*s = append(*s, v)
	return nil
}

// registerGlobals adds the shared --server/--token/--tenant flags to a flag set
// and returns a resolver that builds the client config once flags are parsed.
// Flag values take precedence over environment variables.
func registerGlobals(fs *flag.FlagSet) func() (opclient.Config, error) {
	server := fs.String("server", os.Getenv("ARMADA_SERVER_URL"), "control-plane base URL")
	token := fs.String("token", os.Getenv("ARMADA_OPERATOR_TOKEN"), "operator bearer token")
	tenant := fs.String("tenant", os.Getenv("ARMADA_TENANT_ID"), "tenant id")
	caCert := fs.String("ca-cert", os.Getenv("ARMADA_TLS_CA_CERT"), "CA certificate PEM verifying the control plane (TLS)")
	clientCert := fs.String("client-cert", os.Getenv("ARMADA_TLS_CLIENT_CERT"), "operator client certificate PEM (mTLS)")
	clientKey := fs.String("client-key", os.Getenv("ARMADA_TLS_CLIENT_KEY"), "operator client key PEM (mTLS)")
	insecure := fs.Bool("insecure", envBool("ARMADA_TLS_INSECURE"), "skip control-plane certificate verification (development only)")

	return func() (opclient.Config, error) {
		cfg := opclient.Config{
			BaseURL:  *server,
			Token:    *token,
			TenantID: *tenant,
		}
		if cfg.BaseURL == "" {
			cfg.BaseURL = "http://localhost:8080"
		}
		if cfg.TenantID == "" {
			return opclient.Config{}, fmt.Errorf("tenant is required (set ARMADA_TENANT_ID or --tenant)")
		}
		tlsCfg, err := buildTLS(*caCert, *clientCert, *clientKey, *insecure)
		if err != nil {
			return opclient.Config{}, err
		}
		cfg.TLS = tlsCfg
		return cfg, nil
	}
}

// buildTLS assembles the CLI's TLS configuration from the trust material the
// operator pointed us at. Returns nil when nothing is configured, leaving
// verification to the host's root store (or plain HTTP for an http:// URL).
func buildTLS(caCertPath, clientCertPath, clientKeyPath string, insecure bool) (*tls.Config, error) {
	caPEM, err := readFileIfSet(caCertPath)
	if err != nil {
		return nil, fmt.Errorf("read --ca-cert: %w", err)
	}
	certPEM, err := readFileIfSet(clientCertPath)
	if err != nil {
		return nil, fmt.Errorf("read --client-cert: %w", err)
	}
	keyPEM, err := readFileIfSet(clientKeyPath)
	if err != nil {
		return nil, fmt.Errorf("read --client-key: %w", err)
	}
	if len(caPEM) == 0 && len(certPEM) == 0 && !insecure {
		return nil, nil
	}
	if insecure {
		fmt.Fprintln(os.Stderr, "armada: warning: --insecure skips control-plane verification (development only)")
	}
	return tlsca.ClientTLS(caPEM, certPEM, keyPEM, insecure)
}

func readFileIfSet(path string) ([]byte, error) {
	if path == "" {
		return nil, nil
	}
	return os.ReadFile(path)
}

func envBool(key string) bool {
	b, _ := strconv.ParseBool(os.Getenv(key))
	return b
}
