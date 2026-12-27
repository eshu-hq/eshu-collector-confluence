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

func handleAt(t *testing.T, request Request, at time.Time) Handled {
	t.Helper()
	request.Claim.Deadline = at.Add(time.Hour)
	handled, err := Handle(t.Context(), request, HandleOptions{Getenv: envFrom(basicEnv), Clock: func() time.Time { return at }})
	if err != nil {
		t.Fatalf("Handle() error = %v", err)
	}
	return handled
}

// hostCursorFrom builds the host_scope_cursor config value the extension host
// would inject for an emitted update.
func hostCursorFrom(update *scopecursor.Update) map[string]any {
	metadata := map[string]any{}
	for key, value := range update.Metadata {
		metadata[key] = value
	}
	return map[string]any{
		"cursor_value": update.CursorValue,
		"watermark_at": update.WatermarkAt,
		"metadata":     metadata,
		"cas_version":  float64(3),
		"updated_at":   "2026-10-01T12:00:01Z",
	}
}

func TestHandleToleratesAValidHostCursorAndShortCircuits(t *testing.T) {
	t.Parallel()

	site := twoPageSite(t)
	first := handleAt(t, requestFor(site), testNow())
	if first.Result.State != sdk.ResultComplete || first.Cursor == nil || first.CursorDecision != scopecursor.DecisionMiss {
		t.Fatalf("first = state %q cursor %+v decision %q, want complete with a cursor and miss", first.Result.State, first.Cursor, first.CursorDecision)
	}

	request := requestFor(site)
	request.Config[scopecursor.HostConfigKey] = hostCursorFrom(first.Cursor)
	second := handleAt(t, request, testNow().Add(10*time.Minute))
	assertUnchanged(t, second.Result)
	if second.CursorDecision != scopecursor.DecisionUnchanged || second.Cursor == nil {
		t.Errorf("decision %q cursor %+v, want unchanged with a refreshed cursor", second.CursorDecision, second.Cursor)
	}
}

func TestHandleTreatsAMalformedHostCursorAsAMiss(t *testing.T) {
	t.Parallel()

	oversized := hostCursorFrom(&scopecursor.Update{CursorValue: "x", Metadata: map[string]string{}})
	oversized["cursor_value"] = string(make([]byte, scopecursor.MaxCursorValueBytes+1))
	tests := map[string]struct {
		value  any
		reason string
	}{
		"not an object":     {value: "garbage", reason: scopecursor.InvalidReasonNotObject},
		"unknown field":     {value: map[string]any{"surprise": 1}, reason: scopecursor.InvalidReasonDecodeFailed},
		"oversized value":   {value: oversized, reason: scopecursor.InvalidReasonBoundsExceeded},
		"bad timestamp":     {value: map[string]any{"watermark_at": "yesterday"}, reason: scopecursor.InvalidReasonInvalidTime},
		"too much metadata": {value: map[string]any{"metadata": tooMuchMetadata()}, reason: scopecursor.InvalidReasonInvalidMetadata},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			site := twoPageSite(t)
			request := requestFor(site)
			request.Config[scopecursor.HostConfigKey] = tt.value
			handled := handleAt(t, request, testNow())
			if handled.Result.State != sdk.ResultComplete || len(handled.Result.Facts) == 0 {
				t.Fatalf("State = %q facts = %d, want a normal full collection, never terminal", handled.Result.State, len(handled.Result.Facts))
			}
			if handled.CursorDecision != scopecursor.DecisionIgnoredInvalid || handled.CursorReason != tt.reason {
				t.Errorf("decision/reason = %q/%q, want ignored_invalid/%q", handled.CursorDecision, handled.CursorReason, tt.reason)
			}
			if handled.Cursor == nil || handled.Cursor.Hold {
				t.Errorf("Cursor = %+v, want a fresh advancing cursor after the safe miss", handled.Cursor)
			}
		})
	}
}

func tooMuchMetadata() map[string]any {
	metadata := map[string]any{}
	for i := 0; i < scopecursor.MaxMetadataEntries+1; i++ {
		metadata[string(rune('a'+i))] = "v"
	}
	return metadata
}

func TestHandleNeverEmitsACursorOnFailureResults(t *testing.T) {
	t.Parallel()

	site := twoPageSite(t)
	first := handleAt(t, requestFor(site), testNow())

	t.Run("terminal bad config", func(t *testing.T) {
		t.Parallel()
		request := requestFor(site)
		request.Config["source"].(map[string]any)["space_ids"] = "1,2"
		request.Config[scopecursor.HostConfigKey] = hostCursorFrom(first.Cursor)
		handled := handleAt(t, request, testNow())
		if handled.Result.State != sdk.ResultTerminal || handled.Cursor != nil || handled.CursorDecision != "" {
			t.Errorf("state %q cursor %+v decision %q, want terminal with no cursor", handled.Result.State, handled.Cursor, handled.CursorDecision)
		}
	})
	t.Run("terminal bad config with a malformed cursor still logs the ignore", func(t *testing.T) {
		t.Parallel()
		request := requestFor(site)
		request.Config["source"].(map[string]any)["space_ids"] = "1,2"
		request.Config[scopecursor.HostConfigKey] = "garbage"
		handled := handleAt(t, request, testNow())
		if handled.Cursor != nil {
			t.Errorf("Cursor = %+v, want none on a terminal result", handled.Cursor)
		}
	})
	t.Run("retryable outage", func(t *testing.T) {
		t.Parallel()
		down := twoPageSite(t)
		down.override["/wiki/api/v2/spaces/12345"] = func(w http.ResponseWriter, _ *http.Request) bool {
			w.WriteHeader(503)
			return true
		}
		request := requestFor(down)
		request.Config[scopecursor.HostConfigKey] = hostCursorFrom(first.Cursor)
		handled := handleAt(t, request, testNow().Add(time.Minute))
		if handled.Result.State != sdk.ResultRetryable || handled.Cursor != nil {
			t.Errorf("state %q cursor %+v, want retryable with no cursor", handled.Result.State, handled.Cursor)
		}
	})
}

func TestHandleDoesNotMutateTheCallersConfig(t *testing.T) {
	t.Parallel()

	site := twoPageSite(t)
	request := requestFor(site)
	request.Config[scopecursor.HostConfigKey] = "garbage"
	handleAt(t, request, testNow())
	if _, still := request.Config[scopecursor.HostConfigKey]; !still {
		t.Error("Handle mutated the request config")
	}
}
