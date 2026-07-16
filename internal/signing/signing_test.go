package signing_test

import (
	"testing"

	"github.com/SbxTheDead/armada/internal/signing"
)

func TestSignVerifyRoundTrip(t *testing.T) {
	pub, priv, err := signing.GenerateKey()
	if err != nil {
		t.Fatalf("keygen: %v", err)
	}
	data := []byte("module bytes")
	sig, err := signing.Sign(priv, data)
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	if !signing.Verify(pub, data, sig) {
		t.Fatal("valid signature failed to verify")
	}
}

func TestVerify_RejectsTamperedData(t *testing.T) {
	pub, priv, _ := signing.GenerateKey()
	sig, _ := signing.Sign(priv, []byte("original"))
	if signing.Verify(pub, []byte("tampered"), sig) {
		t.Fatal("signature verified over tampered data")
	}
}

func TestVerify_RejectsWrongKey(t *testing.T) {
	_, priv, _ := signing.GenerateKey()
	otherPub, _, _ := signing.GenerateKey()
	sig, _ := signing.Sign(priv, []byte("data"))
	if signing.Verify(otherPub, []byte("data"), sig) {
		t.Fatal("signature verified under the wrong public key")
	}
}

func TestVerifyAny(t *testing.T) {
	pub, priv, _ := signing.GenerateKey()
	other, _, _ := signing.GenerateKey()
	sig, _ := signing.Sign(priv, []byte("d"))
	if !signing.VerifyAny([]string{other, pub}, []byte("d"), sig) {
		t.Fatal("VerifyAny should accept a matching key in the set")
	}
	if signing.VerifyAny([]string{other}, []byte("d"), sig) {
		t.Fatal("VerifyAny should reject when no key matches")
	}
}
