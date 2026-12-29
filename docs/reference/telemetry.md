# Telemetry reference: Confluence collector

This collector emits bounded OpenTelemetry metrics (carried in
`collector.Result.Telemetry`), bracketed OpenTelemetry spans (exported via
optional OTLP with a bounded non-fatal shutdown), and canonical
trace-correlated JSON `slog` logs on `stderr`.

The `collector seed` subcommand performs static staging only and does not
initialize OpenTelemetry.

## Bootstrap and W3C trace propagation

Every `collector --sdk-stdio` claim invocation initializes
`github.com/eshu-hq/eshu-sdk/otel.BootstrapCollector` with:

- `service.name`: `eshu-collector-confluence`
- `service.namespace`: `eshu`
- `component`: `collector`
- `runtime_role`: `collector`
- `LogWriter`: `stderr` (never `stdout`, which carries a single compact JSON
  `collector.Result` document)

W3C Trace Context (`traceparent` / `tracestate`) is extracted from
`request.trace_context` when present and valid, falling back to the
`TRACEPARENT` and `TRACESTATE` process environment variables. Malformed trace
headers are ignored without echoing their values.

Internal OTEL error handlers and `logr` output are silenced
(`otel.SetErrorHandler` no-op and `otel.SetLogger(logr.Discard())`) so SDK or
exporter errors never echo raw URLs, tokens, or request text onto `stderr` or
`stdout`.

## Optional OTLP trace export

When `OTEL_EXPORTER_OTLP_ENDPOINT` is unset, spans are recorded in-process with
zero network overhead. When set, `BootstrapCollector` configures OTLP trace
export with a bounded non-fatal shutdown (`500ms` default):

| Environment variable | Description |
| --- | --- |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | Optional OTLP collector endpoint (`host:port` or `http(s)://...`) |
| `OTEL_EXPORTER_OTLP_PROTOCOL` | `grpc` (default) or `http/protobuf` |
| `OTEL_EXPORTER_OTLP_INSECURE` | `true` to disable TLS on bare `host:port` endpoints |

If `BootstrapCollector` fails (for example due to an invalid OTLP environment
variable), the collector logs a bounded canonical `WARN`
(`reason="otel_bootstrap_failed"`) without echoing the raw error or URL, and
continues with local in-process telemetry so the claim still completes.

## Metrics (`Result.Telemetry`)

All metrics use the manifest-declared prefix `eshu_dp_confluence_collector_`
from [manifest.yaml](../../manifest.yaml) and are collected from an in-process
`sdkmetric.ManualReader` using `context.WithoutCancel(ctx)` so canceled claims
still report telemetry cleanly.

Every histogram declares explicit bucket boundaries in seconds or bytes (never
OTEL SDK default millisecond buckets), and every label passes through an
explicit closed-set allowlist:

| Metric | Type | Unit | Labels (closed sets) | Explicit buckets |
| --- | --- | --- | --- | --- |
| `eshu_dp_confluence_collector_claims_total` | Counter | `1` | `state`, `failure_class`, `cursor_decision` | — |
| `eshu_dp_confluence_collector_claim_duration_seconds` | Histogram | `s` | `state` | `0.01, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 120, 300` |
| `eshu_dp_confluence_collector_provider_requests_total` | Counter | `1` | `operation`, `outcome` | — |
| `eshu_dp_confluence_collector_provider_request_duration_seconds` | Histogram | `s` | `operation`, `outcome` | `0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30` |
| `eshu_dp_confluence_collector_facts_emitted_total` | Counter | `1` | `fact_kind` | — |
| `eshu_dp_confluence_collector_pages_skipped_total` | Counter | `1` | `reason` | — |
| `eshu_dp_confluence_collector_result_bytes` | Histogram | `By` | `state` | `1024, 4096, 16384, 65536, 262144, 1048576, 2097152, 4194304` |

`eshu_dp_confluence_collector_result_bytes` records the pre-telemetry compact
JSON payload size of each collector result in bytes (measured before attaching
`Result.Telemetry`).

### Closed label vocabularies

- `state`: `complete`, `partial`, `unchanged`, `retryable`, `terminal`, `unknown`
- `failure_class`: `none`, `invalid-config`, `missing-credentials`,
  `auth-failed`, `permission-denied`, `rate-limited`, `provider-unavailable`,
  `transport-error`, `connection-failed`, `provider-rejected`,
  `invalid-response`, `response-too-large`, `untrusted-next-link`,
  `claim-deadline-exceeded`, `unsupported_option`, `invalid-claim`,
  `internal-error`, `other`
- `cursor_decision`: `none`, `miss`, `unchanged`, `advanced`, `held`,
  `ignored_invalid`, `backstop_forced`, `other`
- `operation`: `get_space`, `list_spaces`, `list_pages`, `list_page_tree`,
  `fetch_page`, `probe_modified`, `unknown`
- `outcome`: `success`, `permission_denied`, `rate_limited`,
  `retryable_status`, `transport_error`, `request_build_error`, `read_error`,
  `response_too_large`, `decode_error`, `untrusted_link`, `1xx`, `2xx`, `3xx`,
  `4xx`, `5xx`, `unknown`
- `fact_kind`: `documentation_source`, `documentation_document`,
  `documentation_section`, `documentation_link`, `other`
- `reason` (pages skipped): `permission_denied`, `oversize_page`,
  `result_budget`, `non_current`, `missing_id`, `non_page`, `other`

## Spans

Spans are bracketed around real work and parented to the extracted host W3C
trace context:

- **`confluence.observe`**: wraps the entire claim execution from request
  handling through result assembly. Attributes: `confluence.mode`,
  `confluence.state`, `confluence.failure_class`, `confluence.cursor_decision`,
  `confluence.fact_count`, `confluence.warning_count` (or
  `confluence.refusal_reason` on refused invocations). Sets `codes.Error` with
  the bounded failure class or refusal reason on failure/refusal paths.
- **`confluence.fetch`**: child of `confluence.observe`, bracketing the
  modified-since probe and upstream Confluence Cloud REST v2 snapshot reads.
  Attributes: `confluence.mode`, `confluence.fetch.outcome`
  (`ok`, `probe_unchanged`, `error`), `confluence.pages_fetched`,
  `confluence.pages_skipped`, `confluence.truncated`, and
  `confluence.failure_class` on error. Sets `codes.Error` with the bounded
  failure class when upstream fetch fails.

## Canonical `stderr` logging

Every line written to `stderr` during `--sdk-stdio` execution is a single
canonical JSON `slog` record from `telemetrycontract.NewLoggerWithWriter`
carrying `timestamp`, `severity_text`, `message`, `service_name`,
`service_namespace`, `component`, `runtime_role`, plus top-level `trace_id`,
`span_id`, and `severity_number` whenever a span is active:

- `collector.claim.completed`: bounded claim summary (`component_id`, `mode`,
  `state`, `failure_class`, `fact_count`, `warning_count`, `attempt`,
  `elapsed_ms`, optional `retry_after_seconds`)
- `scope_cursor`: closed `cursor_decision` and optional closed `reason`
- `collector.telemetry.dropped`: `WARN` when `Result.Telemetry` is dropped
  before output, either to preserve `limits.max_result_bytes`
  (`reason="max_result_bytes_exceeded"`, with `encoded_bytes` and
  `max_result_bytes`) or when encoding the result with telemetry fails
  (`reason="encode_failed"`)
- `collector.telemetry.bootstrap_failed` (`reason="otel_bootstrap_failed"`),
  `collector.telemetry.init_failed` (`reason="otel_bootstrap_failed"`),
  `collector.telemetry.collect_failed` (`reason="collect_failed"`),
  `collector.telemetry.shutdown_failed` (`reason="shutdown_failed"`): bounded
  `WARN` records with closed reason tokens (never raw `err.Error()`)
- `collector.result.encode_failed`: bounded `ERROR` record
  (`reason="encode_failed"`) when encoding the handled `collector.Result`
  fails before output
- `collector.invocation.refused`: bounded `ERROR` record with a closed refusal
  reason token (`invalid_usage`, `invalid_flags`, `request_read_failed`,
  `request_too_large`, `request_decode_failed`, `request_trailing_data`,
  `unsupported_protocol`, `invalid_claim`) on refused invocations

## Post-telemetry byte cap and shutdown safety

1. **Post-telemetry byte cap**: `limits.max_result_bytes` is enforced after
   attaching `Result.Telemetry`. If the telemetry snapshot pushes the compact
   encoded JSON over `limits.max_result_bytes`, the collector sets
   `Result.Telemetry = nil`, logs a canonical `WARN`
   (`event_name="collector.telemetry.dropped"`,
   `reason="max_result_bytes_exceeded"`), and emits the facts within budget.
2. **Cancel-safe collect and shutdown**: Both `CollectTelemetry` and `Shutdown`
   execute under `context.WithoutCancel(ctx)` so canceled or timed-out claims
   still flush spans and emit bounded telemetry.

## Privacy and redaction invariants

Metric labels, span attributes, span status descriptions, and `stderr` log
records are strictly closed-set or numeric counts. They **never** include:

- Confluence space keys, space names, page titles, or page body content
- User emails, account identifiers, or Confluence base/page URLs
- API tokens, bearer tokens, Basic auth headers, or OTLP endpoint credentials
- Raw error strings from `BootstrapCollector`, `RequireProtocol`, stdin/OS
  reads, or `http.Client.Do`

See [configuration](configuration.md) and [operate](../guides/operate.md) for
activation limits and host-side status signals.
