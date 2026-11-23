// Package shortid writes Agora's UUIDs as short ids for links (0092): the
// UUID's 128 bits in base58 with the Bitcoin alphabet, always 22
// characters (padded with leading '1', the alphabet's zero), so
// /a/4cJh3bXfGzQe8Rk2pW1sTn reads like Claude's artifact links. Nothing is
// stored: the short id is the UUID, written another way, and every route
// that takes one also takes the UUID.
package shortid

import (
	"encoding/hex"
	"strings"
)

// Alphabet is Bitcoin's base58: no 0, O, I or l.
const Alphabet = "123456789ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz"

// Len is the length of every short id: 58^22 > 2^128 > 58^21.
const Len = 22

var index [256]int8

func init() {
	for i := range index {
		index[i] = -1
	}
	for i := 0; i < len(Alphabet); i++ {
		index[Alphabet[i]] = int8(i)
	}
}

// parseUUID reads a UUID in its usual form (any case, with dashes) or as
// 32 hex digits.
func parseUUID(s string) ([16]byte, bool) {
	var b [16]byte
	if len(s) == 36 {
		if s[8] != '-' || s[13] != '-' || s[18] != '-' || s[23] != '-' {
			return b, false
		}
		s = s[:8] + s[9:13] + s[14:18] + s[19:23] + s[24:]
	}
	if len(s) != 32 {
		return b, false
	}
	if _, err := hex.Decode(b[:], []byte(s)); err != nil {
		return b, false
	}
	return b, true
}

func formatUUID(b [16]byte) string {
	h := hex.EncodeToString(b[:])
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

// Encode is the short id of a UUID, or "" if s is not one.
func Encode(s string) string {
	b, ok := parseUUID(s)
	if !ok {
		return ""
	}
	// Repeated division of the 128-bit number by 58, most significant
	// byte first.
	out := make([]byte, Len)
	n := b
	for i := Len - 1; i >= 0; i-- {
		rem := 0
		for j := 0; j < len(n); j++ {
			cur := rem<<8 | int(n[j])
			n[j] = byte(cur / 58)
			rem = cur % 58
		}
		out[i] = Alphabet[rem]
	}
	return string(out)
}

// Decode is the UUID (lowercase, with dashes) a short id names. It is
// false for anything that is not exactly 22 base58 characters naming a
// 128-bit number.
func Decode(s string) (string, bool) {
	if len(s) != Len {
		return "", false
	}
	var n [16]byte
	for i := 0; i < len(s); i++ {
		d := index[s[i]]
		if d < 0 {
			return "", false
		}
		// n = n*58 + d, least significant byte last.
		carry := int(d)
		for j := len(n) - 1; j >= 0; j-- {
			cur := int(n[j])*58 + carry
			n[j] = byte(cur)
			carry = cur >> 8
		}
		if carry != 0 {
			return "", false // more than 128 bits
		}
	}
	return formatUUID(n), true
}

// IsUUID reports whether s is a UUID in its usual dashed form.
func IsUUID(s string) bool {
	_, ok := parseUUID(s)
	return ok && len(s) == 36
}

// Resolve reads an id from a link: a short id or a UUID. It answers the
// UUID (lowercase, dashed) and whether s was the UUID form, so a handler
// can send the UUID form on to the short link.
func Resolve(s string) (id string, wasUUID, ok bool) {
	if id, ok := Decode(s); ok {
		return id, false, true
	}
	if IsUUID(s) {
		return strings.ToLower(s), true, true
	}
	return "", false, false
}

// Of is Encode for an id Agora made: if it is not a UUID, it is returned
// as it is, so a link is never empty.
func Of(id string) string {
	if s := Encode(id); s != "" {
		return s
	}
	return id
}
