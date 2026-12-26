// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package collector

import (
	"net/url"
	"regexp"
	"strings"
)

// cleanText makes provider text safe to store: invalid UTF-8 becomes U+FFFD
// and NUL bytes are dropped. NUL is the one character a JSON payload can carry
// that the Postgres JSONB and text columns reject, so a single hostile page
// would otherwise poison the whole claim at commit time. Other control
// characters are preserved and JSON-escaped on the wire.
func cleanText(value string) string {
	if value == "" {
		return value
	}
	value = strings.ToValidUTF8(value, "�")
	if !strings.ContainsRune(value, 0) {
		return value
	}
	return strings.ReplaceAll(value, "\x00", "")
}

// emailPattern matches an email-like token in plain text.
var emailPattern = regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`)

// redactPlainText scrubs emitted plain text: URLs have their credential
// query parameters stripped (the same rule as link targets) and email-like
// tokens are replaced with a marker, so a page that quotes a token-bearing
// URL or a personal address in its prose does not leak either into facts.
// Ordinary prose is unchanged.
func redactPlainText(text string) string {
	text = urlInText.ReplaceAllStringFunc(text, func(raw string) string {
		return sanitizeTargetURI(trimURLPunctuation(raw))
	})
	return emailPattern.ReplaceAllString(text, "[redacted-email]")
}

// sensitiveSourceQueryKey mirrors collector SDK's validateSourceURI query-key
// pattern. Unlike JSON payload redaction (sdk.IsSensitiveKeyName), the SDK's
// source_ref.uri validator applies this pattern without the payload allowlist,
// so keys like token_count must still trigger fallback here.
var sensitiveSourceQueryKey = regexp.MustCompile(`(?i)(token|secret|password|credential|api[_-]?key|authorization)`)

// safeSourceURI returns raw when it is a credential-free http(s) URI with a
// host, and the empty string otherwise. A source reference with userinfo, a
// sensitive-looking query key, a control character, a non-http scheme, or a
// host-local file path fails the whole result at the SDK validator, so a
// hostile provider link is replaced by the caller's fallback instead.
func safeSourceURI(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.ContainsFunc(trimmed, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return ""
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.User != nil || parsed.Host == "" {
		return ""
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return ""
	}
	for key := range parsed.Query() {
		if sensitiveSourceQueryKey.MatchString(key) || isSensitiveQueryKey(key) {
			return ""
		}
	}
	return trimmed
}
