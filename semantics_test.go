// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package confluence

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	sdk "github.com/eshu-hq/eshu-sdk/collector"
)

func TestCollectDuplicateDeliveryIsByteIdentical(t *testing.T) {
	t.Parallel()

	site := twoPageSite(t)
	cfg := testConfig(site)
	first, err := json.Marshal(collectOnce(t, site, cfg, testClaim()))
	if err != nil {
		t.Fatalf("Marshal(first) error = %v", err)
	}
	for i := 0; i < 3; i++ {
		again, err := json.Marshal(collectOnce(t, site, cfg, testClaim()))
		if err != nil {
			t.Fatalf("Marshal(again) error = %v", err)
		}
		if !bytes.Equal(first, again) {
			t.Fatalf("redelivery %d produced a different result:\n%s\n---\n%s", i, first, again)
		}
	}
}

func TestCollectIsDeterministicAcrossFetchConcurrency(t *testing.T) {
	t.Parallel()

	site := newFakeSite(t)
	for _, id := range []string{"6003", "6001", "6002", "6005", "6004"} {
		site.addPage(samplePage(id, "Page "+id))
	}
	cfg := testConfig(site)
	cfg.FetchConcurrency = 1
	serial, _ := json.Marshal(collectOnce(t, site, cfg, testClaim()))
	cfg.FetchConcurrency = 8
	parallel, _ := json.Marshal(collectOnce(t, site, cfg, testClaim()))
	if !bytes.Equal(serial, parallel) {
		t.Fatalf("worker count changed the result:\n%s\n---\n%s", serial, parallel)
	}
}

func TestFreshnessHintTracksContentNotTime(t *testing.T) {
	t.Parallel()

	site := twoPageSite(t)
	cfg := testConfig(site)
	base := collectOnce(t, site, cfg, testClaim()).Generation.FreshnessHint

	later := testClaim()
	later.GenerationID, later.SourceRunID, later.WorkItemID = "component-generation:next", "component-generation:next", "component-work:next"
	if got := collectOnce(t, site, cfg, later).Generation.FreshnessHint; got != base {
		t.Errorf("hint changed with only the generation id: %q != %q", got, base)
	}

	changes := map[string]func(){
		"page version": func() {
			page := site.pages["1001"]
			page.Version.Number = 2
			site.pages["1001"] = page
		},
		"page body": func() {
			page := site.pages["1001"]
			page.Body.Storage.Value += "<p>more</p>"
			site.pages["1001"] = page
		},
		"page label": func() {
			page := site.pages["1001"]
			page.Labels = labelResults{Results: []Label{{Name: "runbook"}, {Name: "new"}}}
			site.pages["1001"] = page
		},
		"page removed": func() {
			delete(site.pages, "1002")
			site.order = []string{"1001"}
		},
	}
	previous := base
	for name, change := range changes {
		site.mu.Lock()
		change()
		site.mu.Unlock()
		hint := collectOnce(t, site, cfg, testClaim()).Generation.FreshnessHint
		if hint == previous {
			t.Errorf("%s did not change the freshness hint", name)
		}
		previous = hint
	}
}

// TestEmptySuccessorAttestationStampsTrustedDeletion proves the attestation
// the SDK now carries is honored: attestation.allow_empty_successor true
// stamps generation.trusted_deletion on the result (and the empty snapshot
// still collects normally), while absent and false behave the same.
func TestEmptySuccessorAttestationStampsTrustedDeletion(t *testing.T) {
	t.Parallel()

	site := newFakeSite(t)
	request := requestFor(site)
	request.Config["attestation"] = map[string]any{"allow_empty_successor": true}
	handled, err := Handle(t.Context(), request, HandleOptions{Getenv: envFrom(basicEnv), Clock: fixedClock()})
	if err != nil {
		t.Fatalf("Handle() error = %v, want a result the host records", err)
	}
	result := handled.Result
	if result.State != sdk.ResultComplete {
		t.Fatalf("state %q class %q, want complete", result.State, failureClassOf(t, result))
	}
	if !result.Generation.TrustedDeletion {
		t.Error("Generation.TrustedDeletion = false, want the attestation stamped")
	}
	if !reflect.DeepEqual(result.Claim, request.Claim) || result.Generation.ID != request.Claim.GenerationID {
		t.Error("the result must echo the host claim and generation")
	}
	assertHostAccepts(t, result)
	raw, _ := json.Marshal(result)
	if !strings.Contains(string(raw), `"trusted_deletion":true`) {
		t.Errorf("result does not carry trusted_deletion: %s", raw)
	}
}

func TestEmptySuccessorAttestationAbsentAndFalseAreEquivalent(t *testing.T) {
	t.Parallel()

	site := newFakeSite(t)
	run := func(attestation any) []byte {
		request := requestFor(site)
		if attestation != nil {
			request.Config["attestation"] = attestation
		}
		handled, err := Handle(t.Context(), request, HandleOptions{Getenv: envFrom(basicEnv), Clock: fixedClock()})
		if err != nil {
			t.Fatalf("Handle() error = %v", err)
		}
		if handled.Result.State != sdk.ResultComplete {
			t.Fatalf("State = %q, want complete", handled.Result.State)
		}
		raw, _ := json.Marshal(handled.Result)
		return raw
	}
	absent := run(nil)
	explicitFalse := run(map[string]any{"allow_empty_successor": false})
	if !bytes.Equal(absent, explicitFalse) {
		t.Errorf("absent and false differ:\n%s\n---\n%s", absent, explicitFalse)
	}
	if strings.Contains(string(absent), "trusted_deletion") {
		t.Errorf("an empty snapshot carries trusted_deletion: %s", absent)
	}
}

func TestCollectNeverEmitsUnchanged(t *testing.T) {
	t.Parallel()

	site := twoPageSite(t)
	cfg := testConfig(site)
	for i := 0; i < 2; i++ {
		if got := collectOnce(t, site, cfg, testClaim()).State; got == sdk.ResultUnchanged {
			t.Fatalf("run %d emitted unchanged; the host supplies no previous snapshot identity", i)
		}
	}
}
