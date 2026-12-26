// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package collector

import (
	"testing"
)

// TestSensitiveQueryKeyDelegatesToTheSDK pins the SDK adoption: the base
// sensitive-name rule comes from collector.IsSensitiveKeyName (including its
// allowlist of fingerprint-shaped names such as token_count), while the
// collector keeps its provider-shaped session/cookie/signature extension.
func TestSensitiveQueryKeyDelegatesToTheSDK(t *testing.T) {
	t.Parallel()

	sensitive := []string{"token", "secret", "password", "credential", "api_key", "apikey", "api-key", "authorization", "X-Api-Key"}
	for _, key := range sensitive {
		if !isSensitiveQueryKey(key) {
			t.Errorf("isSensitiveQueryKey(%q) = false, want true", key)
		}
	}
	// The SDK allowlists fingerprint-shaped names that trip the substring
	// heuristic but carry no credential (for example a lexer token count).
	// They must survive redaction while real credentials still drop.
	for _, key := range []string{"token_count", "token_policy_count"} {
		if isSensitiveQueryKey(key) {
			t.Errorf("isSensitiveQueryKey(%q) = true, want false (SDK allowlist)", key)
		}
	}
	// The collector extension still catches the session/cookie/signature
	// spellings providers actually use in links.
	for _, key := range []string{"sessionid", "jsessionid", "cookie", "sig", "accesskey"} {
		if !isSensitiveQueryKey(key) {
			t.Errorf("isSensitiveQueryKey(%q) = false, want true (collector extension)", key)
		}
	}
}

// TestSanitizeTargetURIKeepsSDKAllowlistedKeys proves the delegation end to
// end: an allowlisted key survives target-link redaction while a credentialed
// pair drops, whereas safeSourceURI still rejects it because collector v0.3.0
// validates source_ref.uri without the JSON payload allowlist.
func TestSanitizeTargetURIKeepsSDKAllowlistedKeys(t *testing.T) {
	t.Parallel()

	got := sanitizeTargetURI("https://docs.example.invalid/x?token_count=5&token=sekrit&ok=1")
	want := "https://docs.example.invalid/x?token_count=5&ok=1"
	if got != want {
		t.Errorf("sanitizeTargetURI() = %q, want %q", got, want)
	}
	if got := safeSourceURI("https://docs.example.invalid/?token_count=5"); got != "" {
		t.Errorf("safeSourceURI() = %q, want empty fallback for SDK source_ref.uri validator compatibility", got)
	}
}
