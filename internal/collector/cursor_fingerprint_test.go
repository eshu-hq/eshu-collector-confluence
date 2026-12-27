// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package collector

import (
	"regexp"
	"strings"
	"testing"
)

var hexDigest = regexp.MustCompile(`^[0-9a-f]{64}$`)

func fingerprintConfig() Config {
	return Config{
		BaseURL: "https://confluence.example.invalid/wiki", SpaceID: "12345", SpaceKey: "ENG",
		SpaceAllowlist: []string{"A", "B"}, MaxTotalPages: 5000, MaxPageBytes: 1 << 20, MaxResultBytes: 3_900_000,
		Credentials: Credentials{Email: "bot@example.invalid", APIToken: "tok-1"},
	}
}

func TestConfigFingerprintIsStableHexAndLeaksNothing(t *testing.T) {
	t.Parallel()

	cfg := fingerprintConfig()
	got := configFingerprint(cfg, "scope-1")
	if !hexDigest.MatchString(got) {
		t.Fatalf("fingerprint = %q, want a 64 char lowercase hex SHA-256", got)
	}
	if got != configFingerprint(cfg, "scope-1") {
		t.Error("fingerprint is not deterministic")
	}
	for _, leak := range []string{"example.invalid", "tok-1", "12345"} {
		if strings.Contains(got, leak) {
			t.Errorf("fingerprint leaks %q", leak)
		}
	}
}

func TestConfigFingerprintTracksContentAffectingConfigOnly(t *testing.T) {
	t.Parallel()

	base := fingerprintConfig()
	want := configFingerprint(base, "scope-1")
	same := map[string]func(*Config){
		"credentials":       func(c *Config) { c.Credentials = Credentials{BearerToken: "other"} },
		"claim timeout":     func(c *Config) { c.ClaimTimeout = 99 },
		"fetch concurrency": func(c *Config) { c.FetchConcurrency = 9 },
		"page limit":        func(c *Config) { c.PageLimit = 7 },
		"allowlist order":   func(c *Config) { c.SpaceAllowlist = []string{"B", "A"} },
	}
	for name, mutate := range same {
		cfg := base
		cfg.SpaceAllowlist = append([]string(nil), base.SpaceAllowlist...)
		mutate(&cfg)
		if got := configFingerprint(cfg, "scope-1"); got != want {
			t.Errorf("%s changed the fingerprint, want it ignored", name)
		}
	}
	differs := map[string]func(*Config){
		"base url":       func(c *Config) { c.BaseURL = "https://other.example.invalid/wiki" },
		"space id":       func(c *Config) { c.SpaceID = "999" },
		"root page":      func(c *Config) { c.SpaceID, c.RootPageID = "", "1001" },
		"space key":      func(c *Config) { c.SpaceKey = "OPS" },
		"discover":       func(c *Config) { c.DiscoverSpaces = true },
		"allowlist":      func(c *Config) { c.SpaceAllowlist = []string{"A"} },
		"denylist":       func(c *Config) { c.SpaceDenylist = []string{"Z"} },
		"max pages":      func(c *Config) { c.MaxTotalPages = 10 },
		"max page bytes": func(c *Config) { c.MaxPageBytes = 10 },
		"max result":     func(c *Config) { c.MaxResultBytes = 10 },
		"attestation":    func(c *Config) { c.AllowEmptySuccessor = true },
	}
	for name, mutate := range differs {
		cfg := base
		mutate(&cfg)
		if got := configFingerprint(cfg, "scope-1"); got == want {
			t.Errorf("%s did not change the fingerprint", name)
		}
	}
	if configFingerprint(base, "scope-2") == want {
		t.Error("the scope id did not change the fingerprint")
	}
}
