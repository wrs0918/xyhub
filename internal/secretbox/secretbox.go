package secretbox

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"strings"
)

const (
	// Prefix identifies values encrypted by secretbox v1 (AES-256-GCM with HKDF-SHA256 key derivation).
	Prefix = "enc:v1:"

	// MinKeyLength is the minimum SECRET_KEY length required to derive an encryption key.
	MinKeyLength = 16

	hkdfSalt = "xyhub-secretbox-v1"
	hkdfInfo = "xyhub:secretbox:v1:aes-256-gcm"
)

var (
	// ErrMissingKey is returned when encryption or decryption requires a valid SECRET_KEY (>= 16 chars)
	// that has not been configured.
	ErrMissingKey = errors.New("secretbox: SECRET_KEY is missing or shorter than 16 characters")

	// ErrCiphertextCorrupt is returned when an enc:v1: value cannot be decoded or authenticated.
	ErrCiphertextCorrupt = errors.New("secretbox: ciphertext is corrupt or key mismatch")
)

// Box provides optional AES-256-GCM at-rest encryption and transparent decryption
// for sensitive database fields.
//
// When encryptEnabled is false, Seal is a no-op (plaintext passthrough) while Open
// still decrypts any existing enc:v1: values as long as a valid SECRET_KEY was provided.
type Box struct {
	aead           cipher.AEAD
	encryptEnabled bool
}

// New constructs a Box from SECRET_KEY and the ENCRYPT_SECRETS_AT_REST switch.
//
//   - If encryptAtRest is true and len(secretKey) < MinKeyLength, New returns a
//     disabled (plaintext-passthrough) Box along with ErrMissingKey so callers can
//     log an error and continue without enabling encryption.
//   - If encryptAtRest is false and len(secretKey) < MinKeyLength, New returns a
//     disabled Box and nil error.
//   - If len(secretKey) >= MinKeyLength, New derives a 32-byte AES-256 key via
//     HKDF-SHA256; decryption is always enabled, while encryption is enabled only
//     when encryptAtRest is true.
func New(secretKey string, encryptAtRest bool) (*Box, error) {
	if len(secretKey) < MinKeyLength {
		if encryptAtRest {
			return &Box{}, ErrMissingKey
		}
		return &Box{}, nil
	}

	derivedKey, err := hkdf.Key(sha256.New, []byte(secretKey), []byte(hkdfSalt), hkdfInfo, 32)
	if err != nil {
		return &Box{}, fmt.Errorf("secretbox: derive key: %w", err)
	}
	block, err := aes.NewCipher(derivedKey)
	if err != nil {
		return &Box{}, fmt.Errorf("secretbox: init aes cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return &Box{}, fmt.Errorf("secretbox: init gcm: %w", err)
	}
	return &Box{
		aead:           aead,
		encryptEnabled: encryptAtRest,
	}, nil
}

// IsEncrypted reports whether val carries the enc:v1: ciphertext prefix.
func IsEncrypted(val string) bool {
	return strings.HasPrefix(val, Prefix)
}

// CanDecrypt reports whether this Box holds a valid derived key capable of decrypting enc:v1: values.
func (b *Box) CanDecrypt() bool {
	return b != nil && b.aead != nil
}

// EncryptEnabled reports whether Seal will encrypt plaintext values.
func (b *Box) EncryptEnabled() bool {
	return b != nil && b.encryptEnabled && b.aead != nil
}

// Seal encrypts val into enc:v1:<base64(nonce|ciphertext)> when encryption is enabled.
// Empty strings remain empty, and values already prefixed with enc:v1: are returned
// unchanged (idempotent). When encryption is disabled, val is returned unchanged.
func (b *Box) Seal(val string) (string, error) {
	if val == "" || IsEncrypted(val) || !b.EncryptEnabled() {
		return val, nil
	}

	nonce := make([]byte, b.aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", fmt.Errorf("secretbox: generate nonce: %w", err)
	}
	sealed := b.aead.Seal(nonce, nonce, []byte(val), nil)
	return Prefix + base64.StdEncoding.EncodeToString(sealed), nil
}

// Open decrypts an enc:v1: value using the Box's key.
// Values without the enc:v1: prefix are returned unchanged for seamless compatibility
// with legacy plaintext rows.
func (b *Box) Open(val string) (string, error) {
	if !IsEncrypted(val) {
		return val, nil
	}
	if !b.CanDecrypt() {
		return "", ErrMissingKey
	}

	encoded := strings.TrimPrefix(val, Prefix)
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return "", fmt.Errorf("%w: invalid base64: %v", ErrCiphertextCorrupt, err)
	}
	nonceSize := b.aead.NonceSize()
	if len(raw) < nonceSize+b.aead.Overhead() {
		return "", fmt.Errorf("%w: payload too short", ErrCiphertextCorrupt)
	}

	nonce, ciphertext := raw[:nonceSize], raw[nonceSize:]
	plaintext, err := b.aead.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrCiphertextCorrupt, err)
	}
	return string(plaintext), nil
}
