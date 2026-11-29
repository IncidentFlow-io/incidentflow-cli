package output

import (
	"io"
	"strings"
	"sync"
)

// Known secret values (the stored access and refresh tokens, a device code,
// a just-created registration token) are removed from everything the CLI
// writes, whatever the format: pattern-based redaction cannot recognise an
// opaque token echoed back in a server error.

// minSecretLen keeps short, common strings from being treated as secrets.
const minSecretLen = 8

var (
	secretsMu sync.RWMutex
	secrets   []string
)

// RegisterSecret adds value to the set of strings never written to stdout
// or stderr. Values shorter than 8 characters are ignored.
func RegisterSecret(value string) {
	value = strings.TrimSpace(value)
	if len(value) < minSecretLen {
		return
	}
	secretsMu.Lock()
	defer secretsMu.Unlock()
	for _, s := range secrets {
		if s == value {
			return
		}
	}
	secrets = append(secrets, value)
}

// ResetSecrets forgets all registered secrets (tests).
func ResetSecrets() {
	secretsMu.Lock()
	secrets = nil
	secretsMu.Unlock()
}

// RedactSecrets replaces every registered secret in s.
func RedactSecrets(s string) string {
	secretsMu.RLock()
	defer secretsMu.RUnlock()
	for _, v := range secrets {
		s = strings.ReplaceAll(s, v, redacted)
	}
	return s
}

// redactingWriter removes registered secrets from each Write. Every output
// helper writes a whole message per call, so a secret is never split.
type redactingWriter struct{ w io.Writer }

func (r redactingWriter) Write(p []byte) (int, error) {
	secretsMu.RLock()
	n := len(secrets)
	secretsMu.RUnlock()
	if n == 0 {
		return r.w.Write(p)
	}
	if _, err := io.WriteString(r.w, RedactSecrets(string(p))); err != nil {
		return 0, err
	}
	return len(p), nil
}
