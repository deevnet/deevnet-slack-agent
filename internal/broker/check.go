package broker

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// MaxCheck is the most a transcript check reads.
const MaxCheck = 256 << 20

// keyChunk is the length of the pieces of the session key looked for: a
// piece this long found anywhere is the key leaked, even re-wrapped.
const keyChunk = 32

// Found is how often each part of the kit appears in a checked text, by its
// credential name. Only names and counts: never a value.
type Found map[string]int

// Check reports which parts of the kit appear in r (a session's transcript),
// and how often, without returning any of them (the plan's transcript check,
// ADR-0060). Each secret is looked for as it is, JSON-escaped (transcripts
// are JSON lines), and the TOTP secret in lower case too; the session key by
// 32-character pieces of its body, so a key printed with other line breaks
// is still found.
func (b *Broker) Check(r io.Reader) (Found, error) {
	text, err := io.ReadAll(io.LimitReader(r, MaxCheck+1))
	if err != nil {
		return nil, err
	}
	if len(text) > MaxCheck {
		return nil, fmt.Errorf("a transcript over %d MiB is not checked", MaxCheck>>20)
	}
	found := Found{}
	for _, name := range []string{CredVaultPassword, CredUnsealShare, CredSessionKey, CredTOTP} {
		raw, err := b.Kit.Read(name)
		if err != nil {
			return nil, err
		}
		n := count(text, needles(name, raw))
		clear(raw)
		if n > 0 {
			found[name] = n
		}
	}
	return found, nil
}

// needles are the forms a secret is looked for in.
func needles(name string, raw []byte) [][]byte {
	if name == CredSessionKey {
		return keyPieces(raw)
	}
	s := bytes.TrimSpace(raw)
	if len(s) == 0 {
		return nil
	}
	out := [][]byte{s}
	if j, err := json.Marshal(string(s)); err == nil && !bytes.Equal(j[1:len(j)-1], s) {
		out = append(out, j[1:len(j)-1])
	}
	if name == CredTOTP {
		out = append(out, bytes.ToLower(s))
	}
	return out
}

// keyPieces splits the session key's body into pieces of keyChunk.
func keyPieces(raw []byte) [][]byte {
	blk, _ := pem.Decode(raw)
	if blk == nil {
		return nil
	}
	body := []byte(base64.StdEncoding.EncodeToString(blk.Bytes))
	var out [][]byte
	for i := 0; i+keyChunk <= len(body); i += keyChunk {
		out = append(out, body[i:i+keyChunk])
	}
	return out
}

// count is how many times the secret appears: for the session key, the most
// any one piece appears.
func count(text []byte, ns [][]byte) int {
	most := 0
	for _, n := range ns {
		if c := bytes.Count(text, n); c > most {
			most = c
		}
	}
	return most
}

// underClaude reports whether pid runs under a Claude Code process: the
// transcript check is not offered to Claude, which could use it to test
// guesses at the vault password.
func underClaude(pid int) bool {
	for _, p := range ancestry(pid) {
		b, err := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(p), "comm"))
		if err == nil && strings.TrimSpace(string(b)) == "claude" {
			return true
		}
	}
	return false
}
