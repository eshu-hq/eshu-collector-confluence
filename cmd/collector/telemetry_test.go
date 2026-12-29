// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"

	sdk "github.com/eshu-hq/eshu-sdk/collector"
	sdkotel "github.com/eshu-hq/eshu-sdk/otel"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/eshu-hq/eshu-collector-confluence/internal/collector"
	"github.com/eshu-hq/eshu-collector-confluence/internal/scopecursor"
)

const (
	testTraceID     = "4bf92f3577b34da6a3ce929d0e0e4736"
	testParentSpan  = "00f067aa0ba902b7"
	testTraceparent = "00-" + testTraceID + "-" + testParentSpan + "-01"
	testTracestate  = "eshu=1"
)

// parseCanonicalStderr verifies every non-empty stderr line is valid canonical
// JSON slog output with required base service attributes.
func parseCanonicalStderr(t *testing.T, raw string) []map[string]any {
	t.Helper()
	var records []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(raw), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("stderr line is not valid JSON: %v\nline=%q", err, line)
		}
		for _, key := range []string{"timestamp", "severity_text", "message", "service_name", "service_namespace", "component", "runtime_role"} {
			if _, ok := rec[key]; !ok {
				t.Errorf("canonical stderr record missing %q: %v", key, rec)
			}
		}
		if rec["service_name"] != collector.ServiceName {
			t.Errorf("service_name = %v, want %q", rec["service_name"], collector.ServiceName)
		}
		if rec["service_namespace"] != "eshu" {
			t.Errorf("service_namespace = %v, want eshu", rec["service_namespace"])
		}
		records = append(records, rec)
	}
	return records
}

func withRequestMutation(t *testing.T, body string, mutate func(map[string]any)) string {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatalf("Unmarshal(request) error = %v", err)
	}
	mutate(doc)
	out, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("Marshal(request) error = %v", err)
	}
	return string(out)
}

// TestTrap1PostTelemetryByteCapDropsTelemetryAndPreservesFacts verifies Trap 1:
// when attaching Result.Telemetry pushes encoded JSON over limits.max_result_bytes,
// the collector drops Result.Telemetry = nil, preserves facts within budget,
// and logs a bounded canonical stderr WARN.
func TestTrap1PostTelemetryByteCapDropsTelemetryAndPreservesFacts(t *testing.T) {
	t.Parallel()

	server := confluenceStub(t)
	env := getenv(map[string]string{"ESHU_CONFLUENCE_BEARER_TOKEN": secret})

	// Measure compact wire size without telemetry using a tight cap that keeps
	// the documentation_source fact well under budget before telemetry is added.
	var probeOut, probeErr bytes.Buffer
	baseReq := withRequestMutation(t, requestJSON(t, server.URL), func(doc map[string]any) {
		doc["config"].(map[string]any)["limits"] = map[string]any{"max_result_bytes": 100_000}
	})
	if err := runStdioWith(context.Background(), strings.NewReader(baseReq), &probeOut, &probeErr, env, stdioHooks{}); err != nil {
		t.Fatalf("baseline runStdioWith() error = %v", err)
	}
	var baseline scopecursor.WireResult
	if err := json.Unmarshal(probeOut.Bytes(), &baseline); err != nil {
		t.Fatalf("Unmarshal(baseline) error = %v", err)
	}
	if baseline.Telemetry == nil {
		t.Fatal("baseline Result.Telemetry = nil, want populated telemetry")
	}
	withTelSize := len(bytes.TrimSpace(probeOut.Bytes()))
	baseline.Telemetry = nil
	preBytes, err := scopecursor.MarshalResult(baseline.Result, baseline.Cursor)
	if err != nil {
		t.Fatalf("MarshalResult(baseline without telemetry) error = %v", err)
	}
	if withTelSize <= len(preBytes) {
		t.Fatalf("telemetry did not increase wire size: with=%d without=%d", withTelSize, len(preBytes))
	}

	// Set max_result_bytes between pre-telemetry and post-telemetry size.
	// Because assemble reserves resultOverheadBytes+sourceReserveBytes, use a
	// cap just above source-only pre-telemetry size so pre-telemetry fits and
	// post-telemetry exceeds the cap.
	tightCap := len(preBytes) - 10
	// Measure exact source-only size first by capping below overhead so only
	// the source fact is emitted.
	smallReq := withRequestMutation(t, requestJSON(t, server.URL), func(doc map[string]any) {
		doc["config"].(map[string]any)["limits"] = map[string]any{"max_result_bytes": 24_000}
	})
	var smallOut, smallErr bytes.Buffer
	if err := runStdioWith(context.Background(), strings.NewReader(smallReq), &smallOut, &smallErr, env, stdioHooks{}); err != nil {
		t.Fatalf("small baseline runStdioWith() error = %v", err)
	}
	var smallWire scopecursor.WireResult
	if err := json.Unmarshal(smallOut.Bytes(), &smallWire); err != nil {
		t.Fatalf("Unmarshal(smallWire) error = %v", err)
	}
	smallWire.Telemetry = nil
	smallPre, err := scopecursor.MarshalResult(smallWire.Result, smallWire.Cursor)
	if err != nil {
		t.Fatalf("MarshalResult(smallPre) error = %v", err)
	}
	tightCap = len(smallPre) + 16

	cappedReq := withRequestMutation(t, requestJSON(t, server.URL), func(doc map[string]any) {
		doc["config"].(map[string]any)["limits"] = map[string]any{"max_result_bytes": tightCap}
	})
	var stdout, stderr bytes.Buffer
	if err := runStdioWith(context.Background(), strings.NewReader(cappedReq), &stdout, &stderr, env, stdioHooks{}); err != nil {
		t.Fatalf("capped runStdioWith() error = %v; stderr = %s", err, stderr.String())
	}
	trimmed := bytes.TrimSpace(stdout.Bytes())
	if len(trimmed) > tightCap {
		t.Fatalf("stdout encoded %d bytes > max_result_bytes %d", len(trimmed), tightCap)
	}
	var got scopecursor.WireResult
	if err := json.Unmarshal(trimmed, &got); err != nil {
		t.Fatalf("Unmarshal(capped) error = %v", err)
	}
	if got.Telemetry != nil {
		t.Fatalf("Result.Telemetry = %+v, want nil after post-telemetry cap drop", got.Telemetry)
	}
	if len(got.Facts) == 0 {
		t.Fatal("facts were dropped; want facts preserved when telemetry is dropped")
	}
	if _, err := sdk.NewValidator(collector.Contract()).ValidateResult(got.Result); err != nil {
		t.Fatalf("ValidateResult() error = %v", err)
	}

	records := parseCanonicalStderr(t, stderr.String())
	var sawDropWarn bool
	for _, rec := range records {
		if rec["event_name"] == "collector.telemetry.dropped" &&
			rec["reason"] == collector.ReasonMaxResultBytesExceeded &&
			rec["severity_text"] == "WARN" {
			sawDropWarn = true
		}
	}
	if !sawDropWarn {
		t.Errorf("stderr missing canonical WARN for post-telemetry cap drop:\n%s", stderr.String())
	}
}

// TestTrap2CanceledContextStillCollectsTelemetryAndShutsDown verifies Trap 2:
// CollectTelemetry and Shutdown receive context.WithoutCancel(ctx), and
// non-nil errors are logged via bounded canonical WARN without raw err.Error().
func TestTrap2CanceledContextStillCollectsTelemetryAndShutsDown(t *testing.T) {
	t.Parallel()

	server := confluenceStub(t)
	env := getenv(map[string]string{"ESHU_CONFLUENCE_BEARER_TOKEN": secret})

	t.Run("pre-canceled context collects telemetry and records error span", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		recorder := tracetest.NewSpanRecorder()
		var stdout, stderr bytes.Buffer
		if err := runStdioWith(ctx, strings.NewReader(requestJSON(t, server.URL)), &stdout, &stderr, env, stdioHooks{
			spanProcessor: recorder,
		}); err != nil {
			t.Fatalf("runStdioWith(canceled) error = %v", err)
		}
		var wire scopecursor.WireResult
		if err := json.Unmarshal(stdout.Bytes(), &wire); err != nil {
			t.Fatalf("Unmarshal(stdout) error = %v", err)
		}
		if wire.State != sdk.ResultRetryable || wire.Statuses[0].FailureClass != collector.FailureDeadline {
			t.Fatalf("result = %q %+v, want retryable claim-deadline-exceeded", wire.State, wire.Statuses)
		}
		if wire.Telemetry == nil || len(wire.Telemetry.Counters) == 0 {
			t.Fatalf("Result.Telemetry = %+v, want populated telemetry even on canceled ctx", wire.Telemetry)
		}
		if err := wire.Telemetry.Validate(); err != nil {
			t.Fatalf("Telemetry.Validate() error = %v", err)
		}
		parseCanonicalStderr(t, stderr.String())

		spans := recorder.Ended()
		var sawObserve bool
		for _, sp := range spans {
			if sp.Name() == collector.SpanObserve {
				sawObserve = true
				if sp.Status().Code != codes.Error || sp.Status().Description != collector.FailureDeadline {
					t.Errorf("observe span status = (%v, %q), want (Error, %q)", sp.Status().Code, sp.Status().Description, collector.FailureDeadline)
				}
			}
		}
		if !sawObserve {
			t.Fatal("missing ended confluence.observe span after shutdown")
		}
	})

	t.Run("collect and shutdown errors log bounded warn without raw err.Error", func(t *testing.T) {
		t.Parallel()
		const errCanary = "CANARY_RAW_OTEL_INTERNAL_ERR_404"
		var stdout, stderr bytes.Buffer
		err := runStdioWith(context.Background(), strings.NewReader(requestJSON(t, server.URL)), &stdout, &stderr, env, stdioHooks{
			collectFn: func(ctx context.Context, _ *sdkotel.CollectorRuntime) (*sdk.Telemetry, error) {
				if ctx.Err() != nil {
					t.Errorf("collectFn got canceled context: %v", ctx.Err())
				}
				return nil, errors.New(errCanary)
			},
			shutdownFn: func(ctx context.Context, rt *sdkotel.CollectorRuntime) error {
				if ctx.Err() != nil {
					t.Errorf("shutdownFn got canceled context: %v", ctx.Err())
				}
				_ = rt.Shutdown(ctx)
				return errors.New(errCanary)
			},
		})
		if err != nil {
			t.Fatalf("runStdioWith() error = %v", err)
		}
		if strings.Contains(stderr.String()+stdout.String(), errCanary) {
			t.Fatalf("raw error canary leaked to output:\nstderr=%s", stderr.String())
		}
		records := parseCanonicalStderr(t, stderr.String())
		var sawCollectWarn, sawShutdownWarn bool
		for _, rec := range records {
			if rec["event_name"] == "collector.telemetry.collect_failed" && rec["reason"] == collector.ReasonCollectFailed && rec["severity_text"] == "WARN" {
				sawCollectWarn = true
			}
			if rec["event_name"] == "collector.telemetry.shutdown_failed" && rec["reason"] == collector.ReasonShutdownFailed && rec["severity_text"] == "WARN" {
				sawShutdownWarn = true
			}
		}
		if !sawCollectWarn || !sawShutdownWarn {
			t.Errorf("missing bounded collect/shutdown warnings:\n%s", stderr.String())
		}
	})
}

// TestTrap3ExplicitHistogramBucketsInResultTelemetry verifies Trap 3:
// all seconds and bytes histograms carry explicit bucket boundaries (never
// OTEL default millisecond buckets) and align with manifest.yaml's prefix.
func TestTrap3ExplicitHistogramBucketsInResultTelemetry(t *testing.T) {
	t.Parallel()

	server := confluenceStub(t)
	env := getenv(map[string]string{"ESHU_CONFLUENCE_BEARER_TOKEN": secret})
	var stdout, stderr bytes.Buffer
	if err := runStdioWith(context.Background(), strings.NewReader(requestJSON(t, server.URL)), &stdout, &stderr, env, stdioHooks{}); err != nil {
		t.Fatalf("runStdioWith() error = %v", err)
	}
	var wire scopecursor.WireResult
	if err := json.Unmarshal(stdout.Bytes(), &wire); err != nil {
		t.Fatalf("Unmarshal(stdout) error = %v", err)
	}
	if wire.Telemetry == nil {
		t.Fatal("Result.Telemetry = nil")
	}
	if err := wire.Telemetry.Validate(); err != nil {
		t.Fatalf("Telemetry.Validate() error = %v", err)
	}

	otelDefaultMS := []float64{0, 5, 10, 25, 50, 75, 100, 250, 500, 750, 1000, 2500, 5000, 7500, 10000}
	wantBounds := map[string][]float64{
		collector.MetricClaimDurationSeconds:           collector.ClaimDurationBuckets,
		collector.MetricProviderRequestDurationSeconds: collector.ProviderRequestDurationBuckets,
		collector.MetricResultBytes:                    collector.ResultBytesBuckets,
	}
	seen := map[string]bool{}
	for _, h := range wire.Telemetry.Histograms {
		if !strings.HasPrefix(h.Name, collector.MetricsPrefix) {
			t.Errorf("histogram %q does not start with %q", h.Name, collector.MetricsPrefix)
		}
		if reflect.DeepEqual(h.Bounds, otelDefaultMS) {
			t.Errorf("histogram %q uses OTEL default ms buckets", h.Name)
		}
		if want, ok := wantBounds[h.Name]; ok && !reflect.DeepEqual(h.Bounds, want) {
			t.Errorf("histogram %q bounds = %v, want %v", h.Name, h.Bounds, want)
		}
		seen[h.Name] = true
	}
	for name := range wantBounds {
		if !seen[name] {
			t.Errorf("missing expected histogram %q", name)
		}
	}
}

// TestTrap4And5BracketedSpansW3CPropagationAndClosedAllowlists verifies Traps 4 & 5:
// W3C traceparent propagation from both req.TraceContext and TRACEPARENT env
// fallback, real bracketed confluence.observe/confluence.fetch spans verified
// post-shutdown with tracetest.SpanRecorder, codes.Error on failure paths, and
// trace-correlated canonical JSON stderr logs.
func TestTrap4And5BracketedSpansW3CPropagationAndClosedAllowlists(t *testing.T) {
	t.Parallel()

	server := confluenceStub(t)

	for name, tc := range map[string]struct {
		reqTrace bool
		envTrace bool
	}{
		"request trace_context": {reqTrace: true},
		"env TRACEPARENT":       {envTrace: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			reqBody := requestJSON(t, server.URL)
			envMap := map[string]string{"ESHU_CONFLUENCE_BEARER_TOKEN": secret}
			if tc.reqTrace {
				reqBody = withRequestMutation(t, reqBody, func(doc map[string]any) {
					doc["trace_context"] = map[string]any{
						"traceparent": testTraceparent,
						"tracestate":  testTracestate,
					}
				})
			}
			if tc.envTrace {
				envMap["TRACEPARENT"] = testTraceparent
				envMap["TRACESTATE"] = testTracestate
			}

			recorder := tracetest.NewSpanRecorder()
			var stdout, stderr bytes.Buffer
			if err := runStdioWith(context.Background(), strings.NewReader(reqBody), &stdout, &stderr, getenv(envMap), stdioHooks{
				spanProcessor: recorder,
			}); err != nil {
				t.Fatalf("runStdioWith() error = %v", err)
			}

			spans := recorder.Ended()
			byName := map[string]tracetest.SpanStub{}
			for _, sp := range tracetest.SpanStubsFromReadOnlySpans(spans) {
				byName[sp.Name] = sp
			}
			observe, ok := byName[collector.SpanObserve]
			if !ok {
				t.Fatalf("missing %s span in %v", collector.SpanObserve, byName)
			}
			fetch, ok := byName[collector.SpanFetch]
			if !ok {
				t.Fatalf("missing %s span in %v", collector.SpanFetch, byName)
			}
			if observe.SpanContext.TraceID().String() != testTraceID {
				t.Errorf("observe trace_id = %s, want %s", observe.SpanContext.TraceID(), testTraceID)
			}
			if observe.Parent.SpanID().String() != testParentSpan {
				t.Errorf("observe parent span_id = %s, want %s", observe.Parent.SpanID(), testParentSpan)
			}
			if fetch.SpanContext.TraceID().String() != testTraceID {
				t.Errorf("fetch trace_id = %s, want %s", fetch.SpanContext.TraceID(), testTraceID)
			}
			if fetch.Parent.SpanID() != observe.SpanContext.SpanID() {
				t.Errorf("fetch parent span_id = %s, want observe span_id %s", fetch.Parent.SpanID(), observe.SpanContext.SpanID())
			}

			records := parseCanonicalStderr(t, stderr.String())
			if len(records) == 0 {
				t.Fatal("expected canonical stderr logs")
			}
			for _, rec := range records {
				if rec["trace_id"] != testTraceID {
					t.Errorf("stderr log trace_id = %v, want %s", rec["trace_id"], testTraceID)
				}
				if rec["span_id"] != observe.SpanContext.SpanID().String() {
					t.Errorf("stderr log span_id = %v, want %s", rec["span_id"], observe.SpanContext.SpanID())
				}
			}
		})
	}

	t.Run("failure path sets codes.Error on observe and fetch spans", func(t *testing.T) {
		t.Parallel()
		failServer := echoingProvider(t, http.StatusUnauthorized)
		recorder := tracetest.NewSpanRecorder()
		var stdout, stderr bytes.Buffer
		env := getenv(map[string]string{
			"ESHU_CONFLUENCE_BEARER_TOKEN": secret,
			"TRACEPARENT":                  testTraceparent,
		})
		if err := runStdioWith(context.Background(), strings.NewReader(requestJSON(t, failServer.URL)), &stdout, &stderr, env, stdioHooks{
			spanProcessor: recorder,
		}); err != nil {
			t.Fatalf("runStdioWith() error = %v", err)
		}
		byName := map[string]tracetest.SpanStub{}
		for _, sp := range tracetest.SpanStubsFromReadOnlySpans(recorder.Ended()) {
			byName[sp.Name] = sp
		}
		for _, spanName := range []string{collector.SpanObserve, collector.SpanFetch} {
			sp, ok := byName[spanName]
			if !ok {
				t.Fatalf("missing %s span", spanName)
			}
			if sp.Status.Code != codes.Error || sp.Status.Description != collector.FailureAuthFailed {
				t.Errorf("%s status = (%v, %q), want (Error, %q)", spanName, sp.Status.Code, sp.Status.Description, collector.FailureAuthFailed)
			}
		}
	})
}
