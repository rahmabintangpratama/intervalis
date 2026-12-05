package store

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestSanitizeTextMakesLogsSafeForPostgresText(t *testing.T) {
	got := sanitizeText("a\x00b\xffc", 64)
	if strings.ContainsRune(got, '\x00') {
		t.Fatal("NUL byte remains")
	}
	if !utf8.ValidString(got) {
		t.Fatal("sanitized output is not UTF-8")
	}
	if got != "a�b�c" {
		t.Fatalf("unexpected sanitized value %q", got)
	}
}

func TestSanitizeTextTruncatesAtRuneBoundary(t *testing.T) {
	got := sanitizeText("ab€cd", 4)
	if !utf8.ValidString(got) {
		t.Fatalf("truncation produced invalid UTF-8: %q", got)
	}
	if len(got) > 4 {
		t.Fatalf("text exceeded limit: %d", len(got))
	}
}
