package main

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
)

// The access code is 20 Crockford base32 characters (100 random bits). Both
// sides derive the room name and the encryption key from it, so the public
// brokers see neither the code nor the connection details.
const codeAlphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"
const codeLen = 20

func newCode() string {
	b := make([]byte, codeLen)
	rand.Read(b)
	for i := range b {
		b[i] = codeAlphabet[b[i]&31]
	}
	return string(b)
}

func normalizeCode(s string) string {
	var out strings.Builder
	for _, r := range strings.ToUpper(s) {
		switch r {
		case 'O':
			r = '0'
		case 'I', 'L':
			r = '1'
		}
		if strings.ContainsRune(codeAlphabet, r) {
			out.WriteRune(r)
		}
	}
	return out.String()
}

func prettyCode(c string) string {
	var parts []string
	for len(c) > 4 {
		parts = append(parts, c[:4])
		c = c[4:]
	}
	return strings.Join(append(parts, c), "-")
}

type secrets struct {
	room string
	aead cipher.AEAD
}

func deriveSecrets(code string) (*secrets, error) {
	room, err := hkdf.Key(sha256.New, []byte(code), []byte("pc-remote-v1"), "room", 16)
	if err != nil {
		return nil, err
	}
	key, err := hkdf.Key(sha256.New, []byte(code), []byte("pc-remote-v1"), "key", 32)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	return &secrets{hex.EncodeToString(room), aead}, err
}

func (s *secrets) seal(plain []byte, aad string) string {
	nonce := make([]byte, 12)
	rand.Read(nonce)
	return base64.StdEncoding.EncodeToString(s.aead.Seal(nonce, nonce, plain, []byte(aad)))
}

func (s *secrets) open(msg string, aad string) ([]byte, error) {
	raw, err := base64.StdEncoding.DecodeString(msg)
	if err != nil {
		return nil, err
	}
	if len(raw) < 12 {
		return nil, errors.New("message too short")
	}
	return s.aead.Open(nil, raw[:12], raw[12:], []byte(aad))
}
