// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package confluence

import (
	"bytes"
	"os"
	"testing"
)

func TestEmbeddedManifestIsTheCheckedInManifest(t *testing.T) {
	t.Parallel()

	raw, err := os.ReadFile("manifest.yaml")
	if err != nil {
		t.Fatalf("os.ReadFile(manifest.yaml) error = %v", err)
	}
	if !bytes.Equal(raw, ManifestYAML) {
		t.Fatal("ManifestYAML differs from manifest.yaml")
	}
}
