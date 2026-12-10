// Package auth implements credentials and request-level protections of the
// dashboard: password hashing (argon2id), session and API key secrets,
// login/request rate limiting, trusted-proxy aware client IPs and the CSRF
// (header + Origin) check. Authorization decisions live in package authz.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"math/big"
	"strings"

	"golang.org/x/crypto/argon2"

	"github.com/finn-freitag/modelbox/internal/pki"
)

// Password policy.
const (
	MinPasswordLen = 12
	MaxPasswordLen = 1024
)

// argon2id parameters (OWASP 2023 minimum class: m=19 MiB, t=2, p=1).
const (
	argonTime    = 2
	argonMemory  = 19 * 1024
	argonThreads = 1
	argonKeyLen  = 32
	argonSaltLen = 16
)

// hashSem bounds concurrent password hashing (memory-hard; protects the
// low-RAM host against login floods that pass the rate limiter).
var hashSem = make(chan struct{}, 4)

// ValidatePassword checks the password policy.
func ValidatePassword(pw string) error {
	if len(pw) < MinPasswordLen {
		return fmt.Errorf("password must be at least %d characters", MinPasswordLen)
	}
	if len(pw) > MaxPasswordLen {
		return fmt.Errorf("password must be at most %d characters", MaxPasswordLen)
	}
	return nil
}

// HashPassword returns a PHC-formatted argon2id hash.
func HashPassword(ctx context.Context, pw string) (string, error) {
	salt := make([]byte, argonSaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	if err := acquire(ctx); err != nil {
		return "", err
	}
	defer func() { <-hashSem }()
	key := argon2.IDKey([]byte(pw), salt, argonTime, argonMemory, argonThreads, argonKeyLen)
	b64 := base64.RawStdEncoding
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s", argon2.Version, argonMemory, argonTime, argonThreads,
		b64.EncodeToString(salt), b64.EncodeToString(key)), nil
}

// dummyHash is compared against when the user does not exist, so that login
// timing does not reveal valid e-mail addresses.
var dummyHash = func() string {
	h, err := HashPassword(context.Background(), "modelbox-dummy-password")
	if err != nil {
		panic(err)
	}
	return h
}()

// CheckPassword verifies pw against an argon2id PHC hash in constant time.
// An empty hash compares against a dummy hash and returns false.
func CheckPassword(ctx context.Context, hash, pw string) bool {
	real := hash != ""
	if !real {
		hash = dummyHash
	}
	parts := strings.Split(hash, "$")
	if len(parts) != 6 || parts[1] != "argon2id" {
		return false
	}
	var m, t uint32
	var p uint8
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &m, &t, &p); err != nil || m == 0 || m > 256*1024 || t == 0 || t > 10 || p == 0 {
		return false
	}
	b64 := base64.RawStdEncoding
	salt, err1 := b64.DecodeString(parts[4])
	want, err2 := b64.DecodeString(parts[5])
	if err1 != nil || err2 != nil || len(want) == 0 {
		return false
	}
	if err := acquire(ctx); err != nil {
		return false
	}
	defer func() { <-hashSem }()
	got := argon2.IDKey([]byte(pw), salt, t, m, p, uint32(len(want)))
	return subtle.ConstantTimeCompare(got, want) == 1 && real
}

func acquire(ctx context.Context) error {
	select {
	case hashSem <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// NewSessionToken returns a 256-bit random session token and its hash.
func NewSessionToken() (token, hash string, err error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", "", err
	}
	token = base64.RawURLEncoding.EncodeToString(b)
	return token, pki.TokenHash(token), nil
}

// API key format: "mbx_" + 43 base62 characters (≥ 256 bits).
const (
	APIKeyPrefix   = "mbx_"
	apiKeyBodyLen  = 43
	apiKeyShowLen  = 8
	base62Alphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
)

// NewAPIKey returns a fresh API key, its display prefix and its hash.
func NewAPIKey() (key, prefix, hash string, err error) {
	var sb strings.Builder
	sb.WriteString(APIKeyPrefix)
	max := big.NewInt(62)
	for i := 0; i < apiKeyBodyLen; i++ {
		n, err := rand.Int(rand.Reader, max)
		if err != nil {
			return "", "", "", err
		}
		sb.WriteByte(base62Alphabet[n.Int64()])
	}
	key = sb.String()
	return key, key[:len(APIKeyPrefix)+apiKeyShowLen], pki.TokenHash(key), nil
}

// ErrMalformedKey is returned for strings that cannot be API keys.
var ErrMalformedKey = errors.New("malformed API key")

// ParseAPIKey checks the syntax of an API key and returns its hash.
func ParseAPIKey(s string) (string, error) {
	if len(s) != len(APIKeyPrefix)+apiKeyBodyLen || !strings.HasPrefix(s, APIKeyPrefix) {
		return "", ErrMalformedKey
	}
	for i := len(APIKeyPrefix); i < len(s); i++ {
		if !strings.ContainsRune(base62Alphabet, rune(s[i])) {
			return "", ErrMalformedKey
		}
	}
	return pki.TokenHash(s), nil
}
