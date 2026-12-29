// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package collector

import (
	"context"
	"fmt"
	"time"

	sdk "github.com/eshu-hq/eshu-sdk/collector"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"github.com/eshu-hq/eshu-collector-confluence/internal/scopecursor"
)

// ServiceName is the canonical OpenTelemetry service.name for this collector.
const ServiceName = "eshu-collector-confluence"

// Bounded metric names aligned with manifest.yaml's telemetry.metricsPrefix
// (eshu_dp_confluence_collector_). Every label is enforced through a closed-set
// allowlist so space keys, page titles/bodies, emails, URLs, and credentials
// can never enter metric series.
const (
	MetricClaimsTotal                    = MetricsPrefix + "claims_total"
	MetricClaimDurationSeconds           = MetricsPrefix + "claim_duration_seconds"
	MetricProviderRequestsTotal          = MetricsPrefix + "provider_requests_total"
	MetricProviderRequestDurationSeconds = MetricsPrefix + "provider_request_duration_seconds"
	MetricFactsEmittedTotal              = MetricsPrefix + "facts_emitted_total"
	MetricPagesSkippedTotal              = MetricsPrefix + "pages_skipped_total"
	MetricResultBytes                    = MetricsPrefix + "result_bytes"
)

// Span names emitted by this collector under the host W3C trace context.
const (
	SpanObserve = "confluence.observe"
	SpanFetch   = "confluence.fetch"
)

// Closed-set page skip reasons recorded on MetricPagesSkippedTotal.
const (
	SkipReasonPermissionDenied = "permission_denied"
	SkipReasonOversizePage     = "oversize_page"
	SkipReasonResultBudget     = "result_budget"
	SkipReasonNonCurrent       = "non_current"
	SkipReasonMissingID        = "missing_id"
	SkipReasonNonPage          = "non_page"
)

// Closed-set reason tokens used for canonical stderr logs and refusal spans.
const (
	ReasonInvalidUsage           = "invalid_usage"
	ReasonInvalidFlags           = "invalid_flags"
	ReasonRequestReadFailed      = "request_read_failed"
	ReasonRequestTooLarge        = "request_too_large"
	ReasonRequestDecodeFailed    = "request_decode_failed"
	ReasonRequestTrailingData    = "request_trailing_data"
	ReasonUnsupportedProtocol    = "unsupported_protocol"
	ReasonInvalidClaim           = "invalid_claim"
	ReasonEncodeFailed           = "encode_failed"
	ReasonOTELBootstrapFailed    = "otel_bootstrap_failed"
	ReasonCollectFailed          = "collect_failed"
	ReasonShutdownFailed         = "shutdown_failed"
	ReasonMaxResultBytesExceeded = "max_result_bytes_exceeded"
)

// Explicit histogram bucket boundaries (seconds for durations, bytes for
// encoded result sizes). Never rely on OTEL SDK default millisecond buckets.
var (
	ClaimDurationBuckets           = []float64{0.01, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 120, 300}
	ProviderRequestDurationBuckets = []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30}
	ResultBytesBuckets             = []float64{1024, 4096, 16384, 65536, 262144, 1048576, 2097152, 4194304}
)

// Telemetry holds the bounded OTEL instruments and tracer for one collector
// claim invocation. A nil receiver is a safe no-op.
type Telemetry struct {
	tracer           trace.Tracer
	claims           metric.Int64Counter
	claimDuration    metric.Float64Histogram
	providerReqs     metric.Int64Counter
	providerDuration metric.Float64Histogram
	factsEmitted     metric.Int64Counter
	pagesSkipped     metric.Int64Counter
	resultBytes      metric.Int64Histogram
}

// NewTelemetry creates all bounded Confluence collector OTEL instruments on
// meter and stores tracer for bracketed observe/fetch spans. Either argument
// may be nil to disable that signal independently.
func NewTelemetry(meter metric.Meter, tracer trace.Tracer) (*Telemetry, error) {
	t := &Telemetry{tracer: tracer}
	if meter == nil {
		return t, nil
	}
	var err error
	if t.claims, err = meter.Int64Counter(
		MetricClaimsTotal,
		metric.WithUnit("1"),
		metric.WithDescription("Confluence collector claim invocations by closed state, failure class, and cursor decision."),
	); err != nil {
		return nil, fmt.Errorf("register %s: %w", MetricClaimsTotal, err)
	}
	if t.claimDuration, err = meter.Float64Histogram(
		MetricClaimDurationSeconds,
		metric.WithUnit("s"),
		metric.WithDescription("Wall-clock duration of one Confluence collector claim in seconds."),
		metric.WithExplicitBucketBoundaries(ClaimDurationBuckets...),
	); err != nil {
		return nil, fmt.Errorf("register %s: %w", MetricClaimDurationSeconds, err)
	}
	if t.providerReqs, err = meter.Int64Counter(
		MetricProviderRequestsTotal,
		metric.WithUnit("1"),
		metric.WithDescription("Confluence Cloud REST v2 requests by closed operation and outcome."),
	); err != nil {
		return nil, fmt.Errorf("register %s: %w", MetricProviderRequestsTotal, err)
	}
	if t.providerDuration, err = meter.Float64Histogram(
		MetricProviderRequestDurationSeconds,
		metric.WithUnit("s"),
		metric.WithDescription("Duration of outbound Confluence Cloud REST v2 requests in seconds."),
		metric.WithExplicitBucketBoundaries(ProviderRequestDurationBuckets...),
	); err != nil {
		return nil, fmt.Errorf("register %s: %w", MetricProviderRequestDurationSeconds, err)
	}
	if t.factsEmitted, err = meter.Int64Counter(
		MetricFactsEmittedTotal,
		metric.WithUnit("1"),
		metric.WithDescription("Documentation facts emitted by closed fact kind."),
	); err != nil {
		return nil, fmt.Errorf("register %s: %w", MetricFactsEmittedTotal, err)
	}
	if t.pagesSkipped, err = meter.Int64Counter(
		MetricPagesSkippedTotal,
		metric.WithUnit("1"),
		metric.WithDescription("Confluence pages skipped during snapshot read or assembly by closed reason."),
	); err != nil {
		return nil, fmt.Errorf("register %s: %w", MetricPagesSkippedTotal, err)
	}
	if t.resultBytes, err = meter.Int64Histogram(
		MetricResultBytes,
		metric.WithUnit("By"),
		metric.WithDescription("Pre-telemetry compact JSON payload size of collector results in bytes."),
		metric.WithExplicitBucketBoundaries(ResultBytesBuckets...),
	); err != nil {
		return nil, fmt.Errorf("register %s: %w", MetricResultBytes, err)
	}
	return t, nil
}

// StartObserveSpan begins the top-level confluence.observe span parented to ctx.
func (t *Telemetry) StartObserveSpan(ctx context.Context) (context.Context, trace.Span) {
	if ctx == nil {
		ctx = context.Background()
	}
	if t == nil || t.tracer == nil {
		return ctx, trace.SpanFromContext(ctx)
	}
	return t.tracer.Start(ctx, SpanObserve)
}

// StartFetchSpan begins the confluence.fetch span around upstream Confluence
// probe and snapshot reads.
func (t *Telemetry) StartFetchSpan(ctx context.Context, mode string) (context.Context, trace.Span) {
	if ctx == nil {
		ctx = context.Background()
	}
	if t == nil || t.tracer == nil {
		return ctx, trace.SpanFromContext(ctx)
	}
	return t.tracer.Start(ctx, SpanFetch, trace.WithAttributes(
		attribute.String("confluence.mode", AllowSyncMode(mode)),
	))
}

// RecordClaim records claim count and wall-clock duration using closed-set labels.
func (t *Telemetry) RecordClaim(
	ctx context.Context,
	state sdk.ResultState,
	failureClass string,
	cursorDecision scopecursor.Decision,
	elapsed time.Duration,
) {
	if t == nil {
		return
	}
	mctx := metricContext(ctx)
	safeState := AllowResultState(state)
	safeFailure := AllowFailureClass(failureClass)
	safeCursor := AllowCursorDecision(cursorDecision)
	if t.claims != nil {
		t.claims.Add(mctx, 1, metric.WithAttributes(
			attribute.String("state", safeState),
			attribute.String("failure_class", safeFailure),
			attribute.String("cursor_decision", safeCursor),
		))
	}
	if t.claimDuration != nil {
		secs := elapsed.Seconds()
		if secs < 0 {
			secs = 0
		}
		t.claimDuration.Record(mctx, secs, metric.WithAttributes(
			attribute.String("state", safeState),
		))
	}
}

// RecordProviderRequest records one outbound Confluence API request count and
// duration using closed-set operation and outcome labels.
func (t *Telemetry) RecordProviderRequest(ctx context.Context, operation, outcome string, elapsed time.Duration) {
	if t == nil {
		return
	}
	mctx := metricContext(ctx)
	attrs := metric.WithAttributes(
		attribute.String("operation", AllowOperation(operation)),
		attribute.String("outcome", AllowOutcome(outcome)),
	)
	if t.providerReqs != nil {
		t.providerReqs.Add(mctx, 1, attrs)
	}
	if t.providerDuration != nil {
		secs := elapsed.Seconds()
		if secs < 0 {
			secs = 0
		}
		t.providerDuration.Record(mctx, secs, attrs)
	}
}

// RecordFacts counts emitted facts grouped by closed-set fact_kind.
func (t *Telemetry) RecordFacts(ctx context.Context, facts []sdk.Fact) {
	if t == nil || t.factsEmitted == nil || len(facts) == 0 {
		return
	}
	counts := map[string]int64{}
	for _, fact := range facts {
		counts[AllowFactKind(fact.Kind)]++
	}
	mctx := metricContext(ctx)
	for _, kind := range []string{FactKindSource, FactKindDocument, FactKindSection, FactKindLink, "other"} {
		if n := counts[kind]; n > 0 {
			t.factsEmitted.Add(mctx, n, metric.WithAttributes(attribute.String("fact_kind", kind)))
		}
	}
}

// RecordPagesSkipped increments MetricPagesSkippedTotal by count when positive.
func (t *Telemetry) RecordPagesSkipped(ctx context.Context, reason string, count int) {
	if t == nil || t.pagesSkipped == nil || count <= 0 {
		return
	}
	t.pagesSkipped.Add(metricContext(ctx), int64(count), metric.WithAttributes(
		attribute.String("reason", AllowSkipReason(reason)),
	))
}

// RecordResultBytes observes the pre-telemetry compact JSON payload size of
// the result in bytes.
func (t *Telemetry) RecordResultBytes(ctx context.Context, state sdk.ResultState, byteCount int64) {
	if t == nil || t.resultBytes == nil || byteCount < 0 {
		return
	}
	t.resultBytes.Record(metricContext(ctx), byteCount, metric.WithAttributes(
		attribute.String("state", AllowResultState(state)),
	))
}

func metricContext(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return context.WithoutCancel(ctx)
}

// AllowResultState restricts result state labels to the closed SDK state set.
func AllowResultState(state sdk.ResultState) string {
	switch state {
	case sdk.ResultComplete, sdk.ResultPartial, sdk.ResultUnchanged, sdk.ResultRetryable, sdk.ResultTerminal:
		return string(state)
	default:
		return "unknown"
	}
}

// AllowFailureClass restricts failure_class labels and span statuses to the
// closed set declared in contract.go.
func AllowFailureClass(class string) string {
	switch class {
	case "":
		return "none"
	case FailureInvalidConfig,
		FailureMissingCredentials,
		FailureAuthFailed,
		FailurePermissionDenied,
		FailureRateLimited,
		FailureProviderUnavailable,
		FailureTransport,
		FailureConnectionFailed,
		FailureProviderRejected,
		FailureInvalidResponse,
		FailureResponseTooLarge,
		FailureUntrustedLink,
		FailureDeadline,
		FailureUnsupportedOption,
		FailureInvalidClaim,
		FailureInternal:
		return class
	default:
		return "other"
	}
}

// AllowCursorDecision restricts cursor_decision labels to the closed set.
func AllowCursorDecision(decision scopecursor.Decision) string {
	switch decision {
	case "":
		return "none"
	case scopecursor.DecisionMiss,
		scopecursor.DecisionUnchanged,
		scopecursor.DecisionAdvanced,
		scopecursor.DecisionHeld,
		scopecursor.DecisionIgnoredInvalid,
		scopecursor.DecisionBackstopForced:
		return string(decision)
	default:
		return "other"
	}
}

// AllowCursorReason restricts cursor reason tokens to the closed set.
func AllowCursorReason(reason string) string {
	switch reason {
	case "":
		return ""
	case reasonNoCursor,
		reasonUnconfirmed,
		reasonEmptyCursor,
		reasonGuardMismatch,
		reasonBackstopDue,
		reasonClockSkew,
		reasonNoWatermark,
		reasonProbeModified,
		reasonProbeFailed,
		reasonDigestMatch,
		reasonProbeMatch,
		reasonPartial,
		reasonDegraded,
		scopecursor.InvalidReasonNotObject,
		scopecursor.InvalidReasonDecodeFailed,
		scopecursor.InvalidReasonBoundsExceeded,
		scopecursor.InvalidReasonInvalidTime,
		scopecursor.InvalidReasonInvalidMetadata:
		return reason
	default:
		return "other"
	}
}

// AllowOperation restricts provider operation labels to the closed set.
func AllowOperation(op string) string {
	switch op {
	case "get_space", "list_spaces", "list_pages", "list_page_tree", "fetch_page", probeOperation:
		return op
	default:
		return "unknown"
	}
}

// AllowOutcome restricts provider request outcome labels to the closed set.
func AllowOutcome(outcome string) string {
	switch outcome {
	case "success",
		"permission_denied",
		"rate_limited",
		"retryable_status",
		"transport_error",
		"request_build_error",
		"read_error",
		"response_too_large",
		"decode_error",
		"untrusted_link",
		"1xx", "2xx", "3xx", "4xx", "5xx":
		return outcome
	default:
		return "unknown"
	}
}

// AllowFactKind restricts fact_kind labels to the four declared kinds.
func AllowFactKind(kind string) string {
	switch kind {
	case FactKindSource, FactKindDocument, FactKindSection, FactKindLink:
		return kind
	default:
		return "other"
	}
}

// AllowSkipReason restricts page skip reason labels to the closed set.
func AllowSkipReason(reason string) string {
	switch reason {
	case SkipReasonPermissionDenied,
		SkipReasonOversizePage,
		SkipReasonResultBudget,
		SkipReasonNonCurrent,
		SkipReasonMissingID,
		SkipReasonNonPage:
		return reason
	default:
		return "other"
	}
}

// SyncMode returns the closed-set collection mode label for cfg.
func SyncMode(cfg Config) string {
	switch {
	case cfg.DiscoverSpaces:
		return "discover_spaces"
	case cfg.SpaceID != "":
		return "space"
	case cfg.RootPageID != "":
		return "page_tree"
	default:
		return "unknown"
	}
}

// AllowSyncMode restricts confluence.mode attributes to the closed set.
func AllowSyncMode(mode string) string {
	switch mode {
	case "space", "page_tree", "discover_spaces":
		return mode
	default:
		return "unknown"
	}
}

// AllowFetchOutcome restricts confluence.fetch.outcome attributes to the closed set.
func AllowFetchOutcome(outcome string) string {
	switch outcome {
	case "ok", "probe_unchanged", "error":
		return outcome
	default:
		return "unknown"
	}
}

// AllowRefusalReason restricts refusal and internal telemetry warning reason
// tokens to the closed set.
func AllowRefusalReason(reason string) string {
	switch reason {
	case ReasonInvalidUsage,
		ReasonInvalidFlags,
		ReasonRequestReadFailed,
		ReasonRequestTooLarge,
		ReasonRequestDecodeFailed,
		ReasonRequestTrailingData,
		ReasonUnsupportedProtocol,
		ReasonInvalidClaim,
		ReasonEncodeFailed,
		ReasonOTELBootstrapFailed,
		ReasonCollectFailed,
		ReasonShutdownFailed,
		ReasonMaxResultBytesExceeded:
		return reason
	default:
		return "other"
	}
}
