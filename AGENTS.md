# Eshu Confluence Collector Agent Rules

`eshu-collector-confluence` is a standalone, read-only Eshu collector satellite
that reads Confluence Cloud REST API v2 spaces and page trees over
`collector-sdk/v1alpha1` (`collector --sdk-stdio`) and emits
`documentation_source`, `documentation_document`, `documentation_section`, and
`documentation_link` facts.

## Repository boundaries

- Keep this repository standalone: never import `github.com/eshu-hq/eshu/go/...`
  or any other collector repository, and never add `replace` directives to
  `go.mod`.
- Only the published Eshu SDK modules (`eshu-sdk/collector`,
  `eshu-sdk/factschema`, `eshu-sdk/otel`, `eshu-sdk/runtimecontract`),
  OpenTelemetry (`go.opentelemetry.io/otel/...`), `github.com/go-logr/logr`,
  `golang.org/x/net/html`, `gopkg.in/yaml.v3`, and the Go standard library are
  allowed (`internal/collector/boundary_test.go` enforces this).
- Keep `collector seed` staging behavior intact and self-contained.

## Telemetry and privacy invariants

- `stdout` on `--sdk-stdio` must contain exactly one compact JSON
  `collector.Result` document (with optional additive `cursor` and
  `telemetry`); never write logs or debug lines to `stdout`.
- `stderr` on `--sdk-stdio` must contain canonical trace-correlated JSON `slog`
  records only, with closed-set reason codes and counts.
- Never echo raw `err.Error()` from `BootstrapCollector`, `RequireProtocol`,
  stdin/file I/O, or `http.Client.Do` onto `stderr` or `stdout`.
- Never emit space keys, page titles/bodies, user emails, URLs, or credentials
  in metric labels, span attributes, or `stderr` logs.
- Enforce `limits.max_result_bytes` after attaching `Result.Telemetry`; drop
  `Result.Telemetry = nil` and log a bounded canonical `WARN` if telemetry
  pushes the encoded result over budget.
- Always pass `context.WithoutCancel(ctx)` to `CollectTelemetry` and `Shutdown`.
- Declare explicit bucket boundaries (`metric.WithExplicitBucketBoundaries`) on
  every duration (seconds) and size (bytes) histogram.
- Align all metric names with `manifest.yaml`'s `telemetry.metricsPrefix`
  (`eshu_dp_confluence_collector_`).

## Code standards and verification

- Every `.go` file must carry the MIT SPDX header
  (`// SPDX-License-Identifier: MIT` / `// Copyright (c) 2025-2026 eshu-hq`) and
  stay at or under 500 lines.
- Zero `//nolint` directives; fix the underlying cause.
- Never weaken tests or lower the 90% coverage floor.
- Run `make ci` (vet, `golangci-lint`, `gofumpt`, `go mod tidy -diff`,
  `actionlint`, 500-line cap, build, tests, `-race`, and coverage floor) after
  every final edit before committing.
- Keep `doc.go`, `README.md`, and `docs/reference/` synchronized with code
  changes.
