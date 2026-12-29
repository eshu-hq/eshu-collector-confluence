// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"

	sdk "github.com/eshu-hq/eshu-sdk/collector"
	sdkseed "github.com/eshu-hq/eshu-sdk/collector/seed"
	sdkotel "github.com/eshu-hq/eshu-sdk/otel"
	"github.com/eshu-hq/eshu-sdk/runtimecontract/telemetrycontract"
	"github.com/go-logr/logr"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"

	confluence "github.com/eshu-hq/eshu-collector-confluence"
	"github.com/eshu-hq/eshu-collector-confluence/internal/collector"
	"github.com/eshu-hq/eshu-collector-confluence/internal/scopecursor"
)

var otelGlobalSilenceOnce sync.Once

// installSilentOTELGlobals silences internal OTEL error and logr output so
// exporter or SDK diagnostics can never echo raw URLs, tokens, or request
// input onto stderr or stdout.
func installSilentOTELGlobals() {
	otelGlobalSilenceOnce.Do(func() {
		otel.SetErrorHandler(otel.ErrorHandlerFunc(func(error) {}))
		otel.SetLogger(logr.Discard())
	})
}

func main() {
	if err := run(context.Background(), os.Args[1:], os.Stdin, os.Stdout, os.Stderr, os.Getenv); err != nil {
		if len(os.Args) > 1 && os.Args[1] == "seed" {
			fmt.Fprintf(os.Stderr, "collector: %v\n", err)
		}
		os.Exit(1)
	}
}

func run(
	ctx context.Context,
	args []string,
	stdin io.Reader,
	stdout io.Writer,
	stderr io.Writer,
	getenv func(string) string,
) error {
	if len(args) > 0 && args[0] == "seed" {
		return runSeed(args[1:], stdout, getenv)
	}
	flags := flag.NewFlagSet("collector", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	sdkStdio := flags.Bool("sdk-stdio", false, "read one collector SDK host request from stdin and write one result to stdout")
	if err := flags.Parse(args); err != nil {
		logRefusal(ctx, stderr, collector.ReasonInvalidFlags)
		return errors.New(collector.ReasonInvalidFlags)
	}
	if !*sdkStdio {
		logRefusal(ctx, stderr, collector.ReasonInvalidUsage)
		return errors.New(collector.ReasonInvalidUsage)
	}
	return runStdioWith(ctx, stdin, stdout, stderr, getenv, stdioHooks{})
}

// runSeed implements `collector seed --dest DIR [--image-ref REF]`: it stages
// this binary and the embedded component manifest into DIR through the shared
// SDK seed command, stamping --image-ref (or COLLECTOR_IMAGE_REF) into the
// manifest artifact image.
func runSeed(args []string, stdout io.Writer, getenv func(string) string) error {
	self, err := os.Executable()
	if err != nil {
		return fmt.Errorf("seed: locate binary: %w", err)
	}
	return sdkseed.Run(args, stdout, getenv, self, confluence.ManifestYAML)
}

type stdioHooks struct {
	spanProcessor sdktrace.SpanProcessor
	collectFn     func(context.Context, *sdkotel.CollectorRuntime) (*sdk.Telemetry, error)
	shutdownFn    func(context.Context, *sdkotel.CollectorRuntime) error
}

// runStdioWith serves one collector-sdk/v1alpha1 claim. Stdout receives only
// one compact JSON Result document (with optional additive cursor and
// telemetry); stderr receives canonical trace-correlated JSON slog records
// carrying only closed-set attributes and counts.
func runStdioWith(
	ctx context.Context,
	stdin io.Reader,
	stdout io.Writer,
	stderr io.Writer,
	getenv func(string) string,
	hooks stdioHooks,
) error {
	installSilentOTELGlobals()
	if ctx == nil {
		ctx = context.Background()
	}

	request, err := collector.DecodeRequest(stdin)
	if err != nil {
		reason := decodeErrorReason(err)
		logRefusal(ctx, stderr, reason)
		return errors.New(reason)
	}

	sdkReq := sdk.Request{
		ProtocolVersion: request.ProtocolVersion,
		Claim:           request.Claim,
		Contract:        request.Contract,
		Config:          request.Config,
		TraceContext:    resolveTraceContext(request.TraceContext, getenv),
	}
	bootCfg := sdkotel.CollectorConfig{
		ServiceName:            collector.ServiceName,
		ServiceNamespace:       telemetrycontract.DefaultServiceNamespace,
		Component:              "collector",
		RuntimeRole:            "collector",
		LogWriter:              stderr,
		OTLPEndpoint:           envValue(getenv, "OTEL_EXPORTER_OTLP_ENDPOINT"),
		OTLPProtocol:           sdkotel.OTLPProtocol(envValue(getenv, "OTEL_EXPORTER_OTLP_PROTOCOL")),
		OTLPInsecure:           strings.EqualFold(envValue(getenv, "OTEL_EXPORTER_OTLP_INSECURE"), "true"),
		DisableGlobalProviders: true,
	}

	tracedCtx, rt, fallbackCloser := bootstrapRuntime(ctx, bootCfg, sdkReq, stderr)
	if hooks.spanProcessor != nil && rt.TracerProvider != nil {
		rt.TracerProvider.RegisterSpanProcessor(hooks.spanProcessor)
	}

	tel, telErr := collector.NewTelemetry(rt.Meter(""), rt.Tracer(""))
	if telErr != nil {
		rt.Logger.WarnContext(
			context.WithoutCancel(tracedCtx),
			"collector telemetry instrument registration failed",
			telemetrycontract.EventAttr("collector.telemetry.init_failed"),
			slog.String("reason", collector.ReasonOTELBootstrapFailed),
		)
	}

	observeCtx, observeSpan := tel.StartObserveSpan(tracedCtx)
	noCancelCtx := context.WithoutCancel(observeCtx)
	startedAt := time.Now()

	handled, err := collector.Handle(observeCtx, request, collector.HandleOptions{
		Getenv:    getenv,
		Telemetry: tel,
	})
	if err != nil {
		reason := handleErrorReason(err)
		observeSpan.SetAttributes(attribute.String("confluence.refusal_reason", reason))
		observeSpan.SetStatus(codes.Error, reason)
		observeSpan.End()
		rt.Logger.ErrorContext(
			noCancelCtx,
			"collector invocation refused",
			telemetrycontract.EventAttr("collector.invocation.refused"),
			slog.String("reason", reason),
		)
		finishShutdown(ctx, noCancelCtx, rt, fallbackCloser, hooks.shutdownFn)
		return errors.New(reason)
	}

	elapsed := time.Since(startedAt)
	state := collector.AllowResultState(handled.Result.State)
	failClass := collector.AllowFailureClass(handled.FailureClass)
	warningCount, retryAfterSec := statusSummary(handled.Result.Statuses)

	observeSpan.SetAttributes(
		attribute.String("confluence.mode", collector.AllowSyncMode(handled.Mode)),
		attribute.String("confluence.state", state),
		attribute.String("confluence.failure_class", failClass),
		attribute.String("confluence.cursor_decision", collector.AllowCursorDecision(handled.CursorDecision)),
		attribute.Int("confluence.fact_count", len(handled.Result.Facts)),
		attribute.Int("confluence.warning_count", warningCount),
	)
	if handled.Result.State == sdk.ResultRetryable || handled.Result.State == sdk.ResultTerminal {
		observeSpan.SetStatus(codes.Error, failClass)
	}
	observeSpan.End()

	prePayload, err := scopecursor.MarshalResult(handled.Result, handled.Cursor)
	if err != nil {
		rt.Logger.ErrorContext(
			noCancelCtx,
			"collector result encode failed",
			telemetrycontract.EventAttr("collector.result.encode_failed"),
			slog.String("reason", collector.ReasonEncodeFailed),
		)
		finishShutdown(ctx, noCancelCtx, rt, fallbackCloser, hooks.shutdownFn)
		return errors.New(collector.ReasonEncodeFailed)
	}

	tel.RecordClaim(noCancelCtx, handled.Result.State, handled.FailureClass, handled.CursorDecision, elapsed)
	tel.RecordFacts(noCancelCtx, handled.Result.Facts)
	tel.RecordResultBytes(noCancelCtx, handled.Result.State, int64(len(prePayload)))

	telemetry, collectErr := collectTelemetry(context.WithoutCancel(ctx), rt, hooks.collectFn)
	if collectErr != nil {
		rt.Logger.WarnContext(
			noCancelCtx,
			"collector telemetry collection failed",
			telemetrycontract.EventAttr("collector.telemetry.collect_failed"),
			slog.String("reason", collector.ReasonCollectFailed),
		)
	} else if telemetry != nil {
		handled.Result.Telemetry = telemetry
	}

	finalPayload := enforcePostTelemetryCap(noCancelCtx, rt.Logger, &handled, prePayload)
	logClaimSummary(noCancelCtx, rt.Logger, handled, state, failClass, warningCount, retryAfterSec, elapsed)
	finishShutdown(ctx, noCancelCtx, rt, fallbackCloser, hooks.shutdownFn)

	return writeLine(stdout, finalPayload)
}

func bootstrapRuntime(
	ctx context.Context,
	cfg sdkotel.CollectorConfig,
	req sdk.Request,
	stderr io.Writer,
) (context.Context, *sdkotel.CollectorRuntime, func(context.Context) error) {
	tracedCtx, rt, err := sdkotel.BootstrapCollector(ctx, cfg, req)
	if err == nil {
		return tracedCtx, rt, nil
	}
	logger := newCanonicalLogger(stderr)
	tracedCtx = sdkotel.ExtractTraceContext(ctx, req.TraceContext)
	logger.WarnContext(
		context.WithoutCancel(tracedCtx),
		"collector telemetry bootstrap failed; continuing with local telemetry",
		telemetrycontract.EventAttr("collector.telemetry.bootstrap_failed"),
		slog.String("reason", collector.ReasonOTELBootstrapFailed),
	)
	tp := sdktrace.NewTracerProvider()
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	fallback := &sdkotel.CollectorRuntime{
		Logger:         logger,
		TracerProvider: tp,
		MeterProvider:  mp,
		ManualReader:   reader,
		Propagator:     sdkotel.NewPropagator(),
	}
	closer := func(sctx context.Context) error {
		return errors.Join(tp.Shutdown(sctx), mp.Shutdown(sctx))
	}
	return tracedCtx, fallback, closer
}

func enforcePostTelemetryCap(
	ctx context.Context,
	logger *slog.Logger,
	handled *collector.Handled,
	prePayload []byte,
) []byte {
	if handled.Result.Telemetry == nil {
		return prePayload
	}
	postPayload, err := scopecursor.MarshalResult(handled.Result, handled.Cursor)
	if err != nil {
		handled.Result.Telemetry = nil
		logger.WarnContext(
			ctx,
			"dropped result telemetry after encode error",
			telemetrycontract.EventAttr("collector.telemetry.dropped"),
			slog.String("reason", collector.ReasonEncodeFailed),
		)
		return prePayload
	}
	maxBytes := handled.MaxResultBytes
	if maxBytes <= 0 {
		maxBytes = collector.DefaultMaxResultBytes
	}
	if len(postPayload) > maxBytes {
		handled.Result.Telemetry = nil
		logger.WarnContext(
			ctx,
			"dropped result telemetry to preserve byte budget",
			telemetrycontract.EventAttr("collector.telemetry.dropped"),
			slog.String("reason", collector.ReasonMaxResultBytesExceeded),
			slog.Int("encoded_bytes", len(postPayload)),
			slog.Int("max_result_bytes", maxBytes),
		)
		return prePayload
	}
	return postPayload
}

func logClaimSummary(
	ctx context.Context,
	logger *slog.Logger,
	handled collector.Handled,
	state string,
	failClass string,
	warningCount int,
	retryAfterSec int,
	elapsed time.Duration,
) {
	attrs := []any{
		telemetrycontract.EventAttr("collector.claim.completed"),
		slog.String("component_id", collector.ComponentID),
		slog.String("mode", collector.AllowSyncMode(handled.Mode)),
		slog.String("state", state),
		telemetrycontract.FailureClassAttr(failClass),
		slog.Int("fact_count", len(handled.Result.Facts)),
		slog.Int("warning_count", warningCount),
		slog.Int("attempt", handled.Result.Claim.Attempt),
		slog.Int64("elapsed_ms", elapsed.Milliseconds()),
	}
	if retryAfterSec > 0 {
		attrs = append(attrs, slog.Int("retry_after_seconds", retryAfterSec))
	}
	if handled.Result.State == sdk.ResultComplete || handled.Result.State == sdk.ResultUnchanged {
		logger.InfoContext(ctx, "collector claim completed", attrs...)
	} else {
		logger.WarnContext(ctx, "collector claim completed", attrs...)
	}
	if handled.CursorDecision != "" {
		cursorAttrs := []any{
			telemetrycontract.EventAttr("scope_cursor"),
			slog.String("cursor_decision", collector.AllowCursorDecision(handled.CursorDecision)),
		}
		if reason := collector.AllowCursorReason(handled.CursorReason); reason != "" {
			cursorAttrs = append(cursorAttrs, slog.String("reason", reason))
		}
		logger.InfoContext(ctx, "scope cursor decision", cursorAttrs...)
	}
}

func collectTelemetry(
	ctx context.Context,
	rt *sdkotel.CollectorRuntime,
	override func(context.Context, *sdkotel.CollectorRuntime) (*sdk.Telemetry, error),
) (*sdk.Telemetry, error) {
	if override != nil {
		return override(ctx, rt)
	}
	return rt.CollectTelemetry(ctx)
}

func finishShutdown(
	ctx context.Context,
	logCtx context.Context,
	rt *sdkotel.CollectorRuntime,
	fallbackCloser func(context.Context) error,
	override func(context.Context, *sdkotel.CollectorRuntime) error,
) {
	sctx := context.WithoutCancel(ctx)
	var err error
	if override != nil {
		err = override(sctx, rt)
	} else if fallbackCloser != nil {
		err = fallbackCloser(sctx)
	} else {
		err = rt.Shutdown(sctx)
	}
	if err != nil {
		rt.Logger.WarnContext(
			logCtx,
			"collector telemetry shutdown failed",
			telemetrycontract.EventAttr("collector.telemetry.shutdown_failed"),
			slog.String("reason", collector.ReasonShutdownFailed),
		)
	}
}

func resolveTraceContext(reqTrace *sdk.TraceContext, getenv func(string) string) *sdk.TraceContext {
	if reqTrace != nil && strings.TrimSpace(reqTrace.Traceparent) != "" && reqTrace.Validate() == nil {
		return reqTrace
	}
	tp := envValue(getenv, "TRACEPARENT")
	if tp == "" {
		return nil
	}
	candidate := &sdk.TraceContext{
		Traceparent: tp,
		Tracestate:  envValue(getenv, "TRACESTATE"),
	}
	if candidate.Validate() != nil {
		return nil
	}
	return candidate
}

func envValue(getenv func(string) string, key string) string {
	if getenv == nil {
		return ""
	}
	return strings.TrimSpace(getenv(key))
}

func newCanonicalLogger(stderr io.Writer) *slog.Logger {
	b, _ := telemetrycontract.NewBootstrap(collector.ServiceName)
	return telemetrycontract.NewLoggerWithWriter(b, "collector", "collector", stderr)
}

func logRefusal(ctx context.Context, stderr io.Writer, reason string) {
	if ctx == nil {
		ctx = context.Background()
	}
	newCanonicalLogger(stderr).ErrorContext(
		context.WithoutCancel(ctx),
		"collector invocation refused",
		telemetrycontract.EventAttr("collector.invocation.refused"),
		slog.String("reason", collector.AllowRefusalReason(reason)),
	)
}

func decodeErrorReason(err error) string {
	switch {
	case errors.Is(err, collector.ErrRequestTooLarge):
		return collector.ReasonRequestTooLarge
	case errors.Is(err, collector.ErrRequestTrailing):
		return collector.ReasonRequestTrailingData
	case errors.Is(err, collector.ErrRequestRead):
		return collector.ReasonRequestReadFailed
	default:
		return collector.ReasonRequestDecodeFailed
	}
}

func handleErrorReason(err error) string {
	if errors.Is(err, collector.ErrUnsupportedProtocol) {
		return collector.ReasonUnsupportedProtocol
	}
	return collector.ReasonInvalidClaim
}

func statusSummary(statuses []sdk.Status) (warningCount int, retryAfterSec int) {
	for _, status := range statuses {
		warningCount += status.WarningCount
		if status.RetryAfterSeconds > retryAfterSec {
			retryAfterSec = status.RetryAfterSeconds
		}
	}
	return warningCount, retryAfterSec
}

func writeLine(w io.Writer, payload []byte) error {
	out := make([]byte, len(payload)+1)
	copy(out, payload)
	out[len(payload)] = '\n'
	n, err := w.Write(out)
	if err != nil {
		return err
	}
	if n != len(out) {
		return io.ErrShortWrite
	}
	return nil
}
