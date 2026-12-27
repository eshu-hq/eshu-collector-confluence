// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package collector

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"
)

func probeClient(t *testing.T, site *fakeSite) *HTTPClient {
	t.Helper()
	client, err := NewHTTPClient(HTTPClientConfig{BaseURL: site.baseURL(), Credentials: Credentials{Email: "bot@example.invalid", APIToken: canaryToken}})
	if err != nil {
		t.Fatalf("NewHTTPClient() error = %v", err)
	}
	return client
}

func TestProbeModifiedSinceComparesTheNewestPageToTheWatermark(t *testing.T) {
	t.Parallel()

	site := twoPageSite(t) // both pages last modified 2026-09-01T10:00Z
	client := probeClient(t, site)
	tests := map[string]struct {
		since time.Time
		want  bool
	}{
		"watermark after the newest page":  {since: time.Date(2026, 9, 1, 10, 1, 0, 0, time.UTC), want: false},
		"watermark exactly at the newest":  {since: time.Date(2026, 9, 1, 10, 0, 0, 0, time.UTC), want: true},
		"watermark before the newest page": {since: time.Date(2026, 8, 31, 0, 0, 0, 0, time.UTC), want: true},
	}
	for name, tt := range tests {
		got, err := client.ProbeModifiedSince(t.Context(), site.space.ID, tt.since)
		if err != nil || got != tt.want {
			t.Errorf("%s: modified = %v err = %v, want %v", name, got, err, tt.want)
		}
	}
	if got := site.requestsMatching("/pages", "sort=-modified-date"); got != len(tests) {
		t.Errorf("probe requests = %d, want one per call", got)
	}
	if got := site.requestsMatching("/pages", "limit=1"); got != len(tests) {
		t.Errorf("probe requests with limit=1 = %d, want every probe bounded to one record", got)
	}
}

func TestProbeModifiedSinceReportsUnsupportedAndErrors(t *testing.T) {
	t.Parallel()

	t.Run("empty space is unsupported not unchanged", func(t *testing.T) {
		t.Parallel()
		site := newFakeSite(t)
		_, err := probeClient(t, site).ProbeModifiedSince(t.Context(), site.space.ID, testNow())
		if !errors.Is(err, ErrProbeUnsupported) {
			t.Errorf("err = %v, want ErrProbeUnsupported", err)
		}
	})
	t.Run("missing timestamp", func(t *testing.T) {
		t.Parallel()
		site := twoPageSite(t)
		site.override["/wiki/api/v2/spaces/12345/pages"] = func(w http.ResponseWriter, _ *http.Request) bool {
			writeJSON(w, map[string]any{"results": []any{map[string]any{"id": "1", "version": map[string]any{"createdAt": "not a time"}}}})
			return true
		}
		_, err := probeClient(t, site).ProbeModifiedSince(t.Context(), site.space.ID, testNow())
		if !errors.Is(err, ErrProbeUnsupported) {
			t.Errorf("err = %v, want ErrProbeUnsupported", err)
		}
	})
	t.Run("provider refusal", func(t *testing.T) {
		t.Parallel()
		site := twoPageSite(t)
		site.override["/wiki/api/v2/spaces/12345/pages"] = func(w http.ResponseWriter, _ *http.Request) bool {
			http.Error(w, "gone", http.StatusGone)
			return true
		}
		if _, err := probeClient(t, site).ProbeModifiedSince(t.Context(), site.space.ID, testNow()); err == nil {
			t.Error("err = nil, want the provider refusal surfaced to the caller")
		}
	})
	t.Run("canceled context", func(t *testing.T) {
		t.Parallel()
		site := twoPageSite(t)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := probeClient(t, site).ProbeModifiedSince(ctx, site.space.ID, testNow()); !errors.Is(err, context.Canceled) {
			t.Errorf("err = %v, want context.Canceled", err)
		}
	})
}

func TestProbeRequestsCountUnderTheirOwnOperation(t *testing.T) {
	t.Parallel()

	site := twoPageSite(t)
	client := probeClient(t, site)
	if _, err := client.ProbeModifiedSince(t.Context(), site.space.ID, testNow()); err != nil {
		t.Fatalf("ProbeModifiedSince() error = %v", err)
	}
	counts := client.stats.snapshot()
	if counts["probe_modified/success"] != 1 || counts["list_pages/success"] != 0 {
		t.Errorf("requests = %v, want the probe counted apart from the full listing", counts)
	}
}

// bareClient is a Client with no probe capability.
type bareClient struct{ Client }

func TestCollectorWithoutAProbeCapableClientFallsBackToTheFullScan(t *testing.T) {
	t.Parallel()

	site := twoPageSite(t)
	cfg := testConfig(site)
	inner, err := NewHTTPClient(HTTPClientConfig{BaseURL: site.baseURL(), Credentials: cfg.Credentials})
	if err != nil {
		t.Fatalf("NewHTTPClient() error = %v", err)
	}
	collector := &Collector{Config: cfg, Client: bareClient{Client: inner}, Clock: fixedClock()}
	_, first := collector.CollectWithCursor(t.Context(), testClaim(), CursorInput{})
	later := &Collector{Config: cfg, Client: bareClient{Client: inner}, Clock: func() time.Time { return testNow().Add(time.Minute) }}
	result, _ := later.CollectWithCursor(t.Context(), testClaim(), inputFrom(t, first.Update))
	assertUnchanged(t, result)
	if probeRequests(site) != 0 {
		t.Error("a client without ProbeModifiedSince must not be probed")
	}
}
