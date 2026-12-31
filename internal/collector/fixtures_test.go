// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package collector

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	sdk "github.com/eshu-hq/eshu-sdk/collector"
)

// conformanceScenarios maps each committed SDK result fixture to the recorded
// Confluence scenario that produces it. The fixtures feed `eshu component
// conform` and the in-process conformance tests.
var conformanceScenarios = map[string]string{
	"complete":  "space-basic",
	"partial":   "space-permission-denied",
	"truncated": "space-truncated",
	"empty":     "space-empty",
	"retryable": "error-rate-limited",
	"terminal":  "error-unauthorized",
}

const conformanceDir = "../../testdata/conformance"

// newScenarioHTTPServer serves a recorded Confluence scenario over a real local
// TLS HTTP server and returns an *http.Client whose standard http.Transport
// dials the local server while preserving the scenario's configured host URL.
func newScenarioHTTPServer(t *testing.T, scenario recordedScenario) (*httptest.Server, *http.Client) {
	t.Helper()

	exchanges := make(map[string]recordedExchange, len(scenario.Exchanges))
	for _, exchange := range scenario.Exchanges {
		key := exchange.Method + " " + exchange.Path + "?" + exchange.Query
		exchanges[key] = exchange
	}
	var mu sync.Mutex
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Method + " " + r.URL.Path + "?" + r.URL.RawQuery
		mu.Lock()
		exchange, ok := exchanges[key]
		mu.Unlock()
		if !ok {
			w.WriteHeader(599)
			_, _ = w.Write([]byte("no recorded exchange"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		for name, value := range exchange.Headers {
			w.Header().Set(name, value)
		}
		w.WriteHeader(exchange.Status)
		body := []byte(exchange.Body)
		if len(body) == 0 {
			body = []byte("{}")
		}
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)

	baseTransport, ok := srv.Client().Transport.(*http.Transport)
	if !ok {
		t.Fatalf("httptest.NewTLSServer client transport = %T, want *http.Transport", srv.Client().Transport)
	}
	transport := baseTransport.Clone()
	transport.TLSClientConfig = transport.TLSClientConfig.Clone()
	transport.TLSClientConfig.ServerName = "127.0.0.1"
	dialer := &net.Dialer{}
	addr := srv.Listener.Addr().String()
	transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return dialer.DialContext(ctx, network, addr)
	}
	return srv, &http.Client{Transport: transport}
}

// collectConformanceResult drives Collector.Collect over HTTP against a local
// httptest server serving the recorded scenario.
func collectConformanceResult(t *testing.T, scenarioName string) sdk.Result {
	t.Helper()
	scenario, _ := loadScenario(t, scenarioName)
	want := loadGolden(t, scenarioName)
	claim := testClaim()
	if want.Scope.ID != "" {
		claim.Scope.ID = want.Scope.ID
	}
	_, httpClient := newScenarioHTTPServer(t, scenario)
	collector := &Collector{Config: scenario.config(1), HTTP: httpClient, Clock: fixedClock()}
	return collector.Collect(t.Context(), claim)
}

// buildConformanceResult drives a recorded scenario through a local httptest
// server and returns the wire JSON of its result.
func buildConformanceResult(t *testing.T, scenarioName string) []byte {
	t.Helper()
	outcome := collectConformanceResult(t, scenarioName)
	raw, err := json.MarshalIndent(outcome, "", "  ")
	if err != nil {
		t.Fatalf("marshal %s: %v", scenarioName, err)
	}
	return append(raw, '\n')
}

// TestConformanceFixturesAreCurrent fails when a committed fixture no longer
// matches what the collector produces. Set UPDATE_CONFORMANCE_FIXTURES=1 to
// rewrite them after an intended change.
func TestConformanceFixturesAreCurrent(t *testing.T) {
	update := os.Getenv("UPDATE_CONFORMANCE_FIXTURES") == "1"
	for name, scenario := range conformanceScenarios {
		path := filepath.Join(conformanceDir, name+".json")
		built := buildConformanceResult(t, scenario)
		if update {
			if err := os.MkdirAll(conformanceDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, built, 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		committed, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v (run with UPDATE_CONFORMANCE_FIXTURES=1)", path, err)
		}
		if !bytes.Equal(committed, built) {
			t.Errorf("%s is stale; rerun with UPDATE_CONFORMANCE_FIXTURES=1", path)
		}
	}
}

// loadConformanceFixture decodes one committed fixture as an SDK result.
func loadConformanceFixture(t *testing.T, name string) sdk.Result {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(conformanceDir, name+".json"))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	var result sdk.Result
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatalf("decode fixture %s: %v", name, err)
	}
	return result
}
