// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

// Package stableid derives the deterministic fact stable keys used by Eshu's
// documentation pipeline, so a fact emitted by this collector carries the same
// stable key as the built-in Confluence collector for the same page.
//
// It implements the deterministic JSON-hashed identity derivation for
// documentation Source, Document, Section, and Link facts. stableid_test.go
// pins the output to golden values.
package stableid
