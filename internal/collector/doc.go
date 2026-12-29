// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

// Package collector collects read-only Confluence page evidence for one
// claimed scope and returns it as collector-sdk/v1alpha1 documentation facts.
//
// One claim is one snapshot generation of one Confluence space or one root
// page tree. The host (the Eshu component-extension host, process adapter)
// sends one bounded Request on stdin and reads one Result from stdout. The
// package holds no Postgres, graph, queue, lease, or workflow handle and
// imports only the published SDK modules.
//
// The result carries the four source-neutral documentation kinds
// (documentation_source, documentation_document, documentation_section,
// documentation_link). The host builds the core envelope, so FactID values are
// the host's; kind, stable key, payload, scope, and generation are this
// package's contract.
//
// Host scope cursor: Handle strips the host-injected
// Request.Config["host_scope_cursor"] before strict config decoding and
// CollectWithCursor uses it to skip an unchanged read (a modified-since probe
// in single-space mode, then a content-digest match), forcing a full read at
// least every DefaultFullReconcileMaxAge. Committed partial or degraded reads
// advance the cursor to CursorUnconfirmedSentinel (clearing watermark and
// metadata so the next claim runs a full scan); retryable and terminal results
// never emit a cursor. See cursor.go.
//
// Telemetry: Telemetry records bounded eshu_dp_confluence_collector_* OTEL
// counters and explicit-bucket histograms (for Result.Telemetry) and bracketed
// confluence.observe / confluence.fetch spans with closed-set attributes only.
// See telemetry.go.
//
// Boundary: this package imports only the published SDK modules, OpenTelemetry
// packages, github.com/go-logr/logr, the standard library,
// golang.org/x/net/html, and gopkg.in/yaml.v3. boundary_test.go enforces it.
package collector
