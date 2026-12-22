package openai

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestTruncate(t *testing.T) {
	t.Parallel()
	ascii := strings.Repeat("a", 10)
	if got := truncate(ascii, 10); got != ascii {
		t.Errorf("at the limit: got %q, want it unchanged", got)
	}
	if got := truncate(ascii, 4); got != "aaaa…" {
		t.Errorf("ascii: got %q", got)
	}
	// "画像" is 3 bytes a rune: a 4-byte cap falls inside the second rune and
	// must back up to the first boundary instead of splitting it.
	got := truncate("画像を読めません", 4)
	if !utf8.ValidString(got) || got != "画…" {
		t.Errorf("multibyte: got %q (valid UTF-8: %v), want %q", got, utf8.ValidString(got), "画…")
	}
	for limit := 0; limit <= 12; limit++ {
		if s := truncate("画像を読めません", limit); !utf8.ValidString(s) {
			t.Errorf("limit %d: invalid UTF-8 %q", limit, s)
		}
	}
}
