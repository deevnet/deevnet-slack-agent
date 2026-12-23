package broker

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// TOTP is RFC 6238 as authenticator apps use it: HMAC-SHA1, 30-second
// steps, six digits.
const (
	totpStep   = 30
	totpDigits = 6
	totpSkew   = 1 // a code from one step either side is accepted, for clock drift
)

var b32 = base32.StdEncoding.WithPadding(base32.NoPadding)

// ParseSecret reads a base32 secret as authenticator apps show it.
func ParseSecret(s string) ([]byte, error) {
	s = strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(s), " ", ""))
	s = strings.TrimRight(s, "=")
	k, err := b32.DecodeString(s)
	if err != nil || len(k) < 10 {
		return nil, errors.New("the authenticator secret is not a base32 key of 80 bits or more")
	}
	return k, nil
}

// NewSecret makes a 160-bit secret, base32 as the apps take it.
func NewSecret() (string, error) {
	k := make([]byte, 20)
	if _, err := rand.Read(k); err != nil {
		return "", err
	}
	return b32.EncodeToString(k), nil
}

// URI is the otpauth link an authenticator app enrolls from.
func URI(secret, account string) string {
	v := url.Values{}
	v.Set("secret", secret)
	v.Set("issuer", "Deevnet")
	v.Set("algorithm", "SHA1")
	v.Set("digits", fmt.Sprint(totpDigits))
	v.Set("period", fmt.Sprint(totpStep))
	return "otpauth://totp/" + url.PathEscape("Deevnet:"+account) + "?" + v.Encode()
}

func code(key []byte, counter uint64) string {
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], counter)
	m := hmac.New(sha1.New, key)
	m.Write(msg[:])
	sum := m.Sum(nil)
	off := sum[len(sum)-1] & 0x0f
	n := binary.BigEndian.Uint32(sum[off:off+4]) & 0x7fffffff
	return fmt.Sprintf("%0*d", totpDigits, n%1000000)
}

// verify returns the step a code belongs to, if it is good at now. A code
// from a step at or before after is not accepted: each code works once.
func verify(key []byte, given string, now time.Time, after uint64) (uint64, bool) {
	given = strings.TrimSpace(given)
	if len(given) != totpDigits {
		return 0, false
	}
	t := uint64(now.Unix()) / totpStep
	found, ok := uint64(0), false
	for d := -totpSkew; d <= totpSkew; d++ {
		c := t + uint64(d)
		if c <= after {
			continue
		}
		if subtle.ConstantTimeCompare([]byte(code(key, c)), []byte(given)) == 1 {
			found, ok = c, true
		}
	}
	return found, ok
}
