package redact

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

var secretPatterns = []*regexp.Regexp{
	// PEM private keys
	regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?-----END [A-Z0-9 ]*PRIVATE KEY-----`),
	// Authorization / Cookie headers
	regexp.MustCompile(`(?i)(authorization\s*[:=]\s*(?:bearer|basic|token)\s+)[^\s"'\r\n,;]+`),
	regexp.MustCompile(`(?i)((?:set-)?cookie\s*[:=]\s*)[^\r\n]+`),
	// Common provider tokens (OpenAI/Anthropic sk-, Google AIza, GitHub ghp_/gho_/github_pat_, Slack xox, AWS AKIA)
	regexp.MustCompile(`\b(sk-[A-Za-z0-9_\-]{16,}|AIza[0-9A-Za-z_\-]{30,}|gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|xox[baprs]-[A-Za-z0-9\-]{15,}|AKIA[0-9A-Z]{16})\b`),
	// JWT tokens
	regexp.MustCompile(`\beyJ[A-Za-z0-9_\-]{10,}\.eyJ[A-Za-z0-9_\-]{10,}\.[A-Za-z0-9_\-]{10,}\b`),
	// Key=Value env / JSON secrets
	regexp.MustCompile(`(?i)\b([A-Z0-9_]*(?:SECRET|PASSWORD|PASSWD|API_KEY|APIKEY|ACCESS_TOKEN|REFRESH_TOKEN|AUTH_TOKEN|PRIVATE_KEY|CF_API_TOKEN|CLIENT_SECRET)[A-Z0-9_]*\s*[:=]\s*["']?)([^\s"'\r\n,;]{6,})`),
	// URLs with embedded credentials
	regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://[^/\s:@]+:)([^@\s/]+)(@)`),
}

// Scrub removes sensitive credentials, tokens, cookies, and .env secrets from text.
func Scrub(input string) string {
	if input == "" {
		return ""
	}
	s := input
	s = secretPatterns[0].ReplaceAllString(s, "[REDACTED_PRIVATE_KEY]")
	s = secretPatterns[1].ReplaceAllString(s, "${1}[REDACTED]")
	s = secretPatterns[2].ReplaceAllString(s, "${1}[REDACTED_COOKIE]")
	s = secretPatterns[3].ReplaceAllString(s, "[REDACTED_TOKEN]")
	s = secretPatterns[4].ReplaceAllString(s, "[REDACTED_JWT]")
	s = secretPatterns[5].ReplaceAllString(s, "${1}[REDACTED]")
	s = secretPatterns[6].ReplaceAllString(s, "${1}[REDACTED]${3}")
	return s
}

// CleanAndTruncate scrubs secrets and trims text cleanly on UTF-8 boundaries within maxBytes.
func CleanAndTruncate(input string, maxBytes int) string {
	s := strings.TrimSpace(Scrub(input))
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	// Keep head (65%) + tail (30%) so error summaries at the end of diffs/logs are preserved!
	if maxBytes >= 512 {
		headBudget := (maxBytes * 65) / 100
		tailBudget := (maxBytes * 30) / 100
		head := sliceUTF8Prefix(s, headBudget)
		tail := sliceUTF8Suffix(s, tailBudget)
		return head + "\n...[TRUNCATED BY TOKGON PRIVACY CAP]...\n" + tail
	}
	return sliceUTF8Prefix(s, maxBytes)
}

func sliceUTF8Prefix(s string, maxB int) string {
	if len(s) <= maxB {
		return s
	}
	for maxB > 0 && !utf8.RuneStart(s[maxB]) {
		maxB--
	}
	return s[:maxB]
}

func sliceUTF8Suffix(s string, maxB int) string {
	if len(s) <= maxB {
		return s
	}
	start := len(s) - maxB
	for start < len(s) && !utf8.RuneStart(s[start]) {
		start++
	}
	return s[start:]
}
