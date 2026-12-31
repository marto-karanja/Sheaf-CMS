package shop

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"strings"
)

// Sealer encrypts provider credentials before they are stored, so a copy of
// the database alone does not give them away. The key lives outside the data
// directory (the SHEAF_SECRET_KEY environment variable).
type Sealer struct{ aead cipher.AEAD }

// NewSealer builds a Sealer from a 32-byte key given as 64 hex characters or
// base64. An empty key gives a nil Sealer, which refuses to store secrets.
func NewSealer(key string) (*Sealer, error) {
	key = strings.TrimSpace(key)
	if key == "" {
		return nil, nil
	}
	var raw []byte
	if b, err := hex.DecodeString(key); err == nil {
		raw = b
	} else if b, err := base64.StdEncoding.DecodeString(key); err == nil {
		raw = b
	}
	if len(raw) != 32 {
		return nil, fmt.Errorf("SHEAF_SECRET_KEY must be 32 bytes, as 64 hex characters or base64 (generate one with: openssl rand -hex 32)")
	}
	blk, err := aes.NewCipher(raw)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(blk)
	if err != nil {
		return nil, err
	}
	return &Sealer{aead: aead}, nil
}

const sealPrefix = "v1:"

// Seal encrypts text.
func (s *Sealer) Seal(plain string) (string, error) {
	nonce := make([]byte, s.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	return sealPrefix + base64.StdEncoding.EncodeToString(s.aead.Seal(nonce, nonce, []byte(plain), nil)), nil
}

// Open decrypts text made by Seal.
func (s *Sealer) Open(sealed string) (string, error) {
	if !strings.HasPrefix(sealed, sealPrefix) {
		return "", fmt.Errorf("shop: stored configuration is not sealed")
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(sealed, sealPrefix))
	if err != nil || len(raw) < s.aead.NonceSize() {
		return "", fmt.Errorf("shop: stored configuration is damaged")
	}
	n := s.aead.NonceSize()
	plain, err := s.aead.Open(nil, raw[:n], raw[n:], nil)
	if err != nil {
		return "", fmt.Errorf("shop: cannot decrypt the stored configuration (wrong SHEAF_SECRET_KEY?)")
	}
	return string(plain), nil
}
