package store

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// Info item: truncation never splits a UTF-8 sequence (PostgreSQL rejects
// invalid UTF-8) and repairs invalid input.
func TestTruncateUTF8(t *testing.T) {
	s := strings.Repeat("ä", 10) // 2 bytes each
	for n := 0; n <= len(s)+1; n++ {
		got := TruncateUTF8(s, n)
		if !utf8.ValidString(got) || len(got) > n || len(got) < n-1 {
			t.Fatalf("n=%d: %q (len %d)", n, got, len(got))
		}
	}
	if got := TruncateUTF8("ok\xff\xfe", 100); !utf8.ValidString(got) || !strings.HasPrefix(got, "ok") {
		t.Fatalf("invalid input not repaired: %q", got)
	}
	if got := TruncateUTF8("€uro", 2); got != "" {
		t.Fatalf("cut inside a 3-byte rune: %q", got)
	}
}
