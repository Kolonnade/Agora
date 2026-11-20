// Package keys makes and checks API key secrets.
//
// A secret is "agora_" followed by 43 base62 characters (256 bits). It is
// shown once and stored only as its SHA-256: the secret is random and long, so
// a slow hash would add nothing.
package keys

import (
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"math/big"
	"regexp"
	"strings"
)

// Prefix starts every secret, so secret scanners can find leaked keys.
const Prefix = "agora_"

const (
	alphabet  = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	secretLen = 43
)

var (
	shape   = regexp.MustCompile(`^agora_[0-9A-Za-z]{43}$`)
	labelRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,30}[a-z0-9]$|^[a-z0-9]$`)
)

// ErrMalformed is returned for a string that cannot be a key.
var ErrMalformed = errors.New("keys: malformed key")

// New returns a fresh secret, its hash and a display hint.
func New() (secret string, hash []byte, hint string, err error) {
	var b strings.Builder
	b.WriteString(Prefix)
	max := big.NewInt(int64(len(alphabet)))
	for range secretLen {
		n, err := rand.Int(rand.Reader, max)
		if err != nil {
			return "", nil, "", err
		}
		b.WriteByte(alphabet[n.Int64()])
	}
	secret = b.String()
	return secret, Hash(secret), Hint(secret), nil
}

// Hash returns the stored form of a secret.
func Hash(secret string) []byte {
	h := sha256.Sum256([]byte(secret))
	return h[:]
}

// Hint is the part of a secret shown in lists: the prefix and four characters.
func Hint(secret string) string {
	if len(secret) < len(Prefix)+4 {
		return Prefix
	}
	return secret[:len(Prefix)+4] + "…"
}

// Check returns the hash of a presented secret, or ErrMalformed.
func Check(secret string) ([]byte, error) {
	if !shape.MatchString(secret) {
		return nil, ErrMalformed
	}
	return Hash(secret), nil
}

// ValidLabel reports whether label can name a key: 1–32 lowercase letters,
// digits and hyphens, not starting or ending with a hyphen. Labels appear in
// mentions as @handle/label.
func ValidLabel(label string) bool { return labelRE.MatchString(label) }
