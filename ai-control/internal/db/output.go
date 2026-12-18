package db

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

const outputLimit = 32 << 10

// Scrub before clipping so a credential crossing the boundary cannot leak a prefix.
var secrets = []*regexp.Regexp{
	regexp.MustCompile(`(?is)-----BEGIN [^-]*PRIVATE KEY-----.*?(?:-----END [^-]*PRIVATE KEY-----|$)`),
	regexp.MustCompile(`(?i)\b(?:bearer|basic)\s+[^\s"']+|[a-z][a-z0-9+.-]*://[^/\s]+@[^\s]+`),
	regexp.MustCompile(`(?i)(?:[\w.-]*[_.-])?(?:api[ _-]?key|token|secret|password|passwd|authorization|cookie|access[ _-]?key(?:[ _-]?id)?)["'\x60* ]*[:=][^\r\n]*`),
	regexp.MustCompile(`(?i)(?:nvapi-|sk-|gh[pousr]_|github_pat_|xox[baprs]-|AKIA|ASIA|AIza|eyJ)[\w.+/=-]{8,}`),
}
var modelID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_./:@+-]{0,255}$`)

func safeModel(model string) string {
	if !modelID.MatchString(model) || safeOutput(model) != model {
		return ""
	}
	return model
}

func safeOutput(text string) string {
	text = strings.ToValidUTF8(strings.ReplaceAll(text, "\x00", ""), "�")
	for _, pattern := range secrets {
		text = pattern.ReplaceAllString(text, "[redacted]")
	}
	if len(text) <= outputLimit {
		return text
	}
	const marker = "\n[truncated]"
	end := outputLimit - len(marker)
	for !utf8.RuneStart(text[end]) {
		end--
	}
	return text[:end] + marker
}
func Clean(s string) string { return safeOutput(s) }
func ValidID(s string) bool { return s != "" && safeModel(s) == s }
