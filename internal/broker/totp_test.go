package broker

import (
	"strings"
	"testing"
	"time"
)

// RFC 6238's SHA1 test key, "12345678901234567890". Its 8-digit codes end in
// these six digits.
var rfcKey = []byte("12345678901234567890")

func TestTheRFCVectors(t *testing.T) {
	for _, v := range []struct {
		unix int64
		want string
	}{{59, "287082"}, {1111111109, "081804"}, {1234567890, "005924"}, {2000000000, "279037"}} {
		if got := code(rfcKey, uint64(v.unix)/totpStep); got != v.want {
			t.Errorf("at %d: %s, want %s", v.unix, got, v.want)
		}
	}
}

func TestACodeWorksOnceAndNear(t *testing.T) {
	now := time.Unix(1234567890, 0)
	c := code(rfcKey, uint64(now.Unix())/totpStep)
	step, ok := verify(rfcKey, c, now, 0)
	if !ok {
		t.Fatal("a good code refused")
	}
	if _, ok := verify(rfcKey, c, now, step); ok {
		t.Fatal("a code worked twice")
	}
	if _, ok := verify(rfcKey, c, now.Add(30*time.Second), 0); !ok {
		t.Fatal("a code from the step before refused")
	}
	if _, ok := verify(rfcKey, c, now.Add(90*time.Second), 0); ok {
		t.Fatal("a code three steps old accepted")
	}
	for _, bad := range []string{"", "12345", "1234567", "abcdef"} {
		if _, ok := verify(rfcKey, bad, now, 0); ok {
			t.Fatalf("%q accepted", bad)
		}
	}
}

func TestSecretsRoundTrip(t *testing.T) {
	s, err := NewSecret()
	if err != nil {
		t.Fatal(err)
	}
	k, err := ParseSecret(strings.ToLower(s[:8]) + " " + s[8:])
	if err != nil || len(k) != 20 {
		t.Fatalf("parse: %v, %d bytes", err, len(k))
	}
	if _, err := ParseSecret("SHORT"); err == nil {
		t.Fatal("a short secret accepted")
	}
	if u := URI(s, "operator"); !strings.HasPrefix(u, "otpauth://totp/Deevnet:operator?") || !strings.Contains(u, "secret="+s) {
		t.Fatalf("uri = %s", u)
	}
}
