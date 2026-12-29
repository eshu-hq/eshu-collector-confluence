// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

// Command collector serves one Eshu collector SDK claim for Confluence.
//
//	collector --sdk-stdio     read one Request from stdin, write one Result
//	collector seed --dest DIR copy this binary and its manifest into DIR
//
// On --sdk-stdio, stdout receives exactly one compact JSON Result document
// (with optional additive cursor and OpenTelemetry Result.Telemetry delta),
// while stderr receives canonical trace-correlated JSON slog records carrying
// closed-set attributes only.
//
// The seed subcommand exists so a digest-pinned image with no shell can
// populate a component home: an init container runs it, and the Eshu CLI then
// installs, enables, and grants the component.
package main
