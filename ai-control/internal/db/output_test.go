package db

import (
	"crypto/rand"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestSafeOutput(t *testing.T) {
	value := rand.Text()
	for _, input := range []string{
		"Bearer " + value, "postgres://user:" + value + "@host/db", "sk-" + value,
		`{"api_key":"` + value + `"}`, "PASSWORD=" + value, "-----BEGIN PRIVATE KEY-----\n" + value,
	} {
		if strings.Contains(safeOutput(input), value) {
			t.Error("credential survived")
		}
	}
	text := safeOutput("start\x00" + strings.Repeat("🌐", outputLimit))
	if !utf8.ValidString(text) || len(text) > outputLimit || strings.ContainsRune(text, 0) || !strings.HasSuffix(text, "[truncated]") {
		t.Fatal("invalid bounded output")
	}
	if safeOutput("hello\nworld") != "hello\nworld" || safeModel("sk-"+value) != "" {
		t.Fatal("unexpected sanitization")
	}
}
