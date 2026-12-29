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

	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/eshu-hq/eshu-collector-confluence/internal/scopecursor"
)

// TestTrap6ZeroLeakCanariesAcrossStderrStdoutMetricsAndSpans verifies Trap 6
// and all privacy/security redaction invariants: secret tokens, user emails,
// space keys, page titles/bodies, URLs, and hostile request/env inputs NEVER
// appear in stderr logs, metric labels, or span attributes, and credentials /
// personal emails NEVER leak into stdout facts.
func TestTrap6ZeroLeakCanariesAcrossStderrStdoutMetricsAndSpans(t *testing.T) {
	t.Parallel()

	const (
		bearerCanary     = "CANARY_BEARER_SECRET_98765"
		basicTokenCanary = "CANARY_BASIC_SECRET_54321"
		emailCanary      = "alice.canary.99@secret-corp.invalid"
		bodyEmailCanary  = "bob.body.canary@secret-corp.invalid"
		inlineURLToken   = "INLINE_URL_TOKEN_CANARY_666"
		spaceKeyCanary   = "SECRETSPACEKEY"
		pageTitleCanary  = "Confidential Runbook Title Canary 777"
		pageBodyCanary   = "SUPER_SECRET_PAGE_BODY_CANARY_888"
		hostileProto     = "CANARY_HOSTILE_PROTO_111"
		hostileOTLPEP    = "https://user:CANARY_OTLP_SECRET_222@bad host/"
		hostileOTLPProto = "CANARY_OTLP_PROTO_333"
		hostileFlag      = "--CANARY_FLAG_444"
		hostileJSON      = `{"protocol_version": CANARY_JSON_555`
	)

	mux := http.NewServeMux()
	writeJSON := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	page := map[string]any{
		"id": "1001", "status": "current", "title": pageTitleCanary, "spaceId": "12345",
		"version": map[string]any{"number": 2, "createdAt": "2026-09-01T10:00:00.000Z"},
		"body": map[string]any{"storage": map[string]any{
			"value":          `<p>` + pageBodyCanary + ` contact ` + bodyEmailCanary + ` <a href="https://docs.example.invalid/x?token=` + inlineURLToken + `">link</a></p>`,
			"representation": "storage",
		}},
		"_links": map[string]any{"webui": "/spaces/" + spaceKeyCanary + "/pages/1001"},
	}
	mux.HandleFunc("/wiki/api/v2/spaces/12345", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"id": "12345", "key": spaceKeyCanary, "name": "Secret Space"})
	})
	mux.HandleFunc("/wiki/api/v2/spaces/12345/pages", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"results": []any{page}, "_links": map[string]any{}})
	})
	mux.HandleFunc("/wiki/api/v2/pages/1001", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, page) })
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	neverInTelemetryOrStderr := []string{
		bearerCanary, basicTokenCanary, emailCanary, bodyEmailCanary, inlineURLToken,
		spaceKeyCanary, pageTitleCanary, pageBodyCanary, server.URL,
		hostileProto, "CANARY_OTLP_SECRET_222", hostileOTLPProto, "CANARY_FLAG_444", "CANARY_JSON_555",
	}
	neverInStdout := []string{
		bearerCanary, basicTokenCanary, emailCanary, bodyEmailCanary, inlineURLToken,
		hostileProto, "CANARY_OTLP_SECRET_222", hostileOTLPProto, "CANARY_FLAG_444", "CANARY_JSON_555",
	}

	assertNoCanaries := func(t *testing.T, label, text string, canaries []string) {
		t.Helper()
		for _, c := range canaries {
			if strings.Contains(text, c) {
				t.Errorf("%s leaked canary %q:\n%s", label, c, text)
			}
		}
	}

	t.Run("success with hostile OTLP env keeps canaries out of stderr metrics spans and secrets out of stdout", func(t *testing.T) {
		t.Parallel()
		recorder := tracetest.NewSpanRecorder()
		var stdout, stderr bytes.Buffer
		env := getenv(map[string]string{
			"ESHU_CONFLUENCE_EMAIL":       emailCanary,
			"ESHU_CONFLUENCE_API_TOKEN":   basicTokenCanary,
			"OTEL_EXPORTER_OTLP_ENDPOINT": hostileOTLPEP,
			"OTEL_EXPORTER_OTLP_PROTOCOL": hostileOTLPProto,
			"TRACEPARENT":                 testTraceparent,
		})
		if err := runStdioWith(context.Background(), strings.NewReader(requestJSON(t, server.URL)), &stdout, &stderr, env, stdioHooks{
			spanProcessor: recorder,
		}); err != nil {
			t.Fatalf("runStdioWith() error = %v", err)
		}
		parseCanonicalStderr(t, stderr.String())
		assertNoCanaries(t, "stderr", stderr.String(), neverInTelemetryOrStderr)
		assertNoCanaries(t, "stdout", stdout.String(), neverInStdout)

		var wire scopecursor.WireResult
		if err := json.Unmarshal(stdout.Bytes(), &wire); err != nil {
			t.Fatalf("Unmarshal(stdout) error = %v", err)
		}
		telJSON, _ := json.Marshal(wire.Telemetry)
		assertNoCanaries(t, "Result.Telemetry", string(telJSON), neverInTelemetryOrStderr)

		spanJSON, _ := json.Marshal(tracetest.SpanStubsFromReadOnlySpans(recorder.Ended()))
		assertNoCanaries(t, "spans", string(spanJSON), neverInTelemetryOrStderr)
	})

	t.Run("refused invocations never echo hostile protocol_version flags or stdin", func(t *testing.T) {
		t.Parallel()
		env := getenv(map[string]string{"ESHU_CONFLUENCE_BEARER_TOKEN": bearerCanary})
		hostileProtoReq := withRequestMutation(t, requestJSON(t, server.URL), func(doc map[string]any) {
			doc["protocol_version"] = hostileProto
		})
		cases := map[string]struct {
			args  []string
			stdin string
		}{
			"hostile protocol_version": {args: []string{"--sdk-stdio"}, stdin: hostileProtoReq},
			"hostile cli flag":         {args: []string{hostileFlag}, stdin: ""},
			"hostile malformed json":   {args: []string{"--sdk-stdio"}, stdin: hostileJSON},
		}
		for name, tc := range cases {
			var stdout, stderr bytes.Buffer
			err := run(context.Background(), tc.args, strings.NewReader(tc.stdin), &stdout, &stderr, env)
			if err == nil {
				t.Errorf("%s: run() error = nil, want refusal", name)
			}
			if stdout.Len() != 0 {
				t.Errorf("%s: stdout non-empty on refusal: %s", name, stdout.String())
			}
			parseCanonicalStderr(t, stderr.String())
			assertNoCanaries(t, name+" stderr", stderr.String(), neverInTelemetryOrStderr)
			assertNoCanaries(t, name+" error", err.Error(), neverInTelemetryOrStderr)
		}
	})
}
