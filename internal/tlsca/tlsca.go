// Package tlsca is Armada's minimal X.509 certificate authority. It backs the
// encrypted transport: the control plane holds a CA, serves TLS with a
// CA-issued server certificate, and issues each agent a client certificate at
// join so agents authenticate with mutual TLS (mTLS) rather than a bearer token
// alone.
//
// Why an internal CA rather than a hand-rolled encrypted protocol: TLS is the
// audited, standard-library answer to channel confidentiality, integrity, and
// peer authentication. A custom binary framing (see internal/wire) is a wire
// *format* choice and carries no security properties on its own; running that
// framing over TLS is what makes it secure. Nothing here implements crypto — it
// only mints the identities crypto/tls consumes.
//
// Keys are ECDSA P-256; everything is PEM in and PEM out so certificates travel
// as ordinary config files, env vars, or JSON fields.
package tlsca

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"time"
)

// Default lifetimes. The CA outlives the fleet; leaf certs are short enough to
// limit exposure but long enough that an offline device is not locked out.
const (
	DefaultCATTL     = 10 * 365 * 24 * time.Hour
	DefaultServerTTL = 2 * 365 * 24 * time.Hour
	DefaultClientTTL = 365 * 24 * time.Hour
)

// PEM block types.
const (
	blockCert = "CERTIFICATE"
	blockKey  = "PRIVATE KEY"
	blockCSR  = "CERTIFICATE REQUEST"
)

// CA is a loaded certificate authority able to issue leaf certificates.
type CA struct {
	cert *x509.Certificate
	key  crypto.Signer
}

// serial returns a random 128-bit certificate serial number.
func serial() (*big.Int, error) {
	n, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return nil, fmt.Errorf("serial: %w", err)
	}
	return n, nil
}

// newKey generates a P-256 key and returns it with its PKCS#8 PEM encoding.
func newKey() (*ecdsa.PrivateKey, []byte, error) {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, fmt.Errorf("generate key: %w", err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		return nil, nil, fmt.Errorf("marshal key: %w", err)
	}
	return k, pem.EncodeToMemory(&pem.Block{Type: blockKey, Bytes: der}), nil
}

// GenerateCA creates a self-signed CA certificate and its private key, both PEM.
// The key never leaves the control plane; the certificate is the trust anchor
// distributed to agents.
func GenerateCA(commonName string, ttl time.Duration) (certPEM, keyPEM []byte, err error) {
	if commonName == "" {
		commonName = "Armada CA"
	}
	if ttl <= 0 {
		ttl = DefaultCATTL
	}
	key, keyPEM, err := newKey()
	if err != nil {
		return nil, nil, err
	}
	sn, err := serial()
	if err != nil {
		return nil, nil, err
	}
	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber:          sn,
		Subject:               pkix.Name{CommonName: commonName, Organization: []string{"Armada"}},
		NotBefore:             now.Add(-5 * time.Minute), // tolerate mild clock skew
		NotAfter:              now.Add(ttl),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLenZero:        true, // issues leaves only; no sub-CAs
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, key.Public(), key)
	if err != nil {
		return nil, nil, fmt.Errorf("create CA cert: %w", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: blockCert, Bytes: der}), keyPEM, nil
}

// LoadCA parses a CA certificate and key pair.
func LoadCA(certPEM, keyPEM []byte) (*CA, error) {
	cert, err := ParseCert(certPEM)
	if err != nil {
		return nil, err
	}
	if !cert.IsCA {
		return nil, errors.New("tlsca: certificate is not a CA")
	}
	blk, _ := pem.Decode(keyPEM)
	if blk == nil {
		return nil, errors.New("tlsca: no PEM block in CA key")
	}
	k, err := x509.ParsePKCS8PrivateKey(blk.Bytes)
	if err != nil {
		// Tolerate SEC1 ("EC PRIVATE KEY") keys from external tooling.
		ec, ecErr := x509.ParseECPrivateKey(blk.Bytes)
		if ecErr != nil {
			return nil, fmt.Errorf("parse CA key: %w", err)
		}
		k = ec
	}
	signer, ok := k.(crypto.Signer)
	if !ok {
		return nil, errors.New("tlsca: CA key is not a signer")
	}
	return &CA{cert: cert, key: signer}, nil
}

// CertPEM returns the CA's own certificate, PEM-encoded — the trust anchor to
// hand to agents.
func (ca *CA) CertPEM() []byte {
	return pem.EncodeToMemory(&pem.Block{Type: blockCert, Bytes: ca.cert.Raw})
}

// ParseCert decodes a single PEM certificate.
func ParseCert(certPEM []byte) (*x509.Certificate, error) {
	blk, _ := pem.Decode(certPEM)
	if blk == nil || blk.Type != blockCert {
		return nil, errors.New("tlsca: no CERTIFICATE PEM block")
	}
	cert, err := x509.ParseCertificate(blk.Bytes)
	if err != nil {
		return nil, fmt.Errorf("parse certificate: %w", err)
	}
	return cert, nil
}

// issue mints a leaf certificate for pub against the CA.
func (ca *CA) issue(tmpl *x509.Certificate, pub crypto.PublicKey) ([]byte, error) {
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, pub, ca.key)
	if err != nil {
		return nil, fmt.Errorf("issue certificate: %w", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: blockCert, Bytes: der}), nil
}

// leafTemplate builds a leaf certificate template with a fresh serial.
func leafTemplate(cn string, org []string, ttl time.Duration, eku x509.ExtKeyUsage) (*x509.Certificate, error) {
	sn, err := serial()
	if err != nil {
		return nil, err
	}
	now := time.Now()
	return &x509.Certificate{
		SerialNumber:          sn,
		Subject:               pkix.Name{CommonName: cn, Organization: org},
		NotBefore:             now.Add(-5 * time.Minute),
		NotAfter:              now.Add(ttl),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{eku},
		BasicConstraintsValid: true,
	}, nil
}

// IssueServer issues a server certificate valid for the given hosts (DNS names
// and/or IP addresses).
func (ca *CA) IssueServer(hosts []string, ttl time.Duration) (certPEM, keyPEM []byte, err error) {
	if len(hosts) == 0 {
		return nil, nil, errors.New("tlsca: at least one host is required")
	}
	if ttl <= 0 {
		ttl = DefaultServerTTL
	}
	key, keyPEM, err := newKey()
	if err != nil {
		return nil, nil, err
	}
	tmpl, err := leafTemplate(hosts[0], []string{"Armada"}, ttl, x509.ExtKeyUsageServerAuth)
	if err != nil {
		return nil, nil, err
	}
	for _, h := range hosts {
		if ip := net.ParseIP(h); ip != nil {
			tmpl.IPAddresses = append(tmpl.IPAddresses, ip)
		} else {
			tmpl.DNSNames = append(tmpl.DNSNames, h)
		}
	}
	certPEM, err = ca.issue(tmpl, key.Public())
	if err != nil {
		return nil, nil, err
	}
	return certPEM, keyPEM, nil
}

// IssueClient issues a client certificate with the given common name. The CN
// carries the agent's system ID, so the server can derive an authenticated
// identity straight from the presented certificate. org is free-form and is not
// used for authorization.
func (ca *CA) IssueClient(commonName string, org []string, ttl time.Duration) (certPEM, keyPEM []byte, err error) {
	if commonName == "" {
		return nil, nil, errors.New("tlsca: common name is required")
	}
	if ttl <= 0 {
		ttl = DefaultClientTTL
	}
	key, keyPEM, err := newKey()
	if err != nil {
		return nil, nil, err
	}
	tmpl, err := leafTemplate(commonName, org, ttl, x509.ExtKeyUsageClientAuth)
	if err != nil {
		return nil, nil, err
	}
	certPEM, err = ca.issue(tmpl, key.Public())
	if err != nil {
		return nil, nil, err
	}
	return certPEM, keyPEM, nil
}

// NewCSR generates a private key and a certificate signing request for it. The
// agent calls this at join: the private key never leaves the device, and only
// the CSR is sent to the control plane to be signed.
func NewCSR(commonName string) (csrPEM, keyPEM []byte, err error) {
	key, keyPEM, err := newKey()
	if err != nil {
		return nil, nil, err
	}
	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{
		Subject: pkix.Name{CommonName: commonName},
	}, key)
	if err != nil {
		return nil, nil, fmt.Errorf("create CSR: %w", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: blockCSR, Bytes: der}), keyPEM, nil
}

// SignClientCSR signs a CSR's public key as a client certificate, binding the
// subject to the commonName and org the *server* chooses.
//
// The CSR's own subject is deliberately ignored: a joining device must not be
// able to name itself into another system's identity. Only the public key is
// taken from the request; the control plane supplies the name.
func (ca *CA) SignClientCSR(csrPEM []byte, commonName string, org []string, ttl time.Duration) (certPEM []byte, err error) {
	if commonName == "" {
		return nil, errors.New("tlsca: common name is required")
	}
	if ttl <= 0 {
		ttl = DefaultClientTTL
	}
	blk, _ := pem.Decode(csrPEM)
	if blk == nil || blk.Type != blockCSR {
		return nil, errors.New("tlsca: no CERTIFICATE REQUEST PEM block")
	}
	csr, err := x509.ParseCertificateRequest(blk.Bytes)
	if err != nil {
		return nil, fmt.Errorf("parse CSR: %w", err)
	}
	// Prove the requester holds the private key for the public key it submitted.
	if err := csr.CheckSignature(); err != nil {
		return nil, fmt.Errorf("CSR signature: %w", err)
	}
	tmpl, err := leafTemplate(commonName, org, ttl, x509.ExtKeyUsageClientAuth)
	if err != nil {
		return nil, err
	}
	return ca.issue(tmpl, csr.PublicKey)
}
