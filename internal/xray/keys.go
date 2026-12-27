package xray

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"fmt"
)

// newRealityKeys returns an X25519 key pair in the encoding Xray expects
// (unpadded URL-safe base64, as printed by `xray x25519`).
func newRealityKeys() (private, public string, err error) {
	key, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return "", "", fmt.Errorf("generate Reality keys: %w", err)
	}
	enc := base64.RawURLEncoding
	return enc.EncodeToString(key.Bytes()), enc.EncodeToString(key.PublicKey().Bytes()), nil
}

func randomHex(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("random: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

// fillSecrets generates the values the administrator does not type in.
// Existing values are kept, so saving settings never breaks issued links.
func (s *Settings) fillSecrets() error {
	var err error
	if s.PrivateKey == "" || s.PublicKey == "" {
		if s.PrivateKey, s.PublicKey, err = newRealityKeys(); err != nil {
			return err
		}
	}
	if s.ShortID == "" {
		if s.ShortID, err = randomHex(8); err != nil {
			return err
		}
	}
	if s.XHTTPPath == "" {
		if s.XHTTPPath, err = randomHex(8); err != nil {
			return err
		}
	}
	return nil
}
