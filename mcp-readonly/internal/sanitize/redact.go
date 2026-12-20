package sanitize

import (
	"bytes"
	"encoding/json"
	"net/netip"
	"regexp"
	"strings"
	"unicode/utf8"
)

const MaxOutput = 32 << 10

var secrets = []*regexp.Regexp{
	regexp.MustCompile(`(?is)-----BEGIN [^-\r\n]*PRIVATE KEY(?: BLOCK)?-----.*?(?:-----END [^-\r\n]*PRIVATE KEY(?: BLOCK)?-----|$)`),
	regexp.MustCompile(`(?i)\bsk-[a-z0-9_-]+`),
	regexp.MustCompile(`(?i)\bbearer[ \t]+[a-z0-9._~+/=-]+`),
	// Match complete and unterminated quoted values, including nested JSON.
	regexp.MustCompile(`(?i)\b(?:[a-z0-9]+[_-])*(?:password|passwd|pwd|secret|private[_ -]?key|api[_ -]?key|access[_ -]?token|token)(?:\\?["'])?\s*[:=]\s*(?:\\"(?:[^"\r\n])*|"(?s:\\.|[^"\\])*(?:"|$)|'(?s:\\.|[^'\\])*(?:'|$)|[^\s,;}]+)`),
	regexp.MustCompile(`://[^\s/@:]+:[^\s/@]+@`),
}

var orphanPEM = regexp.MustCompile(`(?is)^.*?-----END [^-\r\n]*PRIVATE KEY(?: BLOCK)?-----`)

var pemFragment = regexp.MustCompile(`(?im)^[ \t]*(?:[a-z0-9+/]{40,}={0,2}|-----END [^-\r\n]*PRIVATE KEY(?: BLOCK)?-----)[ \t]*\r?$`)

var mac = regexp.MustCompile(`(?i)\b(?:[a-f0-9]{2}[:-]){5}[a-f0-9]{2}\b|\b(?:[a-f0-9]{4}\.){2}[a-f0-9]{4}\b`)
var address = regexp.MustCompile(`(?i)(?:[0-9]{1,3}\.){3}[0-9]{1,3}|[0-9a-f:]*:[0-9a-f:.]*:[0-9a-f:.]*`)

type Redactor struct{ token string }

func New(token string) Redactor { return Redactor{token: token} }

func (r Redactor) text(s string) (string, int) {
	count := 0
	replace := func(string) string {
		count++
		return "[REDACTED]"
	}
	if r.token != "" {
		count += strings.Count(s, r.token)
		s = strings.ReplaceAll(s, r.token, "[REDACTED]")
	}
	for _, re := range secrets {
		s = re.ReplaceAllStringFunc(s, replace)
	}
	s = address.ReplaceAllStringFunc(s, func(candidate string) string {
		ip := strings.TrimRight(candidate, ".")
		if _, err := netip.ParseAddr(ip); err == nil {
			return replace(ip) + candidate[len(ip):]
		}
		return candidate
	})
	s = mac.ReplaceAllStringFunc(s, replace)
	return s, count
}

func (r Redactor) walk(v any) (any, int) {
	count := 0
	switch v := v.(type) {
	case string:
		return r.text(v)
	case []any:
		for i, item := range v {
			clean, n := r.walk(item)
			v[i] = clean
			count += n
		}
	case map[string]any:
		clean := make(map[string]any, len(v))
		for key, item := range v {
			safeKey, n := r.text(key)
			count += n
			if safeKey != key {
				continue
			}
			safeValue, n := r.walk(item)
			count += n
			if logs, ok := safeValue.(string); key == "logs" && ok {
				replace := func(string) string {
					count++
					return "[REDACTED]"
				}
				safeValue = pemFragment.ReplaceAllStringFunc(orphanPEM.ReplaceAllStringFunc(logs, replace), replace)
			}
			clean[key] = safeValue
		}
		return clean, count
	}
	return v, count
}

// Output redacts before truncation and reserves space for the MCP result
// envelope, including JSON escaping of the text content.
func (r Redactor) Output(value any, firstField ...string) (string, int, bool, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return "", 0, false, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var doc any
	if err := dec.Decode(&doc); err != nil {
		return "", 0, false, err
	}
	doc, count := r.walk(doc)
	raw, err = marshalOutput(doc, firstField)
	if err != nil {
		return "", count, false, err
	}
	if err != nil {
		return "", 0, false, err
	}
	const suffix = "\n[output truncated]"
	const budget = MaxOutput - 128
	full := string(raw)
	encoded, _ := json.Marshal(full)
	if len(encoded) <= budget {
		return full, count, false, nil
	}
	lo, hi := 0, min(len(full), budget)
	for lo < hi {
		mid := (lo + hi + 1) / 2
		encoded, _ := json.Marshal(full[:mid] + suffix)
		if len(encoded) <= budget {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	for lo > 0 && !utf8.RuneStart(full[lo]) {
		lo--
	}
	return full[:lo] + suffix, count, true, nil
}

// Encode the priority field before the other fields so truncation reaches it first.
func marshalOutput(doc any, firstField []string) ([]byte, error) {
	if obj, ok := doc.(map[string]any); ok && len(firstField) == 1 && len(obj) > 1 {
		key := firstField[0]
		if value, exists := obj[key]; exists {
			first, err := json.Marshal(map[string]any{key: value})
			if err != nil {
				return nil, err
			}
			delete(obj, key)
			rest, err := json.Marshal(obj)
			if err != nil {
				return nil, err
			}
			first[len(first)-1] = ','
			return append(first, rest[1:]...), nil
		}
	}
	return json.Marshal(doc)
}
