// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package collector

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
)

// configFingerprint is the SHA-256 hex digest of every non-secret setting that
// changes which facts one claim emits, plus the claim scope id and the
// extractor and schema versions. A stored cursor is trusted only while this
// digest is unchanged, so editing the space, filters, caps, or attestation, or
// upgrading the extractor, forces a full read. Credentials, timeouts, and
// concurrency are left out: they never change fact content. The digest is
// one-way, so the cursor carries no URL, key, or id.
func configFingerprint(cfg Config, scopeID string) string {
	document := struct {
		Scheme         string   `json:"scheme"`
		Extractor      string   `json:"extractor"`
		FactSchema     string   `json:"fact_schema"`
		SectionSchema  string   `json:"section_schema"`
		ScopeID        string   `json:"scope_id"`
		BaseURL        string   `json:"base_url"`
		SpaceID        string   `json:"space_id"`
		RootPageID     string   `json:"root_page_id"`
		SpaceKey       string   `json:"space_key"`
		Discover       bool     `json:"discover_spaces"`
		Allowlist      []string `json:"space_allowlist"`
		Denylist       []string `json:"space_denylist"`
		MaxTotalPages  int      `json:"max_total_pages"`
		MaxPageBytes   int      `json:"max_page_bytes"`
		MaxResultBytes int      `json:"max_result_bytes"`
		AllowEmpty     bool     `json:"allow_empty_successor"`
	}{
		Scheme:         "confluence-config-fingerprint-v1",
		Extractor:      ExtractorVersion,
		FactSchema:     SchemaVersion,
		SectionSchema:  SectionSchemaVersion,
		ScopeID:        strings.TrimSpace(scopeID),
		BaseURL:        cfg.BaseURL,
		SpaceID:        cfg.SpaceID,
		RootPageID:     cfg.RootPageID,
		SpaceKey:       cfg.SpaceKey,
		Discover:       cfg.DiscoverSpaces,
		Allowlist:      sortedCopy(cfg.SpaceAllowlist),
		Denylist:       sortedCopy(cfg.SpaceDenylist),
		MaxTotalPages:  cfg.MaxTotalPages,
		MaxPageBytes:   cfg.MaxPageBytes,
		MaxResultBytes: cfg.MaxResultBytes,
		AllowEmpty:     cfg.AllowEmptySuccessor,
	}
	// A struct of strings, ints, and bools always marshals.
	raw, _ := json.Marshal(document)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func sortedCopy(values []string) []string {
	out := slices.Clone(values)
	if out == nil {
		out = []string{}
	}
	slices.Sort(out)
	return out
}
