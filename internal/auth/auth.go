// Package auth hashes passwords and mints session tokens using only the
// standard library (crypto/pbkdf2, Go 1.24+) — no external crypto dependency.
package auth

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"sync"
)

const (
	iterations = 210_000 // OWASP 2023 guidance for PBKDF2-HMAC-SHA256
	saltLen    = 16
	keyLen     = 32
)

// HashPassword returns an encoded PBKDF2 hash: pbkdf2$<iter>$<salt_b64>$<hash_b64>.
func HashPassword(password string) (string, error) {
	salt := make([]byte, saltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	dk, err := pbkdf2.Key(sha256.New, password, salt, iterations, keyLen)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("pbkdf2$%d$%s$%s", iterations,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(dk)), nil
}

// VerifyPassword reports whether password matches the encoded hash, in constant
// time with respect to the derived key.
// dummyHash is a valid encoded hash, computed once, so a login for a
// non-existent user spends the same PBKDF2 CPU as one for a real user.
var dummyHash = sync.OnceValue(func() string {
	h, _ := HashPassword("non-existent-user placeholder — never matches")
	return h
})

// TimingSafeVerify verifies password against hash when the user exists; when it
// does not, it still runs a full verification against a dummy hash and returns
// false, so response time does not reveal whether the username exists.
func TimingSafeVerify(hash string, exists bool, password string) bool {
	if !exists {
		VerifyPassword(dummyHash(), password)
		return false
	}
	return VerifyPassword(hash, password)
}

func VerifyPassword(encoded, password string) bool {
	parts := strings.Split(encoded, "$")
	if len(parts) != 4 || parts[0] != "pbkdf2" {
		return false
	}
	iter, err := strconv.Atoi(parts[1])
	if err != nil || iter <= 0 {
		return false
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[2])
	if err != nil {
		return false
	}
	want, err := base64.RawStdEncoding.DecodeString(parts[3])
	if err != nil {
		return false
	}
	got, err := pbkdf2.Key(sha256.New, password, salt, iter, len(want))
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(got, want) == 1
}

// NewSessionToken returns a 256-bit cryptographically-random hex token.
func NewSessionToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}
