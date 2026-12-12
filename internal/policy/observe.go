package policy

import (
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ValidWatch checks the portable shape of both new and stored declarations.
// Resolving access safely still requires Observe on every fresh sample.
func ValidWatch(path, kind string) bool {
	return (kind == "file" || kind == "tree" || kind == "progress") &&
		len(path) <= 1024 && utf8.ValidString(path) && filepath.IsLocal(path) &&
		path != "." && filepath.Clean(path) == path && strings.IndexFunc(path, unicode.IsControl) < 0
}

// Reading is an observation, never a statement about command success.
type Reading struct {
	Status      string `json:"status"`
	Fingerprint string `json:"fingerprint,omitempty"`
	Bytes       int64  `json:"bytes"`
}
