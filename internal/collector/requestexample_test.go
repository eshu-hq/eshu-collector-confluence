// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package collector

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	sdk "github.com/eshu-hq/eshu-sdk/collector"
)

func loadRequestExample(t *testing.T) ([]byte, Request) {
	t.Helper()
	raw, err := os.ReadFile("../../request.example.json")
	if err != nil {
		t.Fatalf("os.ReadFile(request.example.json) error = %v", err)
	}
	strict := json.NewDecoder(bytes.NewReader(raw))
	strict.DisallowUnknownFields()
	var checked Request
	if err := strict.Decode(&checked); err != nil {
		t.Fatalf("strict decode request.example.json error = %v", err)
	}
	req, err := DecodeRequest(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("DecodeRequest(request.example.json) error = %v", err)
	}
	return raw, req
}

func TestRequestExampleDecodesAndValidatesCleanly(t *testing.T) {
	t.Parallel()

	raw, req := loadRequestExample(t)
	if req.ProtocolVersion != sdk.ProtocolVersionV1Alpha1 {
		t.Fatalf("protocol_version = %q, want %q", req.ProtocolVersion, sdk.ProtocolVersionV1Alpha1)
	}
	if !reflect.DeepEqual(req.Contract, Contract()) {
		t.Fatalf("contract = %+v, want %+v", req.Contract, Contract())
	}
	cfg, err := ParseConfig(req.Config, envFrom(basicEnv))
	if err != nil {
		t.Fatalf("ParseConfig(request.example.json) error = %v", err)
	}
	if cfg.SpaceID != "12345" || cfg.BaseURL != "https://confluence.example.invalid/wiki" {
		t.Errorf("config = %+v", cfg)
	}

	// With no credentials set, Handle validates the request cleanly and emits a
	// host-valid terminal missing-credentials result without network calls.
	manifest := loadManifest(t)
	missing, err := Handle(t.Context(), req, HandleOptions{Getenv: envFrom(nil), Clock: fixedClock()})
	if err != nil {
		t.Fatalf("Handle(empty env) error = %v", err)
	}
	if missing.Result.State != sdk.ResultTerminal || failureClassOf(t, missing.Result) != FailureMissingCredentials {
		t.Fatalf("empty-env result = %q (%s), want terminal %s", missing.Result.State, failureClassOf(t, missing.Result), FailureMissingCredentials)
	}
	if err := hostChecks(t, manifest, missing.Result); err != nil {
		t.Fatalf("hostChecks(missing) error = %v", err)
	}

	// Pointed at a test Confluence site with credentials set, the same request
	// executes a full collection and passes host validation.
	site := twoPageSite(t)
	req.Config["source"].(map[string]any)["base_url"] = site.baseURL()
	handled, err := Handle(t.Context(), req, HandleOptions{Getenv: envFrom(basicEnv), Clock: fixedClock()})
	if err != nil {
		t.Fatalf("Handle(fake site) error = %v", err)
	}
	if handled.Result.State != sdk.ResultComplete {
		t.Fatalf("result state = %q, want complete", handled.Result.State)
	}
	if err := hostChecks(t, manifest, handled.Result); err != nil {
		t.Fatalf("hostChecks(complete) error = %v", err)
	}

	for _, forbidden := range []string{"atlassian.net", "@", "Bearer ", "Basic "} {
		if strings.Contains(string(raw), forbidden) {
			t.Errorf("request.example.json contains %q", forbidden)
		}
	}
}
