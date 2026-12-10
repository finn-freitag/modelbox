package pki

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
)

// TokenPrefix is the version prefix of enrollment tokens.
const TokenPrefix = "mbx1"

// tokenSecretBytes is the amount of randomness in an enrollment secret.
const tokenSecretBytes = 32

var b64 = base64.RawURLEncoding

// EnrollToken is a parsed enrollment token
//
//	mbx1.<base64url sha256(CA cert DER)>.<base64url 32 random bytes>
//
// The fingerprint lets the agent pin the dashboard CA on first contact; only
// the hash of the secret (TokenHash) is stored by the dashboard.
type EnrollToken struct {
	// CAFingerprint is the unpadded base64url sha256 of the CA cert DER.
	CAFingerprint string
	// Secret is the unpadded base64url random secret.
	Secret string
}

// NewEnrollToken creates a token with a fresh random secret for the CA with
// the given fingerprint (see Fingerprint / CA.Fingerprint).
func NewEnrollToken(caFingerprint string) (EnrollToken, error) {
	if !validB64Hash(caFingerprint) {
		return EnrollToken{}, errors.New("pki: malformed CA fingerprint")
	}
	buf := make([]byte, tokenSecretBytes)
	if _, err := rand.Read(buf); err != nil {
		return EnrollToken{}, err
	}
	return EnrollToken{CAFingerprint: caFingerprint, Secret: b64.EncodeToString(buf)}, nil
}

// ParseEnrollToken parses and syntactically validates a token string.
// Surrounding whitespace is ignored.
func ParseEnrollToken(s string) (EnrollToken, error) {
	parts := strings.Split(strings.TrimSpace(s), ".")
	if len(parts) != 3 || parts[0] != TokenPrefix {
		return EnrollToken{}, errors.New("pki: malformed enrollment token")
	}
	if !validB64Hash(parts[1]) {
		return EnrollToken{}, errors.New("pki: malformed CA fingerprint in enrollment token")
	}
	sec, err := b64.DecodeString(parts[2])
	if err != nil || len(sec) != tokenSecretBytes {
		return EnrollToken{}, errors.New("pki: malformed secret in enrollment token")
	}
	return EnrollToken{CAFingerprint: parts[1], Secret: parts[2]}, nil
}

// String formats the token.
func (t EnrollToken) String() string {
	return TokenPrefix + "." + t.CAFingerprint + "." + t.Secret
}

// Hash returns the value the dashboard stores and looks the token up by:
// lowercase hex sha256 of the secret string.
func (t EnrollToken) Hash() string { return TokenHash(t.Secret) }

// TokenHash returns the lowercase hex sha256 of a secret. It is suitable for
// any high-entropy secret (enrollment tokens, API keys, session ids).
func TokenHash(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

// Fingerprint returns the unpadded base64url sha256 of a DER certificate
// (the form used in enrollment tokens).
func Fingerprint(der []byte) string {
	sum := sha256.Sum256(der)
	return b64.EncodeToString(sum[:])
}

// FingerprintHex returns the colon-separated uppercase hex sha256 of a DER
// certificate, for display to humans (e.g. "AB:CD:...").
func FingerprintHex(der []byte) string {
	sum := sha256.Sum256(der)
	h := strings.ToUpper(hex.EncodeToString(sum[:]))
	var b strings.Builder
	for i := 0; i < len(h); i += 2 {
		if i > 0 {
			b.WriteByte(':')
		}
		b.WriteString(h[i : i+2])
	}
	return b.String()
}

// FingerprintsEqual compares two base64url fingerprints in constant time.
func FingerprintsEqual(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func validB64Hash(s string) bool {
	d, err := b64.DecodeString(s)
	return err == nil && len(d) == sha256.Size
}
