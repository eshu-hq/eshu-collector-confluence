// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	sdk "github.com/eshu-hq/eshu-sdk/collector"

	"github.com/eshu-hq/eshu-collector-confluence/internal/scopecursor"
)

func runWith(t *testing.T, requestBody string) (scopecursor.WireResult, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	env := getenv(map[string]string{"ESHU_CONFLUENCE_BEARER_TOKEN": secret})
	if err := run(context.Background(), []string{"--sdk-stdio"}, strings.NewReader(requestBody), &stdout, &stderr, env); err != nil {
		t.Fatalf("run() error = %v; stderr = %s", err, stderr.String())
	}
	var wire scopecursor.WireResult
	if err := json.Unmarshal(stdout.Bytes(), &wire); err != nil {
		t.Fatalf("stdout is not a result: %v", err)
	}
	return wire, stdout.String(), stderr.String()
}

// withHostCursor adds the injected host_scope_cursor to a request document.
func withHostCursor(t *testing.T, requestBody string, cursor any) string {
	t.Helper()
	var document map[string]any
	if err := json.Unmarshal([]byte(requestBody), &document); err != nil {
		t.Fatalf("Unmarshal(request) error = %v", err)
	}
	document["config"].(map[string]any)[scopecursor.HostConfigKey] = cursor
	raw, err := json.Marshal(document)
	if err != nil {
		t.Fatalf("Marshal(request) error = %v", err)
	}
	return string(raw)
}

func injected(update *scopecursor.Update) map[string]any {
	metadata := map[string]any{}
	for key, value := range update.Metadata {
		metadata[key] = value
	}
	return map[string]any{
		"cursor_value": update.CursorValue, "watermark_at": update.WatermarkAt,
		"metadata": metadata, "cas_version": 1, "updated_at": "2026-10-01T12:00:00Z",
	}
}

func TestStdioFirstClaimEmitsACursorAndSecondClaimShortCircuits(t *testing.T) {
	t.Parallel()

	server := confluenceStub(t)
	request := requestJSON(t, server.URL)
	first, firstRaw, firstErr := runWith(t, request)
	if first.State != sdk.ResultComplete || first.Cursor == nil || first.Cursor.Hold {
		t.Fatalf("first = %q cursor %+v, want complete with an advancing cursor", first.State, first.Cursor)
	}
	if !strings.Contains(firstErr, `"cursor_decision":"miss"`) {
		t.Errorf("stderr = %q, want a miss decision line", firstErr)
	}
	for _, leak := range []string{secret, server.URL, "Runbook", "docs.example.invalid"} {
		if strings.Contains(firstRaw[strings.Index(firstRaw, `"cursor"`):], leak) {
			t.Errorf("the cursor leaks %q", leak)
		}
	}

	second, _, secondErr := runWith(t, withHostCursor(t, request, injected(first.Cursor)))
	if second.State != sdk.ResultUnchanged || len(second.Facts) != 0 {
		t.Fatalf("second = %q facts %d, want unchanged with zero facts", second.State, len(second.Facts))
	}
	if second.Cursor == nil || second.Cursor.CursorValue != first.Cursor.CursorValue {
		t.Errorf("second cursor = %+v, want the stored digest kept", second.Cursor)
	}
	if !strings.Contains(secondErr, `"cursor_decision":"unchanged"`) {
		t.Errorf("stderr = %q, want an unchanged decision line", secondErr)
	}
}

func TestStdioMalformedHostCursorIsASafeMiss(t *testing.T) {
	t.Parallel()

	server := confluenceStub(t)
	result, _, stderr := runWith(t, withHostCursor(t, requestJSON(t, server.URL), "not-an-object"))
	if result.State != sdk.ResultComplete || len(result.Facts) == 0 {
		t.Fatalf("State = %q facts %d, want a normal full collection", result.State, len(result.Facts))
	}
	if !strings.Contains(stderr, `"cursor_decision":"ignored_invalid"`) || !strings.Contains(stderr, `"reason":"not_object"`) {
		t.Errorf("stderr = %q, want an ignored_invalid not_object decision line", stderr)
	}
}

func TestStdioPartialEmitsUnconfirmedSentinelAndTerminalCarriesNoCursor(t *testing.T) {
	t.Parallel()

	t.Run("partial emits unconfirmed sentinel", func(t *testing.T) {
		t.Parallel()
		mux := http.NewServeMux()
		mux.HandleFunc("/wiki/api/v2/spaces/12345", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"id":"12345","key":"ENG","name":"Engineering"}`))
		})
		mux.HandleFunc("/wiki/api/v2/spaces/12345/pages", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"results":[{"id":"1001","status":"current","title":"A","spaceId":"12345"}],"_links":{}}`))
		})
		mux.HandleFunc("/wiki/api/v2/pages/1001", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) })
		server := httptest.NewServer(mux)
		t.Cleanup(server.Close)
		result, raw, stderr := runWith(t, requestJSON(t, server.URL))
		if result.State != sdk.ResultPartial || result.Cursor == nil || result.Cursor.Hold {
			t.Fatalf("State = %q cursor %+v, want partial with non-hold unconfirmed sentinel", result.State, result.Cursor)
		}
		if !strings.Contains(raw, `"cursor":{"cursor_value":"confluence-unconfirmed"}`) {
			t.Errorf("stdout = %s, want exact unconfirmed sentinel cursor", raw)
		}
		if !strings.Contains(stderr, `"cursor_decision":"advanced"`) || !strings.Contains(stderr, `"reason":"partial"`) {
			t.Errorf("stderr = %q, want an advanced partial decision line", stderr)
		}
	})
	t.Run("terminal bad credentials", func(t *testing.T) {
		t.Parallel()
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnauthorized) }))
		t.Cleanup(server.Close)
		result, raw, _ := runWith(t, requestJSON(t, server.URL))
		if result.State != sdk.ResultTerminal || strings.Contains(raw, `"cursor"`) {
			t.Errorf("State = %q stdout = %s, want terminal with no cursor key", result.State, raw)
		}
	})
}
