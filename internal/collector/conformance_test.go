// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package collector

import (
	"encoding/json"
	"strings"
	"testing"

	sdk "github.com/eshu-hq/eshu-sdk/collector"
	"github.com/eshu-hq/eshu-sdk/collector/conformance"
	"github.com/eshu-hq/eshu-sdk/factschema/fixturepack"
)

func payloadSchemas(t *testing.T) map[string]json.RawMessage {
	t.Helper()
	schemas := map[string]json.RawMessage{}
	for _, kind := range []string{FactKindSource, FactKindDocument, FactKindSection, FactKindLink} {
		raw, ok := fixturepack.SchemaFor(kind)
		if !ok {
			t.Fatalf("fixturepack has no schema for %s", kind)
		}
		schemas[kind] = raw
	}
	return schemas
}

func allConformanceFixtures(t *testing.T) []sdk.Result {
	t.Helper()
	var results []sdk.Result
	for _, name := range []string{"complete", "partial", "truncated", "empty", "retryable", "terminal"} {
		results = append(results, loadConformanceFixture(t, name))
	}
	return results
}

// hostChecks runs what the extension host runs on every result before it
// commits facts: the SDK contract validator built from the manifest's declared
// facts, then the manifest's payload schemas. It is the part of conformance
// that applies to a producer of core-owned kinds.
func hostChecks(t *testing.T, manifest conformance.Manifest, result sdk.Result) error {
	t.Helper()
	if _, err := sdk.NewValidator(manifest.Contract()).ValidateResult(result); err != nil {
		return err
	}
	return conformance.ValidatePayloadSchemas(payloadSchemas(t), result)
}

// TestFixturesPassTheHostChecks proves every committed result fixture passes
// the contract validator derived from manifest.yaml and the payload schemas the
// manifest references, using only the published SDK modules.
func TestFixturesPassTheHostChecks(t *testing.T) {
	t.Parallel()

	manifest := loadManifest(t)
	for name, fixture := range map[string]sdk.Result{
		"complete": loadConformanceFixture(t, "complete"), "partial": loadConformanceFixture(t, "partial"),
		"truncated": loadConformanceFixture(t, "truncated"), "empty": loadConformanceFixture(t, "empty"),
		"retryable": loadConformanceFixture(t, "retryable"), "terminal": loadConformanceFixture(t, "terminal"),
	} {
		if err := hostChecks(t, manifest, fixture); err != nil {
			t.Errorf("%s fixture rejected: %v", name, err)
		}
	}
}

func conformanceCoreContext(t *testing.T) (conformance.Manifest, *conformance.CoreFactContext, []string, map[string]json.RawMessage) {
	t.Helper()

	manifest := loadManifest(t)
	manifest.Spec.ConsumerContracts.Reducer.Phases = []string{conformance.SourceEvidenceOnlyReducerPhase}
	schemas := payloadSchemas(t)

	reserved := make([]string, 0, len(manifest.Spec.EmittedFacts))
	auths := make([]conformance.CoreFactAuthorization, 0, len(manifest.Spec.EmittedFacts))
	for _, family := range manifest.Spec.EmittedFacts {
		reserved = append(reserved, family.Kind)
		auths = append(auths, conformance.CoreFactAuthorization{
			Kind:             family.Kind,
			Emissions:        []conformance.CoreFactEmission{{CollectorKind: CollectorKind, SchemaVersions: family.SchemaVersions}},
			ReducerPhases:    []string{conformance.SourceEvidenceOnlyReducerPhase},
			PayloadSchemaRef: family.PayloadSchemaRef,
		})
	}
	coreFacts := &conformance.CoreFactContext{
		ComponentID:      manifest.Metadata.ID,
		ComponentVersion: manifest.Metadata.Version,
		Facts:            auths,
	}
	return manifest, coreFacts, reserved, schemas
}

func collectAllConformanceFixtures(t *testing.T) []sdk.Result {
	t.Helper()
	order := []string{"complete", "partial", "truncated", "empty", "retryable", "terminal"}
	results := make([]sdk.Result, 0, len(order))
	for _, name := range order {
		results = append(results, collectConformanceResult(t, conformanceScenarios[name]))
	}
	return results
}

// TestConformanceRunPassesOverHTTPFixtures proves real Collect() results driven
// through a deterministic local httptest server pass conformance.Run(ModeFixture)
// with host-authorized CoreFacts, ReservedFactKinds, and fixturepack payload
// schemas across all four documentation fact kinds.
func TestConformanceRunPassesOverHTTPFixtures(t *testing.T) {
	t.Parallel()

	manifest, coreFacts, reserved, schemas := conformanceCoreContext(t)
	fixtures := collectAllConformanceFixtures(t)
	report := conformance.Run(conformance.Request{
		Manifest:          manifest,
		Fixtures:          fixtures,
		Mode:              conformance.ModeFixture,
		ReservedFactKinds: reserved,
		CoreFacts:         coreFacts,
		PayloadSchemas:    schemas,
	})
	if !report.OK() {
		t.Fatalf("conformance.Run findings = %+v, want passed", report.Findings)
	}

	seenKinds := map[string]bool{}
	for _, fixture := range fixtures {
		for _, fact := range fixture.Facts {
			seenKinds[fact.Kind] = true
		}
	}
	for _, wantKind := range []string{FactKindSource, FactKindDocument, FactKindSection, FactKindLink} {
		if !seenKinds[wantKind] {
			t.Errorf("conformance fixtures did not exercise fact kind %q", wantKind)
		}
	}

	// Fail-closed negative check: without CoreFacts, host-owned core kinds are rejected.
	ungranted := conformance.Run(conformance.Request{
		Manifest:          manifest,
		Fixtures:          fixtures,
		Mode:              conformance.ModeFixture,
		ReservedFactKinds: reserved,
		PayloadSchemas:    schemas,
	})
	if ungranted.OK() {
		t.Fatal("conformance.Run without CoreFacts passed, want manifest_invalid rejection")
	}
}

func TestConformanceFixturesCoverEveryResultState(t *testing.T) {
	t.Parallel()

	states := map[sdk.ResultState]bool{}
	for _, fixture := range allConformanceFixtures(t) {
		states[fixture.State] = true
	}
	for _, want := range []sdk.ResultState{sdk.ResultComplete, sdk.ResultPartial, sdk.ResultRetryable, sdk.ResultTerminal} {
		if !states[want] {
			t.Errorf("no committed fixture for state %q", want)
		}
	}
	if states[sdk.ResultUnchanged] {
		t.Error("a fixture claims unchanged; this collector never emits it")
	}
}

// TestConformanceEmptySpaceIsAnAuthoritativeSnapshot proves an empty space
// emits a complete snapshot with just the source fact, which retires stale
// evidence; the core store's successor guard, not an unchanged result,
// protects against an accidental empty read.
func TestConformanceEmptySpaceIsAnAuthoritativeSnapshot(t *testing.T) {
	t.Parallel()

	empty := loadConformanceFixture(t, "empty")
	if empty.State != sdk.ResultComplete || len(empty.Facts) != 1 || empty.Facts[0].Kind != FactKindSource {
		t.Fatalf("empty fixture = %q with %d facts, want complete with the source fact", empty.State, len(empty.Facts))
	}
	if empty.Generation.FreshnessHint == "" {
		t.Error("empty fixture has no freshness hint")
	}
}

func TestHostChecksRejectBrokenResults(t *testing.T) {
	t.Parallel()

	manifest := loadManifest(t)
	clone := func() sdk.Result {
		raw, _ := json.Marshal(loadConformanceFixture(t, "complete"))
		var out sdk.Result
		_ = json.Unmarshal(raw, &out)
		return out
	}
	tests := map[string]struct {
		mutate func(*sdk.Result)
		want   string
	}{
		"unsupported protocol":           {func(r *sdk.Result) { r.ProtocolVersion = "collector-sdk/v9alpha9" }, "protocol_version"},
		"undeclared kind":                {func(r *sdk.Result) { r.Facts[0].Kind = "documentation_claim_candidate" }, "not declared"},
		"undeclared schema":              {func(r *sdk.Result) { r.Facts[1].SchemaVersion = "2.0.0" }, "not declared"},
		"generation mismatch":            {func(r *sdk.Result) { r.Facts[0].SourceRef.GenerationID = "other" }, "generation"},
		"scope mismatch":                 {func(r *sdk.Result) { r.Facts[0].SourceRef.ScopeID = "other" }, "scope"},
		"credential in uri":              {func(r *sdk.Result) { r.Facts[0].SourceRef.URI = "https://user:pw@example.invalid/x" }, "credentials"},
		"sensitive payload key":          {func(r *sdk.Result) { r.Facts[0].Payload["api_token"] = "x" }, "sensitive"},
		"payload missing required field": {func(r *sdk.Result) { delete(r.Facts[1].Payload, "document_id") }, "document_id"},
		"unchanged with facts":           {func(r *sdk.Result) { r.State = sdk.ResultUnchanged }, "must not include facts"},
	}
	for name, tt := range tests {
		fixture := clone()
		tt.mutate(&fixture)
		err := hostChecks(t, manifest, fixture)
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: error = %v, want containing %q", name, err, tt.want)
		}
	}
}
