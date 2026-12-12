package dbh

import (
	"strings"
	"testing"
)

func BenchmarkWildcardSuffix(b *testing.B) {
	s := strings.Repeat("a", 16384)
	pattern := "*" + strings.Repeat("a", 255) + "b"
	for b.Loop() {
		if wildcardMatch(s, pattern) {
			b.Fatal("unexpected match")
		}
	}
}

// Use the definition directly as an independent oracle on small inputs.
func globSpec(s, p []rune) bool {
	if len(p) == 0 {
		return len(s) == 0
	}
	if p[0] == '*' {
		return globSpec(s, p[1:]) || len(s) > 0 && globSpec(s[1:], p)
	}
	return len(s) > 0 && (p[0] == '?' || p[0] == s[0]) && globSpec(s[1:], p[1:])
}

func TestWildcardLanguage(t *testing.T) {
	words := []string{""}
	for range 4 {
		prev := words
		words = []string{""}
		for _, w := range prev {
			for _, r := range "*?a界" {
				words = append(words, w+string(r))
			}
		}
	}
	for _, s := range words {
		for _, p := range words {
			if wildcardMatch(s, p) != globSpec([]rune(s), []rune(p)) {
				t.Fatalf("value %q, pattern %q", s, p)
			}
		}
	}
}
