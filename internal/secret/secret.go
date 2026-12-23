// Package secret reads a token from a file without ever putting the token in
// an error, a log line or a panic. Tokens come from files (on the build
// server, systemd credentials), never from flags or the environment, so they
// do not show in process listings.
package secret

import (
	"fmt"
	"os"
	"strings"
)

// maxSize bounds what is read: a token is short, and a large file is a mistake.
const maxSize = 4096

// ReadToken reads the token in path, trims surrounding white space, and checks
// that it starts with prefix (such as "xoxb-"). An error names the file and
// what is wrong, never the file's contents.
func ReadToken(path, prefix string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("token file %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("token file %s: not a regular file", path)
	}
	if info.Size() > maxSize {
		return "", fmt.Errorf("token file %s: larger than %d bytes", path, maxSize)
	}
	if info.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("token file %s: readable by others (mode %04o); make it 0600 or 0400", path, info.Mode().Perm())
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("token file %s: %w", path, err)
	}
	tok := strings.TrimSpace(string(b))
	if tok == "" {
		return "", fmt.Errorf("token file %s: empty", path)
	}
	if !strings.HasPrefix(tok, prefix) {
		return "", fmt.Errorf("token file %s: does not start with %q", path, prefix)
	}
	if strings.ContainsAny(tok, " \t\r\n") {
		return "", fmt.Errorf("token file %s: holds more than one token", path)
	}
	return tok, nil
}
