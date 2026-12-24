// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

// Package stableid derives the deterministic fact stable keys used by Eshu's
// documentation pipeline, so a fact emitted by this collector carries the same
// stable key as the built-in Confluence collector for the same page.
//
// It builds the documentation Source, Document, Section, and Link identities
// and hashes them with the published factschema/identity.StableID, which owns
// the deterministic JSON-hashed derivation. stableid_test.go pins the output
// to golden values.
package stableid
