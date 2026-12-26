// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

// Command collector serves one Eshu collector SDK claim for Confluence.
//
//	collector --sdk-stdio     read one Request from stdin, write one Result
//	collector seed --dest DIR copy this binary and its manifest into DIR
//
// The seed subcommand exists so a digest-pinned image with no shell can
// populate a component home: an init container runs it, and the Eshu CLI then
// installs, enables, and grants the component.
package main
