// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package collector

import (
	"net/http"
	"testing"
	"time"

	sdk "github.com/eshu-hq/eshu-sdk/collector"

	"github.com/eshu-hq/eshu-collector-confluence/internal/scopecursor"
)

func TestPartialAndTruncatedResultsEmitUnconfirmedSentinel(t *testing.T) {
	t.Parallel()

	t.Run("permission denied page", func(t *testing.T) {
		t.Parallel()
		site := twoPageSite(t)
		site.denied["1002"] = http.StatusForbidden
		result, outcome := collectAt(t, testConfig(site), testNow(), CursorInput{})
		assertUnconfirmedSentinel(t, sdk.ResultPartial, reasonPartial, result, outcome)
	})
	t.Run("truncated walk", func(t *testing.T) {
		t.Parallel()
		site := twoPageSite(t)
		cfg := testConfig(site)
		cfg.MaxTotalPages = 1
		result, outcome := collectAt(t, cfg, testNow(), CursorInput{})
		assertUnconfirmedSentinel(t, sdk.ResultPartial, reasonPartial, result, outcome)
	})
	t.Run("unconfirmed sentinel even with a valid stored cursor", func(t *testing.T) {
		t.Parallel()
		site := twoPageSite(t)
		cfg := testConfig(site)
		_, first := collectAt(t, cfg, testNow(), CursorInput{})
		site.denied["1002"] = http.StatusForbidden
		// Force the full scan with an aged-out cursor.
		result, outcome := collectAt(t, cfg, testNow().Add(7*time.Hour), inputFrom(t, first.Update))
		assertUnconfirmedSentinel(t, sdk.ResultPartial, reasonPartial, result, outcome)
	})
	t.Run("degraded complete result emits unconfirmed sentinel", func(t *testing.T) {
		t.Parallel()
		claim := testClaim()
		now := testNow()
		cases := map[string]sdk.Status{
			"warning status class": {Class: sdk.StatusWarning, FactCount: 1},
			"partial status flag":  {Class: sdk.StatusComplete, Partial: true, FactCount: 1},
			"nonzero warnings":     {Class: sdk.StatusComplete, WarningCount: 1, FactCount: 1},
		}
		for name, status := range cases {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				res := base(claim, sdk.ResultComplete, now)
				res.Generation.FreshnessHint = "sha256:abc"
				res.Statuses = []sdk.Status{status}
				plan := cursorPlan{fingerprint: "fp", resume: true, decision: scopecursor.DecisionAdvanced}
				state := scopecursor.State{CursorValue: "sha256:abc"}
				got, outcome := afterFullRead(claim, now, now, plan, state, res, reasonProbeModified)
				assertUnconfirmedSentinel(t, sdk.ResultComplete, reasonDegraded, got, outcome)
			})
		}
	})
}

func assertUnconfirmedSentinel(t *testing.T, wantState sdk.ResultState, wantReason string, result sdk.Result, outcome CursorOutcome) {
	t.Helper()
	if result.State != wantState {
		t.Fatalf("State = %q, want %q", result.State, wantState)
	}
	update := outcome.Update
	if update == nil || update.Hold {
		t.Fatalf("Update = %+v, want non-hold unconfirmed sentinel", update)
	}
	if update.CursorValue != CursorUnconfirmedSentinel {
		t.Errorf("cursor_value = %q, want %q", update.CursorValue, CursorUnconfirmedSentinel)
	}
	if update.ETag != "" || update.Serial != "" || update.WatermarkAt != "" || len(update.Metadata) != 0 {
		t.Errorf("Update = %+v, want etag, serial, watermark_at, and metadata all empty", update)
	}
	if err := scopecursor.ValidateUpdate(update); err != nil {
		t.Errorf("ValidateUpdate(sentinel) error = %v", err)
	}
	if outcome.Decision != scopecursor.DecisionAdvanced || outcome.Reason != wantReason {
		t.Errorf("decision/reason = %q/%q, want %q/%q", outcome.Decision, outcome.Reason, scopecursor.DecisionAdvanced, wantReason)
	}
}

func TestRetryableAndTerminalResultsNeverCarryACursor(t *testing.T) {
	t.Parallel()

	t.Run("retryable provider outage", func(t *testing.T) {
		t.Parallel()
		site := twoPageSite(t)
		site.override["/wiki/api/v2/spaces/12345"] = func(w http.ResponseWriter, _ *http.Request) bool {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return true
		}
		result, outcome := collectAt(t, testConfig(site), testNow(), CursorInput{})
		assertNoCursor(t, sdk.ResultRetryable, result, outcome)
	})
	t.Run("terminal unauthorized", func(t *testing.T) {
		t.Parallel()
		site := twoPageSite(t)
		site.override["/wiki/api/v2/spaces/12345"] = func(w http.ResponseWriter, _ *http.Request) bool {
			http.Error(w, "no", http.StatusUnauthorized)
			return true
		}
		result, outcome := collectAt(t, testConfig(site), testNow(), CursorInput{})
		assertNoCursor(t, sdk.ResultTerminal, result, outcome)
	})
	t.Run("terminal wrong claim even with a stored cursor", func(t *testing.T) {
		t.Parallel()
		site := twoPageSite(t)
		cfg := testConfig(site)
		_, first := collectAt(t, cfg, testNow(), CursorInput{})
		claim := testClaim()
		claim.CollectorKind = "other"
		collector := &Collector{Config: cfg, Clock: fixedClock()}
		result, outcome := collector.CollectWithCursor(t.Context(), claim, inputFrom(t, first.Update))
		assertNoCursor(t, sdk.ResultTerminal, result, outcome)
	})
}

func assertNoCursor(t *testing.T, want sdk.ResultState, result sdk.Result, outcome CursorOutcome) {
	t.Helper()
	if result.State != want {
		t.Fatalf("State = %q, want %q", result.State, want)
	}
	if outcome.Update != nil || outcome.Decision != "" {
		t.Errorf("outcome = %+v, want no cursor and no decision on a %s result", outcome, want)
	}
	if _, err := scopecursor.MarshalResult(result, outcome.Update); err != nil {
		t.Errorf("MarshalResult() error = %v", err)
	}
}

func TestPageTreeModeSkipsTheProbeButStillConfirmsByDigest(t *testing.T) {
	t.Parallel()

	site := twoPageSite(t)
	cfg := testConfig(site)
	cfg.SpaceID = ""
	cfg.RootPageID = "1001"
	_, first := collectAt(t, cfg, testNow(), CursorInput{})
	result, outcome := collectAt(t, cfg, testNow().Add(10*time.Minute), inputFrom(t, first.Update))
	assertUnchanged(t, result)
	if probeRequests(site) != 0 {
		t.Error("page-tree mode has no modified-since probe")
	}
	if outcome.Decision != scopecursor.DecisionUnchanged {
		t.Errorf("Decision = %q, want unchanged", outcome.Decision)
	}
}

func TestDiscoverModeSkipsTheProbe(t *testing.T) {
	t.Parallel()

	site := twoPageSite(t)
	cfg := testConfig(site)
	cfg.SpaceID = ""
	cfg.DiscoverSpaces = true
	_, first := collectAt(t, cfg, testNow(), CursorInput{})
	result, _ := collectAt(t, cfg, testNow().Add(10*time.Minute), inputFrom(t, first.Update))
	assertUnchanged(t, result)
	if probeRequests(site) != 0 {
		t.Error("discovery mode must not probe: a new space would be invisible to it")
	}
}

func TestContentDigestIgnoresTheClock(t *testing.T) {
	t.Parallel()

	site := twoPageSite(t)
	cfg := testConfig(site)
	a, _ := collectAt(t, cfg, testNow(), CursorInput{})
	b, _ := collectAt(t, cfg, testNow().Add(26*time.Hour), CursorInput{})
	if a.Generation.FreshnessHint != b.Generation.FreshnessHint {
		t.Errorf("digest changed with the clock: %q vs %q", a.Generation.FreshnessHint, b.Generation.FreshnessHint)
	}
}

func TestCollectKeepsItsPlainFullScanContract(t *testing.T) {
	t.Parallel()

	site := twoPageSite(t)
	collector := &Collector{Config: testConfig(site), Clock: fixedClock()}
	result := collector.Collect(t.Context(), testClaim())
	if result.State != sdk.ResultComplete || len(result.Facts) == 0 {
		t.Fatalf("State = %q facts = %d, want the unchanged full-scan behavior", result.State, len(result.Facts))
	}
	if probeRequests(site) != 0 {
		t.Error("Collect must not probe")
	}
}

// applyHostCursor models core Eshu's CompareAndAdvanceCursorQuery / Hold
// persistence: hold keeps the prior stored cursor intact, while any non-hold
// update replaces cursor_value, watermark_at, and metadata in full.
func applyHostCursor(t *testing.T, prev CursorInput, update *scopecursor.Update) CursorInput {
	t.Helper()
	if update == nil || update.Hold {
		return prev
	}
	return inputFrom(t, update)
}

func TestPartialUnconfirmedSentinelPreventsStaleUnchanged(t *testing.T) {
	t.Parallel()

	site := twoPageSite(t)
	cfg := testConfig(site)
	t1 := testNow()

	// Claim 1: clean full read of A (pages 1001 and 1002).
	claim1, out1 := collectAt(t, cfg, t1, CursorInput{})
	if claim1.State != sdk.ResultComplete || kindCounts(claim1)[FactKindDocument] != 2 {
		t.Fatalf("claim1 = %q docs=%d, want complete with 2 documents", claim1.State, kindCounts(claim1)[FactKindDocument])
	}
	stored := applyHostCursor(t, CursorInput{}, out1.Update)

	// Claim 2: full scan runs while page 1002 is temporarily forbidden,
	// committing partial snapshot B (1 document) that overwrites active_generation_id.
	site.override["/wiki/api/v2/spaces/12345/pages"] = func(w http.ResponseWriter, r *http.Request) bool {
		return failProbe(w, r, http.StatusServiceUnavailable)
	}
	site.denied["1002"] = http.StatusForbidden
	t2 := t1.Add(10 * time.Minute)
	claim2, out2 := collectAt(t, cfg, t2, stored)
	if claim2.State != sdk.ResultPartial || kindCounts(claim2)[FactKindDocument] != 1 {
		t.Fatalf("claim2 = %q docs=%d, want partial with 1 document", claim2.State, kindCounts(claim2)[FactKindDocument])
	}
	stored = applyHostCursor(t, stored, out2.Update)

	// Claim 3: transient faults clear and A is readable again, with no page
	// modified since t1 and t3 still well inside the 6-hour backstop window.
	// Claim 3 must skip the modified-date probe, read and commit A in full,
	// and never emit unchanged against Claim 1's stale cursor.
	delete(site.override, "/wiki/api/v2/spaces/12345/pages")
	delete(site.denied, "1002")
	probesBefore := probeRequests(site)
	t3 := t1.Add(20 * time.Minute)
	claim3, out3 := collectAt(t, cfg, t3, stored)
	if got := probeRequests(site) - probesBefore; got != 0 {
		t.Errorf("claim3 issued %d modified-date probe requests, want 0", got)
	}
	if claim3.State != sdk.ResultComplete {
		t.Fatalf("claim3 State = %q, want complete (must not emit unchanged)", claim3.State)
	}
	if got := kindCounts(claim3)[FactKindDocument]; got != 2 {
		t.Errorf("claim3 documents = %d, want 2 (full snapshot A restored)", got)
	}
	if claim3.Generation.FreshnessHint != claim1.Generation.FreshnessHint {
		t.Errorf("claim3 digest = %q, want %q", claim3.Generation.FreshnessHint, claim1.Generation.FreshnessHint)
	}
	if out3.Update == nil || out3.Update.Hold || out3.Update.CursorValue != claim1.Generation.FreshnessHint {
		t.Errorf("claim3 Update = %+v, want cursor re-armed with digest(A)", out3.Update)
	}
	if out3.Update.Metadata[scopecursor.MetaFullAt] != t3.Format(time.RFC3339) {
		t.Errorf("claim3 full_at = %q, want %q", out3.Update.Metadata[scopecursor.MetaFullAt], t3.Format(time.RFC3339))
	}
}

func TestStoredSentinelNeverProbesOrMatchesUnchanged(t *testing.T) {
	t.Parallel()

	t.Run("consecutive partial claims stay unconfirmed and skip probe", func(t *testing.T) {
		t.Parallel()
		site := twoPageSite(t)
		cfg := testConfig(site)
		t1 := testNow()

		// Claim 1: partial read emits unconfirmed sentinel.
		site.denied["1002"] = http.StatusForbidden
		claim1, out1 := collectAt(t, cfg, t1, CursorInput{})
		assertUnconfirmedSentinel(t, sdk.ResultPartial, reasonPartial, claim1, out1)
		stored := applyHostCursor(t, CursorInput{}, out1.Update)

		// Claim 2: still partial with stored sentinel must skip probe, stay partial,
		// emit sentinel again, and never match as unchanged.
		probesBefore := probeRequests(site)
		claim2, out2 := collectAt(t, cfg, t1.Add(10*time.Minute), stored)
		if got := probeRequests(site) - probesBefore; got != 0 {
			t.Errorf("claim2 issued %d probe requests, want 0", got)
		}
		assertUnconfirmedSentinel(t, sdk.ResultPartial, reasonPartial, claim2, out2)
	})

	t.Run("sentinel with stale watermark and metadata still cannot probe or resume", func(t *testing.T) {
		t.Parallel()
		site := twoPageSite(t)
		cfg := testConfig(site)
		t1 := testNow()
		_, first := collectAt(t, cfg, t1, CursorInput{})
		poisoned := inputFrom(t, first.Update)
		poisoned.State.CursorValue = CursorUnconfirmedSentinel

		probesBefore := probeRequests(site)
		result, outcome := collectAt(t, cfg, t1.Add(10*time.Minute), poisoned)
		if got := probeRequests(site) - probesBefore; got != 0 {
			t.Errorf("poisoned sentinel issued %d probe requests, want 0", got)
		}
		if result.State != sdk.ResultComplete || kindCounts(result)[FactKindDocument] != 2 {
			t.Fatalf("State = %q docs=%d, want complete with 2 documents", result.State, kindCounts(result)[FactKindDocument])
		}
		if outcome.Decision != scopecursor.DecisionMiss || outcome.Reason != reasonUnconfirmed {
			t.Errorf("decision/reason = %q/%q, want miss/unconfirmed", outcome.Decision, outcome.Reason)
		}
	})

	t.Run("page-tree mode clean partial clean restores A without digest unchanged", func(t *testing.T) {
		t.Parallel()
		site := twoPageSite(t)
		cfg := testConfig(site)
		cfg.SpaceID = ""
		cfg.RootPageID = "1001"
		t1 := testNow()

		claim1, out1 := collectAt(t, cfg, t1, CursorInput{})
		stored := applyHostCursor(t, CursorInput{}, out1.Update)

		site.denied["1002"] = http.StatusForbidden
		claim2, out2 := collectAt(t, cfg, t1.Add(10*time.Minute), stored)
		assertUnconfirmedSentinel(t, sdk.ResultPartial, reasonPartial, claim2, out2)
		stored = applyHostCursor(t, stored, out2.Update)

		delete(site.denied, "1002")
		claim3, out3 := collectAt(t, cfg, t1.Add(20*time.Minute), stored)
		if claim3.State != sdk.ResultComplete || kindCounts(claim3)[FactKindDocument] != 2 {
			t.Fatalf("claim3 = %q docs=%d, want complete with 2 documents", claim3.State, kindCounts(claim3)[FactKindDocument])
		}
		if out3.Update == nil || out3.Update.CursorValue != claim1.Generation.FreshnessHint {
			t.Errorf("claim3 Update = %+v, want cursor re-armed with digest(A)", out3.Update)
		}
	})
}
