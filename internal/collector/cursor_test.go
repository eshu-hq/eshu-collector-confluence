// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package collector

import (
	"net/http"
	"strings"
	"testing"
	"time"

	sdk "github.com/eshu-hq/eshu-sdk/collector"

	"github.com/eshu-hq/eshu-collector-confluence/internal/scopecursor"
)

// collectAt runs one cursor-aware claim with the clock at the given time and
// a claim deadline an hour later, so a claim far from testNow is not refused
// for a spent deadline.
func collectAt(t *testing.T, cfg Config, at time.Time, in CursorInput) (sdk.Result, CursorOutcome) {
	t.Helper()
	claim := testClaim()
	claim.Deadline = at.Add(time.Hour)
	collector := &Collector{Config: cfg, Clock: func() time.Time { return at }}
	return collector.CollectWithCursor(t.Context(), claim, in)
}

// inputFrom turns an emitted cursor update into the host-injected state the
// next claim would see.
func inputFrom(t *testing.T, update *scopecursor.Update) CursorInput {
	t.Helper()
	if update == nil || update.Hold {
		t.Fatalf("cursor update = %+v, want an advancing update", update)
	}
	state := scopecursor.State{CursorValue: update.CursorValue, Metadata: update.Metadata}
	if update.WatermarkAt != "" {
		parsed, err := time.Parse(time.RFC3339, update.WatermarkAt)
		if err != nil {
			t.Fatalf("watermark_at %q is not RFC3339: %v", update.WatermarkAt, err)
		}
		state.WatermarkAt = &parsed
	}
	return CursorInput{State: state, Found: true}
}

func probeRequests(site *fakeSite) int {
	return site.requestsMatching("/pages", "sort=-modified-date")
}

// fullScanRequests counts the requests a full space read issues: the
// unsorted page listing and every page detail read.
func fullScanRequests(site *fakeSite) int {
	listings := 0
	for _, request := range site.recorded() {
		if strings.HasSuffix(request.path, "/pages") && !strings.Contains(request.query, "sort=") {
			listings++
		}
	}
	return listings + site.requestsMatching("/api/v2/pages/", "")
}

func assertUnchanged(t *testing.T, result sdk.Result) {
	t.Helper()
	if result.State != sdk.ResultUnchanged {
		t.Fatalf("State = %q, want unchanged", result.State)
	}
	if len(result.Facts) != 0 {
		t.Fatalf("unchanged result carries %d facts, want 0", len(result.Facts))
	}
	if len(result.Statuses) != 1 || result.Statuses[0].Class != sdk.StatusProgress || result.Statuses[0].FactCount != 0 {
		t.Fatalf("Statuses = %+v, want one progress row with fact_count 0", result.Statuses)
	}
	if result.Generation.TrustedDeletion {
		t.Error("an unchanged result must never stamp trusted_deletion")
	}
	assertHostAccepts(t, result)
}

func TestFirstClaimEmitsFullSnapshotAndCursor(t *testing.T) {
	t.Parallel()

	site := twoPageSite(t)
	result, outcome := collectAt(t, testConfig(site), testNow(), CursorInput{})
	if result.State != sdk.ResultComplete || len(result.Facts) == 0 {
		t.Fatalf("State = %q facts = %d, want a complete full emit", result.State, len(result.Facts))
	}
	assertHostAccepts(t, result)
	update := outcome.Update
	if update == nil || update.Hold {
		t.Fatalf("Update = %+v, want an advancing cursor", update)
	}
	if err := scopecursor.ValidateUpdate(update); err != nil {
		t.Fatalf("ValidateUpdate() error = %v", err)
	}
	if update.CursorValue != result.Generation.FreshnessHint || !strings.HasPrefix(update.CursorValue, "sha256:") {
		t.Errorf("cursor_value = %q, want the content digest %q", update.CursorValue, result.Generation.FreshnessHint)
	}
	// probeStart 12:00 minus the 5 minute overlap, rounded down to the minute.
	if update.WatermarkAt != "2026-10-01T11:55:00Z" {
		t.Errorf("watermark_at = %q, want 2026-10-01T11:55:00Z", update.WatermarkAt)
	}
	meta := update.Metadata
	if meta[scopecursor.MetaDigestVersion] != "confluence-cursor-v1" || meta[scopecursor.MetaFullAt] != "2026-10-01T12:00:00Z" {
		t.Errorf("metadata = %v, want digest_version confluence-cursor-v1 and full_at 12:00Z", meta)
	}
	if len(meta[scopecursor.MetaConfigFingerprint]) != 64 {
		t.Errorf("config_fingerprint = %q, want a 64 char SHA-256 hex digest", meta[scopecursor.MetaConfigFingerprint])
	}
	if outcome.Decision != scopecursor.DecisionMiss {
		t.Errorf("Decision = %q, want miss", outcome.Decision)
	}
	if probeRequests(site) != 0 {
		t.Error("a cursor miss must not probe")
	}
}

func TestWatermarkRoundsDownToTheMinute(t *testing.T) {
	t.Parallel()

	site := twoPageSite(t)
	at := time.Date(2026, 10, 1, 12, 7, 41, 500, time.UTC)
	_, outcome := collectAt(t, testConfig(site), at, CursorInput{})
	if outcome.Update.WatermarkAt != "2026-10-01T12:02:00Z" {
		t.Errorf("watermark_at = %q, want 12:02:00Z (12:07:41 minus 5m, truncated)", outcome.Update.WatermarkAt)
	}
}

func TestSecondClaimWithNothingModifiedShortCircuits(t *testing.T) {
	t.Parallel()

	site := twoPageSite(t)
	cfg := testConfig(site)
	_, first := collectAt(t, cfg, testNow(), CursorInput{})
	beforeFull := fullScanRequests(site)

	later := testNow().Add(10 * time.Minute)
	result, outcome := collectAt(t, cfg, later, inputFrom(t, first.Update))
	assertUnchanged(t, result)
	if got := fullScanRequests(site) - beforeFull; got != 0 {
		t.Errorf("an unchanged probe issued %d full-scan requests, want 0", got)
	}
	if got := probeRequests(site); got != 1 {
		t.Errorf("probe requests = %d, want 1", got)
	}
	if outcome.Decision != scopecursor.DecisionUnchanged {
		t.Errorf("Decision = %q, want unchanged", outcome.Decision)
	}
	update := outcome.Update
	if update == nil || update.Hold {
		t.Fatalf("Update = %+v, want the cursor kept alive", update)
	}
	if update.CursorValue != first.Update.CursorValue {
		t.Errorf("cursor_value = %q, want the stored digest kept", update.CursorValue)
	}
	if update.Metadata[scopecursor.MetaFullAt] != first.Update.Metadata[scopecursor.MetaFullAt] {
		t.Errorf("full_at = %q, want the original full reconcile time %q kept", update.Metadata[scopecursor.MetaFullAt], first.Update.Metadata[scopecursor.MetaFullAt])
	}
	if update.WatermarkAt != "2026-10-01T12:05:00Z" {
		t.Errorf("watermark_at = %q, want 12:05:00Z (12:10 minus 5m)", update.WatermarkAt)
	}
	if err := scopecursor.ValidateUpdate(update); err != nil {
		t.Errorf("ValidateUpdate() error = %v", err)
	}
}

func TestModifiedPageForcesFullEmitAndAdvancesCursor(t *testing.T) {
	t.Parallel()

	site := twoPageSite(t)
	cfg := testConfig(site)
	_, first := collectAt(t, cfg, testNow(), CursorInput{})

	edited := samplePage("1002", "Child")
	edited.ParentID = "1001"
	edited.Version = PageVersion{Number: 2, CreatedAt: "2026-10-01T12:03:00.000Z"}
	edited.Body.Storage.Value = `<p>Edited body</p>`
	site.addPage(edited)

	later := testNow().Add(10 * time.Minute)
	result, outcome := collectAt(t, cfg, later, inputFrom(t, first.Update))
	if result.State != sdk.ResultComplete || len(result.Facts) == 0 {
		t.Fatalf("State = %q facts = %d, want a complete full emit", result.State, len(result.Facts))
	}
	assertHostAccepts(t, result)
	if outcome.Decision != scopecursor.DecisionAdvanced {
		t.Errorf("Decision = %q, want advanced", outcome.Decision)
	}
	if outcome.Update.CursorValue == first.Update.CursorValue || outcome.Update.CursorValue != result.Generation.FreshnessHint {
		t.Errorf("cursor_value = %q, want the new digest %q", outcome.Update.CursorValue, result.Generation.FreshnessHint)
	}
	if outcome.Update.Metadata[scopecursor.MetaFullAt] != "2026-10-01T12:10:00Z" {
		t.Errorf("full_at = %q, want the new full reconcile time", outcome.Update.Metadata[scopecursor.MetaFullAt])
	}
}

func TestGuardOrAgeForcesFullEmit(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		mutate     func(cfg *Config, in *CursorInput)
		at         time.Time
		wantReason string
		wantDecide scopecursor.Decision
	}{
		"config fingerprint changed": {
			mutate:     func(cfg *Config, _ *CursorInput) { cfg.MaxTotalPages = 4000 },
			at:         testNow().Add(time.Minute),
			wantReason: "guard_mismatch", wantDecide: scopecursor.DecisionAdvanced,
		},
		"digest version changed": {
			mutate: func(_ *Config, in *CursorInput) {
				in.State.Metadata = scopecursor.NewMetadata(in.State.Metadata[scopecursor.MetaConfigFingerprint], "confluence-cursor-v0", testNow(), nil)
			},
			at:         testNow().Add(time.Minute),
			wantReason: "guard_mismatch", wantDecide: scopecursor.DecisionAdvanced,
		},
		"six hour age cap reached": {
			mutate:     func(*Config, *CursorInput) {},
			at:         testNow().Add(6 * time.Hour),
			wantReason: "backstop_due", wantDecide: scopecursor.DecisionBackstopForced,
		},
		"full_at missing": {
			mutate: func(_ *Config, in *CursorInput) {
				delete(in.State.Metadata, scopecursor.MetaFullAt)
			},
			at:         testNow().Add(time.Minute),
			wantReason: "backstop_due", wantDecide: scopecursor.DecisionBackstopForced,
		},
		"full_at in the future": {
			mutate: func(_ *Config, in *CursorInput) {
				in.State.Metadata[scopecursor.MetaFullAt] = "2030-01-01T00:00:00Z"
			},
			at:         testNow().Add(time.Minute),
			wantReason: "clock_skew", wantDecide: scopecursor.DecisionBackstopForced,
		},
		"full_at in the future with whitespace": {
			mutate: func(_ *Config, in *CursorInput) {
				in.State.Metadata[scopecursor.MetaFullAt] = "  2030-01-01T00:00:00Z  "
			},
			at:         testNow().Add(time.Minute),
			wantReason: "clock_skew", wantDecide: scopecursor.DecisionBackstopForced,
		},
		"unconfirmed sentinel": {
			mutate: func(_ *Config, in *CursorInput) {
				in.State = scopecursor.State{CursorValue: CursorUnconfirmedSentinel}
			},
			at:         testNow().Add(time.Minute),
			wantReason: "unconfirmed", wantDecide: scopecursor.DecisionMiss,
		},
		"empty cursor value": {
			mutate:     func(_ *Config, in *CursorInput) { in.State.CursorValue = "" },
			at:         testNow().Add(time.Minute),
			wantReason: "empty_cursor", wantDecide: scopecursor.DecisionAdvanced,
		},
		"whitespace cursor value": {
			mutate:     func(_ *Config, in *CursorInput) { in.State.CursorValue = "   " },
			at:         testNow().Add(time.Minute),
			wantReason: "empty_cursor", wantDecide: scopecursor.DecisionAdvanced,
		},
		"watermark in the future": {
			mutate: func(_ *Config, in *CursorInput) {
				future := testNow().Add(48 * time.Hour)
				in.State.WatermarkAt = &future
			},
			at:         testNow().Add(time.Minute),
			wantReason: "clock_skew", wantDecide: scopecursor.DecisionAdvanced,
		},
		"watermark absent": {
			mutate:     func(_ *Config, in *CursorInput) { in.State.WatermarkAt = nil },
			at:         testNow().Add(time.Minute),
			wantReason: "no_watermark", wantDecide: scopecursor.DecisionAdvanced,
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			site := twoPageSite(t)
			cfg := testConfig(site)
			_, first := collectAt(t, cfg, testNow(), CursorInput{})
			in := inputFrom(t, first.Update)
			tt.mutate(&cfg, &in)
			before := probeRequests(site)

			result, outcome := collectAt(t, cfg, tt.at, in)
			if result.State != sdk.ResultComplete || len(result.Facts) == 0 {
				t.Fatalf("State = %q facts = %d, want a complete full emit", result.State, len(result.Facts))
			}
			if outcome.Decision != tt.wantDecide || outcome.Reason != tt.wantReason {
				t.Errorf("decision/reason = %q/%q, want %q/%q", outcome.Decision, outcome.Reason, tt.wantDecide, tt.wantReason)
			}
			if probeRequests(site) != before {
				t.Error("a guarded or aged-out cursor must not short-circuit on a probe")
			}
			if outcome.Update == nil || outcome.Update.Hold || outcome.Update.CursorValue != result.Generation.FreshnessHint {
				t.Errorf("Update = %+v, want the cursor re-armed with the new digest", outcome.Update)
			}
		})
	}
}

func TestBackstopFindsADeletedPageThatTheProbeCannotSee(t *testing.T) {
	t.Parallel()

	site := twoPageSite(t)
	cfg := testConfig(site)
	first, firstOutcome := collectAt(t, cfg, testNow(), CursorInput{})
	documents := kindCounts(first)[FactKindDocument]
	if documents != 2 {
		t.Fatalf("setup documents = %d, want 2", documents)
	}

	// Page 1002 is trashed: it leaves the current listing but no remaining
	// page was modified, so the watermark probe cannot see the deletion.
	site.removePage("1002")

	hour := testNow().Add(time.Hour)
	mid, midOutcome := collectAt(t, cfg, hour, inputFrom(t, firstOutcome.Update))
	assertUnchanged(t, mid)

	sixHours := testNow().Add(6 * time.Hour)
	last, lastOutcome := collectAt(t, cfg, sixHours, inputFrom(t, midOutcome.Update))
	if last.State != sdk.ResultComplete {
		t.Fatalf("State = %q, want the backstop to force a complete full emit", last.State)
	}
	if got := kindCounts(last)[FactKindDocument]; got != 1 {
		t.Errorf("documents after the backstop = %d, want 1 (the trashed page is gone)", got)
	}
	if lastOutcome.Decision != scopecursor.DecisionBackstopForced {
		t.Errorf("Decision = %q, want backstop_forced", lastOutcome.Decision)
	}
}

func TestProbeFailureFailsOpenToAFullScan(t *testing.T) {
	t.Parallel()

	tests := map[string]func(http.ResponseWriter, *http.Request) bool{
		"bad request": func(w http.ResponseWriter, r *http.Request) bool {
			return failProbe(w, r, http.StatusBadRequest)
		},
		"not found": func(w http.ResponseWriter, r *http.Request) bool {
			return failProbe(w, r, http.StatusNotFound)
		},
		"gone": func(w http.ResponseWriter, r *http.Request) bool {
			return failProbe(w, r, http.StatusGone)
		},
		"server error": func(w http.ResponseWriter, r *http.Request) bool {
			return failProbe(w, r, http.StatusInternalServerError)
		},
		"garbage body": func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Query().Get("sort") == "" {
				return false
			}
			_, _ = w.Write([]byte("{not json"))
			return true
		},
		"no pages returned": func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Query().Get("sort") == "" {
				return false
			}
			writeJSON(w, map[string]any{"results": []any{}, "_links": map[string]any{}})
			return true
		},
		"no modification time": func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Query().Get("sort") == "" {
				return false
			}
			writeJSON(w, map[string]any{"results": []any{map[string]any{"id": "1001"}}, "_links": map[string]any{}})
			return true
		},
	}
	for name, handler := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			site := twoPageSite(t)
			cfg := testConfig(site)
			_, first := collectAt(t, cfg, testNow(), CursorInput{})
			site.override["/wiki/api/v2/spaces/12345/pages"] = handler
			beforeFull := fullScanRequests(site)

			// Content did not change, so the authoritative scan confirms the
			// stored digest and the claim still ends unchanged.
			result, outcome := collectAt(t, cfg, testNow().Add(10*time.Minute), inputFrom(t, first.Update))
			assertUnchanged(t, result)
			if fullScanRequests(site) == beforeFull {
				t.Error("a failed probe must fall back to the full scan")
			}
			if outcome.Update == nil || outcome.Update.Metadata[scopecursor.MetaFullAt] != "2026-10-01T12:10:00Z" {
				t.Errorf("Update = %+v, want full_at refreshed by the full scan", outcome.Update)
			}
		})
	}
}

func failProbe(w http.ResponseWriter, r *http.Request, status int) bool {
	if r.URL.Query().Get("sort") == "" {
		return false
	}
	http.Error(w, "probe refused", status)
	return true
}

func TestFullScanWithChangedDigestEmitsWhenProbeFailsOpen(t *testing.T) {
	t.Parallel()

	site := twoPageSite(t)
	cfg := testConfig(site)
	_, first := collectAt(t, cfg, testNow(), CursorInput{})
	site.removePage("1002")
	site.override["/wiki/api/v2/spaces/12345/pages"] = func(w http.ResponseWriter, r *http.Request) bool {
		return failProbe(w, r, http.StatusGone)
	}
	result, outcome := collectAt(t, cfg, testNow().Add(10*time.Minute), inputFrom(t, first.Update))
	if result.State != sdk.ResultComplete || kindCounts(result)[FactKindDocument] != 1 {
		t.Fatalf("State = %q documents = %d, want a complete emit of the one remaining page", result.State, kindCounts(result)[FactKindDocument])
	}
	if outcome.Decision != scopecursor.DecisionAdvanced {
		t.Errorf("Decision = %q, want advanced", outcome.Decision)
	}
}

func TestFullAtOfTrimsWhitespace(t *testing.T) {
	t.Parallel()

	site := twoPageSite(t)
	cfg := testConfig(site)
	_, first := collectAt(t, cfg, testNow(), CursorInput{})
	in := inputFrom(t, first.Update)
	in.State.Metadata = map[string]string{
		scopecursor.MetaConfigFingerprint: first.Update.Metadata[scopecursor.MetaConfigFingerprint],
		scopecursor.MetaDigestVersion:     first.Update.Metadata[scopecursor.MetaDigestVersion],
		scopecursor.MetaFullAt:            "  " + first.Update.Metadata[scopecursor.MetaFullAt] + "  ",
	}

	result, outcome := collectAt(t, cfg, testNow().Add(10*time.Minute), in)
	assertUnchanged(t, result)
	if outcome.Update == nil || outcome.Update.Metadata[scopecursor.MetaFullAt] != first.Update.Metadata[scopecursor.MetaFullAt] {
		t.Errorf("full_at = %+v, want %q preserved", outcome.Update, first.Update.Metadata[scopecursor.MetaFullAt])
	}
}
