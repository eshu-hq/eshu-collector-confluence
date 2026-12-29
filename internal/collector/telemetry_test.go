// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package collector

import (
	"context"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	sdk "github.com/eshu-hq/eshu-sdk/collector"
	sdkotel "github.com/eshu-hq/eshu-sdk/otel"
	"go.opentelemetry.io/otel/codes"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/eshu-hq/eshu-collector-confluence/internal/scopecursor"
)

func TestTelemetryAllowlistsEnforceClosedSets(t *testing.T) {
	t.Parallel()

	hostile := "https://user:secret-canary@evil.invalid/spaces/ENG?token=abc"
	if got := AllowResultState(sdk.ResultComplete); got != "complete" {
		t.Errorf("AllowResultState(complete) = %q", got)
	}
	if got := AllowResultState(sdk.ResultState(hostile)); got != "unknown" {
		t.Errorf("AllowResultState(hostile) = %q, want unknown", got)
	}
	if got := AllowFailureClass(""); got != "none" {
		t.Errorf("AllowFailureClass(empty) = %q, want none", got)
	}
	if got := AllowFailureClass(FailureRateLimited); got != FailureRateLimited {
		t.Errorf("AllowFailureClass(rate-limited) = %q", got)
	}
	if got := AllowFailureClass(hostile); got != "other" {
		t.Errorf("AllowFailureClass(hostile) = %q, want other", got)
	}
	if got := AllowCursorDecision(""); got != "none" {
		t.Errorf("AllowCursorDecision(empty) = %q, want none", got)
	}
	if got := AllowCursorDecision(scopecursor.DecisionMiss); got != "miss" {
		t.Errorf("AllowCursorDecision(miss) = %q", got)
	}
	if got := AllowCursorDecision(scopecursor.Decision(hostile)); got != "other" {
		t.Errorf("AllowCursorDecision(hostile) = %q, want other", got)
	}
	if got := AllowCursorReason(""); got != "" {
		t.Errorf("AllowCursorReason(empty) = %q, want empty", got)
	}
	if got := AllowCursorReason(scopecursor.InvalidReasonNotObject); got != scopecursor.InvalidReasonNotObject {
		t.Errorf("AllowCursorReason(not_object) = %q", got)
	}
	if got := AllowCursorReason(hostile); got != "other" {
		t.Errorf("AllowCursorReason(hostile) = %q, want other", got)
	}
	if got := AllowOperation("fetch_page"); got != "fetch_page" {
		t.Errorf("AllowOperation(fetch_page) = %q", got)
	}
	if got := AllowOperation(hostile); got != "unknown" {
		t.Errorf("AllowOperation(hostile) = %q, want unknown", got)
	}
	if got := AllowOutcome("rate_limited"); got != "rate_limited" {
		t.Errorf("AllowOutcome(rate_limited) = %q", got)
	}
	if got := AllowOutcome(hostile); got != "unknown" {
		t.Errorf("AllowOutcome(hostile) = %q, want unknown", got)
	}
	if got := AllowFactKind(FactKindDocument); got != FactKindDocument {
		t.Errorf("AllowFactKind(document) = %q", got)
	}
	if got := AllowFactKind(hostile); got != "other" {
		t.Errorf("AllowFactKind(hostile) = %q, want other", got)
	}
	if got := AllowSkipReason(SkipReasonOversizePage); got != SkipReasonOversizePage {
		t.Errorf("AllowSkipReason(oversize_page) = %q", got)
	}
	if got := AllowSkipReason(SkipReasonNonPage); got != SkipReasonNonPage {
		t.Errorf("AllowSkipReason(non_page) = %q", got)
	}
	if got := AllowSkipReason(hostile); got != "other" {
		t.Errorf("AllowSkipReason(hostile) = %q, want other", got)
	}
	if got := SyncMode(Config{DiscoverSpaces: true}); got != "discover_spaces" {
		t.Errorf("SyncMode(discover) = %q", got)
	}
	if got := SyncMode(Config{SpaceID: "123"}); got != "space" {
		t.Errorf("SyncMode(space) = %q", got)
	}
	if got := SyncMode(Config{RootPageID: "456"}); got != "page_tree" {
		t.Errorf("SyncMode(page_tree) = %q", got)
	}
	if got := SyncMode(Config{}); got != "unknown" {
		t.Errorf("SyncMode(empty) = %q", got)
	}
	if got := AllowSyncMode(hostile); got != "unknown" {
		t.Errorf("AllowSyncMode(hostile) = %q, want unknown", got)
	}
	if got := AllowFetchOutcome("ok"); got != "ok" {
		t.Errorf("AllowFetchOutcome(ok) = %q", got)
	}
	if got := AllowFetchOutcome(hostile); got != "unknown" {
		t.Errorf("AllowFetchOutcome(hostile) = %q, want unknown", got)
	}
	if got := AllowRefusalReason(ReasonUnsupportedProtocol); got != ReasonUnsupportedProtocol {
		t.Errorf("AllowRefusalReason(unsupported_protocol) = %q", got)
	}
	if got := AllowRefusalReason(hostile); got != "other" {
		t.Errorf("AllowRefusalReason(hostile) = %q, want other", got)
	}
}

func TestTelemetryRecordsCountersExplicitBucketsAndSpans(t *testing.T) {
	t.Parallel()

	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { _ = mp.Shutdown(context.Background()) })

	recorder := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })

	tel, err := NewTelemetry(mp.Meter("test"), tp.Tracer("test"))
	if err != nil {
		t.Fatalf("NewTelemetry() error = %v", err)
	}

	site := newFakeSite(t)
	site.addPage(samplePage("1001", "Runbook"))
	oversize := samplePage("1002", "Oversize")
	oversize.Body.Storage.Value = "<p>" + strings.Repeat("x", 2048) + "</p>"
	site.addPage(oversize)
	site.addPage(samplePage("1003", "Denied"))
	site.denied["1003"] = 403

	req := requestFor(site)
	req.Config["limits"] = map[string]any{"max_page_bytes": 512}
	handled, err := Handle(t.Context(), req, HandleOptions{
		Getenv:    envFrom(basicEnv),
		Clock:     fixedClock(),
		Telemetry: tel,
	})
	if err != nil {
		t.Fatalf("Handle() error = %v", err)
	}
	if handled.Result.State != sdk.ResultPartial {
		t.Fatalf("State = %q, want partial", handled.Result.State)
	}

	tel.RecordClaim(t.Context(), handled.Result.State, handled.FailureClass, handled.CursorDecision, 250*time.Millisecond)
	tel.RecordFacts(t.Context(), handled.Result.Facts)
	tel.RecordResultBytes(t.Context(), handled.Result.State, 4096)

	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatalf("reader.Collect() error = %v", err)
	}
	snapshot, err := sdkotel.ConvertResourceMetrics(rm)
	if err != nil {
		t.Fatalf("ConvertResourceMetrics() error = %v", err)
	}
	if snapshot == nil {
		t.Fatal("ConvertResourceMetrics() = nil, want metrics")
	}

	seenCounters := map[string]bool{}
	for _, c := range snapshot.Counters {
		if !strings.HasPrefix(c.Name, MetricsPrefix) {
			t.Errorf("counter %q lacks manifest prefix %q", c.Name, MetricsPrefix)
		}
		seenCounters[c.Name] = true
	}
	for _, want := range []string{
		MetricClaimsTotal,
		MetricProviderRequestsTotal,
		MetricFactsEmittedTotal,
		MetricPagesSkippedTotal,
	} {
		if !seenCounters[want] {
			t.Errorf("missing counter %q in %v", want, seenCounters)
		}
	}

	wantBounds := map[string][]float64{
		MetricClaimDurationSeconds:           ClaimDurationBuckets,
		MetricProviderRequestDurationSeconds: ProviderRequestDurationBuckets,
		MetricResultBytes:                    ResultBytesBuckets,
	}
	seenHist := map[string]bool{}
	for _, h := range snapshot.Histograms {
		if !strings.HasPrefix(h.Name, MetricsPrefix) {
			t.Errorf("histogram %q lacks manifest prefix %q", h.Name, MetricsPrefix)
		}
		seenHist[h.Name] = true
		if want, ok := wantBounds[h.Name]; ok && !reflect.DeepEqual(h.Bounds, want) {
			t.Errorf("histogram %q bounds = %v, want explicit %v", h.Name, h.Bounds, want)
		}
	}
	for name := range wantBounds {
		if !seenHist[name] {
			t.Errorf("missing histogram %q", name)
		}
	}

	spans := recorder.Ended()
	if len(spans) != 1 || spans[0].Name() != SpanFetch {
		t.Fatalf("ended spans = %d, want 1 %s span", len(spans), SpanFetch)
	}
	if spans[0].Status().Code == codes.Error {
		t.Errorf("fetch span status = %v, want non-error", spans[0].Status())
	}
}

func TestTelemetryFetchSpanSetsErrorStatusOnProviderFailure(t *testing.T) {
	t.Parallel()

	recorder := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })

	tel, err := NewTelemetry(nil, tp.Tracer("test"))
	if err != nil {
		t.Fatalf("NewTelemetry() error = %v", err)
	}

	site := twoPageSite(t)
	overrideStatus(site, "/wiki/api/v2/spaces/12345", 401, nil)

	handled, err := Handle(t.Context(), requestFor(site), HandleOptions{
		Getenv:    envFrom(basicEnv),
		Clock:     fixedClock(),
		Telemetry: tel,
	})
	if err != nil {
		t.Fatalf("Handle() error = %v", err)
	}
	if handled.Result.State != sdk.ResultTerminal || handled.FailureClass != FailureAuthFailed {
		t.Fatalf("state=%q failure_class=%q, want terminal auth-failed", handled.Result.State, handled.FailureClass)
	}

	spans := recorder.Ended()
	if len(spans) != 1 || spans[0].Name() != SpanFetch {
		t.Fatalf("ended spans = %d, want 1 %s span", len(spans), SpanFetch)
	}
	if spans[0].Status().Code != codes.Error || spans[0].Status().Description != FailureAuthFailed {
		t.Errorf("fetch span status = (%v, %q), want (Error, %q)", spans[0].Status().Code, spans[0].Status().Description, FailureAuthFailed)
	}
}

func TestTelemetryFetchSpanCoversProbeUnchanged(t *testing.T) {
	t.Parallel()

	recorder := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })

	tel, err := NewTelemetry(nil, tp.Tracer("test"))
	if err != nil {
		t.Fatalf("NewTelemetry() error = %v", err)
	}

	site := twoPageSite(t)
	first, err := Handle(t.Context(), requestFor(site), HandleOptions{
		Getenv:    envFrom(basicEnv),
		Clock:     fixedClock(),
		Telemetry: tel,
	})
	if err != nil || first.Cursor == nil {
		t.Fatalf("first Handle() = %v, cursor = %+v", err, first.Cursor)
	}

	req := requestFor(site)
	req.Config[scopecursor.HostConfigKey] = map[string]any{
		"cursor_value": first.Cursor.CursorValue,
		"watermark_at": first.Cursor.WatermarkAt,
		"metadata":     first.Cursor.Metadata,
		"cas_version":  1,
		"updated_at":   "2026-10-01T12:00:00Z",
	}
	second, err := Handle(t.Context(), req, HandleOptions{
		Getenv:    envFrom(basicEnv),
		Clock:     fixedClock(),
		Telemetry: tel,
	})
	if err != nil || second.Result.State != sdk.ResultUnchanged {
		t.Fatalf("second Handle() = %v state=%q, want unchanged", err, second.Result.State)
	}

	spans := recorder.Ended()
	if len(spans) != 2 {
		t.Fatalf("ended spans = %d, want 2", len(spans))
	}
	var outcome string
	for _, attr := range spans[1].Attributes() {
		if string(attr.Key) == "confluence.fetch.outcome" {
			outcome = attr.Value.AsString()
		}
	}
	if outcome != "probe_unchanged" {
		t.Errorf("second fetch span outcome = %q, want probe_unchanged", outcome)
	}
}

func TestTelemetryNilSafeNoOp(t *testing.T) {
	t.Parallel()

	var nilTel *Telemetry
	ctx, span := nilTel.StartObserveSpan(t.Context())
	span.End()
	_, fspan := nilTel.StartFetchSpan(ctx, "space")
	fspan.End()
	nilTel.RecordClaim(t.Context(), sdk.ResultComplete, "", "", -time.Second)
	nilTel.RecordProviderRequest(t.Context(), "get_space", "success", -time.Second)
	nilTel.RecordFacts(t.Context(), []sdk.Fact{{Kind: FactKindSource}})
	nilTel.RecordPagesSkipped(t.Context(), SkipReasonMissingID, 1)
	nilTel.RecordResultBytes(t.Context(), sdk.ResultComplete, 128)

	emptyTel, err := NewTelemetry(nil, nil)
	if err != nil {
		t.Fatalf("NewTelemetry(nil, nil) error = %v", err)
	}
	_, s := emptyTel.StartObserveSpan(t.Context())
	s.End()
}

type failingReader struct{ err error }

func (f failingReader) Read([]byte) (int, error) { return 0, f.err }

func TestDecodeRequestAndHandleNeverEchoHostileInput(t *testing.T) {
	t.Parallel()

	const canary = "CANARY_RAW_INPUT_LEAK_777"
	if _, err := DecodeRequest(failingReader{err: errors.New("open " + canary)}); !errors.Is(err, ErrRequestRead) || strings.Contains(err.Error(), canary) {
		t.Errorf("DecodeRequest(read err) = %v, want ErrRequestRead without canary", err)
	}
	if _, err := DecodeRequest(strings.NewReader(`{"protocol_version": ` + canary)); !errors.Is(err, ErrRequestDecode) || strings.Contains(err.Error(), canary) {
		t.Errorf("DecodeRequest(bad json) = %v, want ErrRequestDecode without canary", err)
	}
	if _, err := DecodeRequest(strings.NewReader(`{"protocol_version":"x"} ` + canary)); !errors.Is(err, ErrRequestTrailing) || strings.Contains(err.Error(), canary) {
		t.Errorf("DecodeRequest(trailing) = %v, want ErrRequestTrailing without canary", err)
	}
	oversize := io.LimitReader(strings.NewReader(strings.Repeat(canary, (maxRequestBytes/len(canary))+2)), maxRequestBytes+10)
	if _, err := DecodeRequest(oversize); !errors.Is(err, ErrRequestTooLarge) || strings.Contains(err.Error(), canary) {
		t.Errorf("DecodeRequest(oversize) = %v, want ErrRequestTooLarge without canary", err)
	}

	site := twoPageSite(t)
	req := requestFor(site)
	req.ProtocolVersion = canary
	if _, err := Handle(t.Context(), req, HandleOptions{Getenv: envFrom(basicEnv)}); !errors.Is(err, ErrUnsupportedProtocol) || strings.Contains(err.Error(), canary) {
		t.Errorf("Handle(hostile protocol) = %v, want ErrUnsupportedProtocol without canary", err)
	}
}

func TestListPageTreeRecordsDistinctSkipReasons(t *testing.T) {
	t.Parallel()

	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { _ = mp.Shutdown(context.Background()) })

	tel, err := NewTelemetry(mp.Meter("test"), nil)
	if err != nil {
		t.Fatalf("NewTelemetry() error = %v", err)
	}

	site := newFakeSite(t)
	site.addPage(samplePage("1", "Root"))
	site.addPage(samplePage("10", "Current Child"))
	site.addPage(samplePage("11", "Denied Child"))
	site.denied["11"] = http.StatusForbidden

	site.mu.Lock()
	site.override["/wiki/api/v2/pages/1/descendants"] = func(w http.ResponseWriter, _ *http.Request) bool {
		writeJSON(w, map[string]any{
			"results": []map[string]any{
				{"id": "10", "type": "page", "status": "current"},
				{"id": "11", "type": "page", "status": "current"},
				{"id": "", "type": "page", "status": "current"},
				{"id": "   ", "type": "attachment", "status": "archived"},
				{"id": "20", "type": "attachment", "status": "current"},
				{"id": "21", "type": "blogpost", "status": "current"},
				{"id": "22", "type": "folder", "status": "current"},
				{"id": "30", "type": "page", "status": "archived"},
				{"id": "31", "type": "page", "status": "draft"},
			},
			"_links": map[string]string{},
		})
		return true
	}
	site.mu.Unlock()

	req := Request{
		ProtocolVersion: sdk.ProtocolVersionV1Alpha1,
		Claim:           testClaim(),
		Contract:        Contract(),
		Config: map[string]any{"source": map[string]any{
			"base_url":     site.baseURL(),
			"root_page_id": "1",
		}},
	}
	handled, err := Handle(t.Context(), req, HandleOptions{
		Getenv:    envFrom(basicEnv),
		Clock:     fixedClock(),
		Telemetry: tel,
	})
	if err != nil {
		t.Fatalf("Handle() error = %v", err)
	}
	if handled.Result.State != sdk.ResultPartial {
		t.Fatalf("State = %q, want partial", handled.Result.State)
	}
	if got := kindCounts(handled.Result)[FactKindDocument]; got != 2 {
		t.Fatalf("documents = %d, want 2 (root + current child)", got)
	}

	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatalf("reader.Collect() error = %v", err)
	}
	snapshot, err := sdkotel.ConvertResourceMetrics(rm)
	if err != nil {
		t.Fatalf("ConvertResourceMetrics() error = %v", err)
	}

	gotSkips := map[string]float64{}
	for _, c := range snapshot.Counters {
		if c.Name == MetricPagesSkippedTotal {
			gotSkips[c.Labels["reason"]] += c.Value
		}
	}
	wantSkips := map[string]float64{
		SkipReasonMissingID:        2,
		SkipReasonNonPage:          3,
		SkipReasonNonCurrent:       2,
		SkipReasonPermissionDenied: 1,
	}
	if !reflect.DeepEqual(gotSkips, wantSkips) {
		t.Errorf("%s counts = %v, want %v", MetricPagesSkippedTotal, gotSkips, wantSkips)
	}
}
