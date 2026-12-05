package store

import (
	"encoding/json"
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

func TestScriptRuntimeMustBeSupported(t *testing.T) {
	base := ScriptInput{Name: "valid", Runtime: "python", Image: "python:3.12-alpine", Source: "print('ok')"}
	if err := validateScriptInput(normalizeScriptInput(base), true); err != nil {
		t.Fatalf("python runtime rejected: %v", err)
	}
	base.Runtime = "node"
	if err := validateScriptInput(normalizeScriptInput(base), true); err != nil {
		t.Fatalf("node runtime rejected: %v", err)
	}
	base.Runtime = "node; arbitrary command"
	if err := validateScriptInput(normalizeScriptInput(base), true); err == nil {
		t.Fatal("unsupported runtime accepted")
	}
	base.Runtime = "python"
	base.Parameters = json.RawMessage(`[]`)
	if err := validateScriptInput(normalizeScriptInput(base), true); err == nil {
		t.Fatal("invalid runtime metadata bypassed validation")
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
