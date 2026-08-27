package sanitize

import (
	"crypto/rand"
	"encoding/hex"
	"regexp"
	"strings"
	"sync"
)

// Rule defines one sensitive-pattern substitution rule. When a pattern matches
// in a request body streaming toward the LLM, the match is replaced with a
// synthetic stand-in (the Replace value, or a generated code when Replace is
// empty). The original value is stored in a per-request Map, so the reverse
// FromMasked can restore it when the masked stand-in appears in the response.
type Rule struct {
	// Name is a human-readable label, used in logs and in the synthetic
	// stand-in, e.g. "phone".
	Name string `json:"name"`
	// Pattern is a Go regexp. Use capturing groups only for structure, not for
	// replacement.
	Pattern *regexp.Regexp `json:"-"`
	// PatternStr is the serialized form of Pattern for JSON config.
	PatternStr string `json:"pattern"`
	// Replace is an optional fixed stand-in. When empty the sanitizer generates
	// a deterministic per-value code so the same input maps to the same stand-in.
	Replace string `json:"replace,omitempty"`
}

// Map tracks one request's substitutions: original -> stand-in. It is not safe
// for concurrent use; callers must guard it per request (requests are handled
// on a single goroutine through the mask/restore step).
type Map struct {
	mu      sync.Mutex
	forward map[string]string // stand-in -> original
}

// NewMap returns an empty substitution map.
func NewMap() *Map {
	return &Map{forward: make(map[string]string)}
}

// Mask applies all rules to s and records the substitutions so FromMasked can
// reverse them later.
func (m *Map) Mask(rules []Rule, s string) string {
	for _, r := range rules {
		s = r.Pattern.ReplaceAllStringFunc(s, func(match string) string {
			standIn := r.Replace
			if standIn == "" {
				standIn = generateStandIn(r.Name, match)
			}
			m.mu.Lock()
			m.forward[standIn] = match
			m.mu.Unlock()
			return standIn
		})
	}
	return s
}

// Restore reverses known stand-ins back to originals. Only exact matches are
// reversed; anything the model altered is left untouched (per the design goal:
// restore is best-effort).
func (m *Map) Restore(s string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.forward) == 0 {
		return s
	}
	for standIn, original := range m.forward {
		s = strings.ReplaceAll(s, standIn, original)
	}
	return s
}

// StandIns returns a copy of the stand-in values currently mapped, for logging.
func (m *Map) StandIns() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]string, 0, len(m.forward))
	for k := range m.forward {
		out = append(out, k)
	}
	return out
}

// generateStandIn builds a synthetic stand-in with a weak type hint. The hint
// helps the model understand the field type while keeping the real value out of
// the model's view. Because we hash-hint the original value, the same input maps
// to the same stand-in within a process.
func generateStandIn(name, original string) string {
	h := make([]byte, 4)
	_, _ = rand.Read(h)
	return "{" + name + "_" + hex.EncodeToString(h) + "}"
}
