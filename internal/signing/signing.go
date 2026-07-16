// Package signing provides Ed25519 detached signatures for modules. The operator
// signs each module artifact with a private key; agents verify the signature
// against a trusted public key before executing. This means a compromised
// control plane or relay — or a tampered module in transit — cannot push
// arbitrary code to the fleet: an agent runs only what a holder of the private
// key signed.
//
// Keys and signatures are standard-base64 strings for easy config/transport.
package signing

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
)

// GenerateKey returns a new (publicKey, privateKey) pair, base64-encoded.
func GenerateKey() (pub, priv string, err error) {
	pk, sk, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", "", fmt.Errorf("generate key: %w", err)
	}
	return base64.StdEncoding.EncodeToString(pk), base64.StdEncoding.EncodeToString(sk), nil
}

// Sign produces a detached signature over data with the base64 private key.
func Sign(privB64 string, data []byte) (string, error) {
	sk, err := base64.StdEncoding.DecodeString(privB64)
	if err != nil {
		return "", fmt.Errorf("decode private key: %w", err)
	}
	if len(sk) != ed25519.PrivateKeySize {
		return "", errors.New("invalid private key length")
	}
	sig := ed25519.Sign(ed25519.PrivateKey(sk), data)
	return base64.StdEncoding.EncodeToString(sig), nil
}

// Verify reports whether sig is a valid signature over data for the base64
// public key. It never errors — a malformed key or signature is simply invalid.
func Verify(pubB64 string, data []byte, sigB64 string) bool {
	pk, err := base64.StdEncoding.DecodeString(pubB64)
	if err != nil || len(pk) != ed25519.PublicKeySize {
		return false
	}
	sig, err := base64.StdEncoding.DecodeString(sigB64)
	if err != nil {
		return false
	}
	return ed25519.Verify(ed25519.PublicKey(pk), data, sig)
}

// VerifyAny reports whether sig verifies against any of the trusted public keys.
func VerifyAny(pubKeys []string, data []byte, sigB64 string) bool {
	for _, pk := range pubKeys {
		if pk != "" && Verify(pk, data, sigB64) {
			return true
		}
	}
	return false
}
