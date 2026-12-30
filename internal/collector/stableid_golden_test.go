// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package collector

import (
	"testing"
	"time"

	sdk "github.com/eshu-hq/eshu-sdk/collector"
	"github.com/eshu-hq/eshu-sdk/factschema/identity"
)

// The golden values below were computed from the in-tree functions
// (docs.SourceStableID, docs.DocumentStableID, docs.SectionStableID,
// docs.LinkStableID, facts.StableID) at eshu-hq/eshu commit ce050339cf. They
// pin byte equivalence with the Eshu core documentation path.
const goldenSourceID = "doc-source:confluence:confluence.example.invalid:12345"

func TestStableKeysMatchInTreeGoldens(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		got  string
		want string
	}{
		{
			"source space",
			identity.StableID(FactKindSource, map[string]any{
				"source_id":     goldenSourceID,
				"source_system": SourceSystem,
				"external_id":   "12345",
			}),
			"479bc25b9f7b65aa087d95cecd091ffeebff5bc2c40f16bd8d830ca815684e73",
		},
		{
			"source page tree",
			identity.StableID(FactKindSource, map[string]any{
				"source_id":     goldenSourceID,
				"source_system": SourceSystem,
				"external_id":   "98765",
			}),
			"bb3aa091f244bcd3a28820c9c64c217be3f6e9f5bfaf6694d208f98afadfaeb4",
		},
		{
			"document",
			identity.StableID(FactKindDocument, map[string]any{
				"source_id":   goldenSourceID,
				"document_id": "doc:confluence:1001",
				"external_id": "1001",
				"revision_id": "3",
			}),
			"cb84504fe61ff3d83c54f04caab663d9e8d3a43857cfdab412e3bb22517ceaec",
		},
		{
			"section",
			identity.StableID(FactKindSection, map[string]any{
				"document_id":    "doc:confluence:1001",
				"revision_id":    "3",
				"section_id":     "body",
				"section_anchor": "body",
				"ordinal_path":   []int{1},
				"text_hash":      "sha256:aa",
				"excerpt_hash":   "sha256:bb",
			}),
			"357c25ac2af4afc390157c1113482e49b3c00b213d0d6e4d937ac89c7e1c863e",
		},
		{
			"section nested ordinal and empty excerpt",
			identity.StableID(FactKindSection, map[string]any{
				"document_id":    "doc:confluence:1001",
				"revision_id":    "3",
				"section_id":     "s2",
				"section_anchor": "a2",
				"ordinal_path":   []int{1, 2},
				"text_hash":      "sha256:cc",
				"excerpt_hash":   "",
			}),
			"51887521cfca9053f32a2c0b29e172efc23f33271d749e70cdf997b3b5176166",
		},
		{
			"link external",
			identity.StableID(FactKindLink, map[string]any{
				"document_id": "doc:confluence:1001",
				"revision_id": "3",
				"section_id":  "body",
				"link_id":     "link:1",
				"target_uri":  "https://docs.example.invalid/a?b=c",
			}),
			"e2a3bce868cad2de9705ef19c0e2f458b7c903309f62c0fa9569756b6367ac62",
		},
		{
			"link reference",
			identity.StableID(FactKindLink, map[string]any{
				"document_id": "doc:confluence:1001",
				"revision_id": "3",
				"section_id":  "body",
				"link_id":     "link:2",
				"target_uri":  "confluence:page:2002",
			}),
			"8db2de552dfa110587f4130059b97986a1709cecea6f65ad9c99fe3e33c6d7a6",
		},
		{
			"generic mixed identity",
			identity.StableID("ParityProbe", map[string]any{
				"when":   time.Date(2026, 10, 1, 12, 30, 0, 123456789, time.FixedZone("x", 3600)),
				"nested": map[string]any{"k": []any{"a", 1, true, map[string]any{"z": nil}}},
				"strs":   []string{"b", "a"},
				"int":    42,
				"uni":    "café ☃ <&>",
				"empty":  "",
			}),
			"11003bd2256f500f2fe413ea183e51877152eeacfafa80afb3511cde707b9051",
		},
	}
	for _, tt := range tests {
		if tt.got != tt.want {
			t.Errorf("%s = %s, want %s", tt.name, tt.got, tt.want)
		}
	}
}

func TestFactBuilderEmitsGoldenStableKeys(t *testing.T) {
	t.Parallel()

	builder := factBuilder{
		claim: sdk.Claim{
			SourceSystem: SourceSystem,
			Scope:        sdk.Scope{ID: goldenSourceID, Kind: "documentation_source"},
			GenerationID: "gen-1",
		},
		cfg: Config{
			BaseURL: "https://confluence.example.invalid/wiki",
			SpaceID: "12345",
		},
		observedAt: time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC),
	}

	sourceFact, err := builder.sourceFact(Space{ID: "12345", Key: "ENG", Name: "Engineering"}, assembled{})
	if err != nil {
		t.Fatalf("sourceFact() error = %v", err)
	}
	const wantSource = "479bc25b9f7b65aa087d95cecd091ffeebff5bc2c40f16bd8d830ca815684e73"
	if sourceFact.StableKey != wantSource {
		t.Errorf("sourceFact StableKey = %s, want %s", sourceFact.StableKey, wantSource)
	}

	page := Page{
		ID:      "1001",
		SpaceID: "12345",
		Title:   "Runbook",
		Status:  "current",
		Version: PageVersion{Number: 3},
		Body: PageBody{
			Storage: BodyRepresentation{
				Representation: "storage",
				Value:          `<p>See <a href="https://docs.example.invalid/a?b=c">docs</a>.</p>`,
			},
		},
	}
	group, err := builder.pageFacts(page, "ENG")
	if err != nil {
		t.Fatalf("pageFacts() error = %v", err)
	}
	var docKey, secKey, linkKey string
	var secPayload map[string]any
	for _, f := range group.facts {
		switch f.Kind {
		case FactKindDocument:
			docKey = f.StableKey
		case FactKindSection:
			secKey = f.StableKey
			secPayload = f.Payload
		case FactKindLink:
			linkKey = f.StableKey
		}
	}
	const wantDoc = "cb84504fe61ff3d83c54f04caab663d9e8d3a43857cfdab412e3bb22517ceaec"
	if docKey != wantDoc {
		t.Errorf("document StableKey = %s, want %s", docKey, wantDoc)
	}
	wantSec := identity.StableID(FactKindSection, map[string]any{
		"document_id":    "doc:confluence:1001",
		"revision_id":    "3",
		"section_id":     "s1",
		"section_anchor": "body",
		"ordinal_path":   []int{1},
		"text_hash":      secPayload["text_hash"],
		"excerpt_hash":   secPayload["excerpt_hash"],
	})
	if secKey != wantSec {
		t.Errorf("section StableKey = %s, want %s", secKey, wantSec)
	}
	wantLink := identity.StableID(FactKindLink, map[string]any{
		"document_id": "doc:confluence:1001",
		"revision_id": "3",
		"section_id":  "s1",
		"link_id":     "link:1",
		"target_uri":  "https://docs.example.invalid/a?b=c",
	})
	if linkKey != wantLink {
		t.Errorf("link StableKey = %s, want %s", linkKey, wantLink)
	}
}

func TestStableKeyChangesWithIdentity(t *testing.T) {
	t.Parallel()

	docKey := func(sourceID, rev string) string {
		return identity.StableID(FactKindDocument, map[string]any{
			"source_id":   sourceID,
			"document_id": "doc:confluence:1001",
			"external_id": "1001",
			"revision_id": rev,
		})
	}
	base := docKey(goldenSourceID, "3")
	if docKey(goldenSourceID, "4") == base {
		t.Fatal("document stable key must change with the revision")
	}
	if docKey(goldenSourceID+"x", "3") == base {
		t.Fatal("document stable key must change with the source")
	}
	if docKey(goldenSourceID, "3") != base {
		t.Fatal("document stable key must be deterministic")
	}
}
