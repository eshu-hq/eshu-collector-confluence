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

func TestPartialAndTruncatedResultsHoldTheCursor(t *testing.T) {
	t.Parallel()

	t.Run("permission denied page", func(t *testing.T) {
		t.Parallel()
		site := twoPageSite(t)
		site.denied["1002"] = http.StatusForbidden
		result, outcome := collectAt(t, testConfig(site), testNow(), CursorInput{})
		assertHeld(t, result, outcome)
	})
	t.Run("truncated walk", func(t *testing.T) {
		t.Parallel()
		site := twoPageSite(t)
		cfg := testConfig(site)
		cfg.MaxTotalPages = 1
		result, outcome := collectAt(t, cfg, testNow(), CursorInput{})
		assertHeld(t, result, outcome)
	})
	t.Run("hold even with a valid stored cursor", func(t *testing.T) {
		t.Parallel()
		site := twoPageSite(t)
		cfg := testConfig(site)
		_, first := collectAt(t, cfg, testNow(), CursorInput{})
		site.denied["1002"] = http.StatusForbidden
		// Force the full scan with an aged-out cursor.
		result, outcome := collectAt(t, cfg, testNow().Add(7*time.Hour), inputFrom(t, first.Update))
		assertHeld(t, result, outcome)
	})
}

func assertHeld(t *testing.T, result sdk.Result, outcome CursorOutcome) {
	t.Helper()
	if result.State != sdk.ResultPartial {
		t.Fatalf("State = %q, want partial", result.State)
	}
	if outcome.Update == nil || !outcome.Update.Hold {
		t.Fatalf("Update = %+v, want hold", outcome.Update)
	}
	if err := scopecursor.ValidateUpdate(outcome.Update); err != nil {
		t.Errorf("ValidateUpdate(hold) error = %v", err)
	}
	if outcome.Decision != scopecursor.DecisionHeld {
		t.Errorf("Decision = %q, want held", outcome.Decision)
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
