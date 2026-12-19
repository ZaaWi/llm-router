package sanitize

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestRedaction(t *testing.T) {
	r := New("a-local-test-sentinel")
	raw, count, truncated, err := r.Output(map[string]any{
		"message": "sk-example_123 Bearer abc.def password='has spaces' 192.168.1.7 fd00::abcd ab:cd:ef:12:34:56:78:9a ::ffff:192.0.2.1 aa:bb:cc:dd:ee:ff " +
			"-----BEGIN OPENSSH PRIVATE KEY-----\nprivate-key-bytes\n-----END OPENSSH PRIVATE KEY----- a-local-test-sentinel",
		"safe": "temperature 20.2",
	})
	if err != nil || truncated || count != 10 || !strings.Contains(raw, "temperature 20.2") {
		t.Fatalf("redactions=%d truncated=%v err=%v output=%s", count, truncated, err, raw)
	}
	for _, secret := range []string{"example_123", "abc.def", "has spaces", "192.168.1.7", "fd00::abcd", "78:9a", "192.0.2.1", "aa:bb:cc:dd:ee:ff", "private-key-bytes", "a-local-test-sentinel"} {
		if strings.Contains(raw, secret) {
			t.Errorf("unsanitized value %q", secret)
		}
	}
}

func TestRedactionOfEscapedAndPrefixedPasswords(t *testing.T) {
	raw, count, _, err := New("").Output(`DB_PASSWORD="password\"suffix" access_token='quoted\'suffix'`)
	if err != nil || count != 2 || raw != `"[REDACTED] [REDACTED]"` {
		t.Fatalf("count=%d err=%v output=%s", count, err, raw)
	}
}

func TestTruncationUsesEncodedBytes(t *testing.T) {
	raw, count, truncated, err := New("").Output(map[string]string{"message": "sk-sentinel " + strings.Repeat("界\"\n", MaxOutput)})
	if err != nil || !truncated || count != 1 || !utf8.ValidString(raw) ||
		strings.Contains(raw, "sentinel") || !strings.HasSuffix(raw, "[output truncated]") {
		t.Fatalf("count=%d bytes=%d truncated=%v err=%v", count, len(raw), truncated, err)
	}
	encoded, err := json.Marshal(raw)
	if err != nil || len(encoded) > MaxOutput {
		t.Fatalf("encoded bytes=%d err=%v", len(encoded), err)
	}
}
