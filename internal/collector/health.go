// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package collector

import (
	"encoding/json"
	"time"

	sdk "github.com/eshu-hq/eshu-sdk/collector"
)

// Health is a structured summary of one served claim, written as one JSON line
// on stderr for local runs of the binary. Under the extension host, stderr is
// buffered and reported only by byte size (stderr_bytes); the worker records
// the returned result's SDK status rows (state, failure class, retry hint,
// fact and warning counts, source latency) under eshu_dp_component_extension_*
// metrics and a "component extension result" log line. Every field here is a
// count, a bounded class, or an opaque hash: it never carries a URL, page id,
// title, body, token, or provider response.
//
// This per-claim line is distinct from the SDK collector/health process
// monitor (alive, failure streak, bounded retry queue): that package has no
// per-claim summary shape, so Health and HealthLine stay here and keep their
// tested JSON bytes.
type Health struct {
	Component     string           `json:"component"`
	WorkItemID    string           `json:"work_item_id"`
	Attempt       int              `json:"attempt"`
	State         sdk.ResultState  `json:"state"`
	FailureClass  string           `json:"failure_class,omitempty"`
	RetryAfterSec int              `json:"retry_after_seconds,omitempty"`
	FactCount     int              `json:"fact_count"`
	WarningCount  int              `json:"warning_count,omitempty"`
	FreshnessHint string           `json:"freshness_hint,omitempty"`
	Requests      map[string]int64 `json:"requests,omitempty"`
	ElapsedMS     int64            `json:"elapsed_ms"`
}

// HealthLine summarizes a served claim as one JSON line.
func HealthLine(handled Handled, elapsed time.Duration) ([]byte, error) {
	result := handled.Result
	health := Health{
		Component:     ComponentID,
		WorkItemID:    result.Claim.WorkItemID,
		Attempt:       result.Claim.Attempt,
		State:         result.State,
		FactCount:     len(result.Facts),
		FreshnessHint: result.Generation.FreshnessHint,
		Requests:      handled.Requests,
		ElapsedMS:     elapsed.Milliseconds(),
	}
	for _, status := range result.Statuses {
		if status.Class == sdk.StatusFailure {
			health.FailureClass = status.FailureClass
			health.RetryAfterSec = status.RetryAfterSeconds
		}
		health.WarningCount += status.WarningCount
	}
	return json.Marshal(map[string]any{"health": health})
}
