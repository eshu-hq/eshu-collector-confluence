// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package collector

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// imageDigestGuardScript returns the manifest digest guard from the ci.yml
// image lane, starting at the line that reads the manifest image reference, so
// the test executes the shell the workflow runs.
func imageDigestGuardScript(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile("../../.github/workflows/ci.yml")
	if err != nil {
		t.Fatalf("os.ReadFile(ci.yml) error = %v", err)
	}
	var doc workflowDoc
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("ci.yml is not valid YAML: %v", err)
	}
	command, _ := doc.Jobs["go-ci"].With["image-command"].(string)
	start := strings.Index(command, "ref=$(awk")
	if start < 0 {
		t.Fatal("go-ci image-command never reads the manifest image reference")
	}
	return command[start:]
}

// runImageDigestGuard runs the guard in a directory holding a manifest whose
// artifact image is ref, and reports whether it exited zero.
func runImageDigestGuard(t *testing.T, script, ref string) bool {
	t.Helper()
	dir := t.TempDir()
	manifest := "spec:\n  artifacts:\n    - platform: linux/amd64\n      image: " + ref + "\n"
	if err := os.WriteFile(filepath.Join(dir, "manifest.yaml"), []byte(manifest), 0o600); err != nil {
		t.Fatalf("os.WriteFile(manifest.yaml) error = %v", err)
	}
	cmd := exec.Command("bash", "-eo", "pipefail", "-c", script)
	cmd.Dir = dir
	return cmd.Run() == nil
}

// TestImageLaneAcceptsAnyWellFormedDigest proves the image lane accepts a real
// published digest (not only the all-zero placeholder) and refuses tags,
// uppercase hex, truncated digests, and foreign images.
func TestImageLaneAcceptsAnyWellFormedDigest(t *testing.T) {
	t.Parallel()

	script := imageDigestGuardScript(t)
	const image = "ghcr.io/eshu-hq/eshu-collector-confluence"
	tests := []struct {
		name string
		ref  string
		want bool
	}{
		{"published digest", image + "@sha256:1f5c4b85319aad295045b5fefe7a22f996716a07bbf387d1160b22d24e00e1d6", true},
		{"all-zero placeholder", image + "@sha256:" + strings.Repeat("0", 64), true},
		{"uppercase hex", image + "@sha256:1F5C4B85319AAD295045B5FEFE7A22F996716A07BBF387D1160B22D24E00E1D6", false},
		{"truncated digest", image + "@sha256:" + strings.Repeat("a", 63), false},
		{"mutable tag", image + ":0.3.1", false},
		{"foreign image", "ghcr.io/eshu-hq/eshu-collector-jira@sha256:" + strings.Repeat("a", 64), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := runImageDigestGuard(t, script, tt.ref); got != tt.want {
				t.Fatalf("image digest guard on %q passed = %t, want %t", tt.ref, got, tt.want)
			}
		})
	}
}
