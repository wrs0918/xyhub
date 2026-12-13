package secretbox

import (
	"errors"
	"strings"
	"testing"
)

const testSecretKey = "0123456789abcdef-super-secret-key"

func TestSealOpenRoundTrip(t *testing.T) {
	box, err := New(testSecretKey, true)
	if err != nil {
		t.Fatalf("New() unexpected error: %v", err)
	}
	if !box.EncryptEnabled() || !box.CanDecrypt() {
		t.Fatalf("expected EncryptEnabled=true and CanDecrypt=true")
	}

	plain := "cookie2=abc123; _m_h5_tk=xyz_999; unb=123456"
	sealed1, err := box.Seal(plain)
	if err != nil {
		t.Fatalf("Seal() error: %v", err)
	}
	if !IsEncrypted(sealed1) {
		t.Fatalf("expected enc:v1: prefix, got %q", sealed1)
	}
	if strings.Contains(sealed1, plain) {
		t.Fatalf("ciphertext should not contain plaintext")
	}

	// Random nonce produces distinct ciphertexts for the same plaintext.
	sealed2, err := box.Seal(plain)
	if err != nil {
		t.Fatalf("second Seal() error: %v", err)
	}
	if sealed1 == sealed2 {
		t.Fatalf("expected distinct ciphertexts due to random nonce")
	}

	// Open decrypts both back to original plaintext.
	for i, ct := range []string{sealed1, sealed2} {
		got, err := box.Open(ct)
		if err != nil {
			t.Fatalf("Open(%d) error: %v", i, err)
		}
		if got != plain {
			t.Fatalf("Open(%d) = %q, want %q", i, got, plain)
		}
	}
}

func TestSealEmptyAndIdempotent(t *testing.T) {
	box, err := New(testSecretKey, true)
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}

	if got, err := box.Seal(""); err != nil || got != "" {
		t.Fatalf("Seal(\"\") = (%q, %v), want (\"\", nil)", got, err)
	}

	sealed, err := box.Seal("sk-live-secret")
	if err != nil {
		t.Fatalf("Seal() error: %v", err)
	}
	// Sealing an already-sealed value must be a no-op (no double encryption).
	reSealed, err := box.Seal(sealed)
	if err != nil {
		t.Fatalf("re-Seal() error: %v", err)
	}
	if reSealed != sealed {
		t.Fatalf("Seal() was not idempotent: got %q, want %q", reSealed, sealed)
	}
}

func TestDisabledEncryptStillDecryptsAndPassesPlaintextThrough(t *testing.T) {
	encBox, err := New(testSecretKey, true)
	if err != nil {
		t.Fatalf("New(true) error: %v", err)
	}
	ct, err := encBox.Seal("my-secret-value")
	if err != nil {
		t.Fatalf("Seal() error: %v", err)
	}

	// Read-only decrypt box (ENCRYPT_SECRETS_AT_REST=false, valid SECRET_KEY).
	decBox, err := New(testSecretKey, false)
	if err != nil {
		t.Fatalf("New(false) error: %v", err)
	}
	if decBox.EncryptEnabled() {
		t.Fatalf("expected EncryptEnabled=false")
	}
	if !decBox.CanDecrypt() {
		t.Fatalf("expected CanDecrypt=true")
	}

	// Writes stay plaintext.
	if got, err := decBox.Seal("plain-token"); err != nil || got != "plain-token" {
		t.Fatalf("Seal() with encrypt disabled = (%q, %v), want (\"plain-token\", nil)", got, err)
	}
	// Legacy plaintext passes through Open unchanged.
	if got, err := decBox.Open("legacy-plain"); err != nil || got != "legacy-plain" {
		t.Fatalf("Open(legacy) = (%q, %v), want (\"legacy-plain\", nil)", got, err)
	}
	// Existing ciphertext still decrypts.
	if got, err := decBox.Open(ct); err != nil || got != "my-secret-value" {
		t.Fatalf("Open(ct) = (%q, %v), want (\"my-secret-value\", nil)", got, err)
	}
}

func TestMissingOrShortKey(t *testing.T) {
	// Missing key with encryptAtRest=true returns ErrMissingKey and disabled box.
	box, err := New("short-key", true)
	if !errors.Is(err, ErrMissingKey) {
		t.Fatalf("New(short, true) err = %v, want ErrMissingKey", err)
	}
	if box.EncryptEnabled() || box.CanDecrypt() {
		t.Fatalf("expected disabled box on short key")
	}
	if got, sErr := box.Seal("plain"); sErr != nil || got != "plain" {
		t.Fatalf("disabled box Seal() = (%q, %v), want (\"plain\", nil)", got, sErr)
	}

	// Missing key with encryptAtRest=false returns nil error and disabled box.
	box2, err := New("", false)
	if err != nil {
		t.Fatalf("New(\"\", false) unexpected err: %v", err)
	}
	if got, oErr := box2.Open("legacy-plain"); oErr != nil || got != "legacy-plain" {
		t.Fatalf("Open(legacy) on disabled box = (%q, %v)", got, oErr)
	}
	if _, oErr := box2.Open(Prefix + "AAAA"); !errors.Is(oErr, ErrMissingKey) {
		t.Fatalf("Open(enc) without key err = %v, want ErrMissingKey", oErr)
	}
}

func TestCorruptOrWrongKeyReturnsError(t *testing.T) {
	box1, _ := New("key-one-0123456789abcdef", true)
	box2, _ := New("key-two-0123456789abcdef", false)

	ct, err := box1.Seal("top-secret")
	if err != nil {
		t.Fatalf("Seal() error: %v", err)
	}

	if _, err := box2.Open(ct); !errors.Is(err, ErrCiphertextCorrupt) {
		t.Fatalf("Open with wrong key err = %v, want ErrCiphertextCorrupt", err)
	}
	if _, err := box1.Open(Prefix + "!!!not-base64!!!"); !errors.Is(err, ErrCiphertextCorrupt) {
		t.Fatalf("Open invalid base64 err = %v, want ErrCiphertextCorrupt", err)
	}
	if _, err := box1.Open(Prefix + "AA=="); !errors.Is(err, ErrCiphertextCorrupt) {
		t.Fatalf("Open short payload err = %v, want ErrCiphertextCorrupt", err)
	}
}
