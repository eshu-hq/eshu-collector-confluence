// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package collector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	sdk "github.com/eshu-hq/eshu-sdk/collector"
	"github.com/eshu-hq/eshu-sdk/collector/stdio"

	"github.com/eshu-hq/eshu-collector-confluence/internal/scopecursor"
)

// maxRequestBytes bounds the request document read from stdin. A host request
// is a claim plus a small config, so anything larger is not a host request.
const maxRequestBytes = 1 << 20

// DefaultMaxResultBytes is the default encoded result byte cap used when a
// claim fails before activation config parsing completes.
const DefaultMaxResultBytes = defaultMaxResultBytes

// Bounded request-refusal errors that never echo raw stdin input or caller
// protocol_version strings.
var (
	ErrRequestRead         = errors.New("read SDK request failed")
	ErrRequestTooLarge     = errors.New("SDK request exceeds byte limit")
	ErrRequestDecode       = errors.New("decode SDK request failed")
	ErrRequestTrailing     = errors.New("decode SDK request: trailing JSON value")
	ErrUnsupportedProtocol = errors.New("unsupported protocol_version")
	ErrInvalidClaim        = errors.New("invalid claim")
)

// Request is the bounded JSON document the host sends on stdin: one claim, the
// host's fact contract, the activation config, and optional W3C trace context.
type Request struct {
	ProtocolVersion string            `json:"protocol_version"`
	Claim           sdk.Claim         `json:"claim"`
	Contract        sdk.Contract      `json:"contract"`
	Config          map[string]any    `json:"config,omitempty"`
	TraceContext    *sdk.TraceContext `json:"trace_context,omitempty"`
}

// DecodeRequest reads exactly one request document from r without echoing raw
// input in returned errors.
func DecodeRequest(r io.Reader) (Request, error) {
	raw, err := io.ReadAll(io.LimitReader(r, maxRequestBytes+1))
	if err != nil {
		return Request{}, ErrRequestRead
	}
	if len(raw) > maxRequestBytes {
		return Request{}, ErrRequestTooLarge
	}
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	var request Request
	if err := decoder.Decode(&request); err != nil {
		return Request{}, ErrRequestDecode
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return Request{}, ErrRequestTrailing
	}
	return request, nil
}

// HandleOptions are the collaborators Handle uses; the zero value selects the
// real environment, network, and clock.
type HandleOptions struct {
	// Getenv resolves credential environment variables. It is required: Handle
	// never reads the process environment itself, so callers pass os.Getenv.
	Getenv func(string) string
	// HTTP is the transport for Confluence reads; nil selects the default.
	HTTP *http.Client
	// Clock returns the current time; nil selects time.Now.
	Clock func() time.Time
	// Client replaces the HTTP client entirely, for tests.
	Client Client
	// Telemetry records bounded OTEL metrics and spans when non-nil.
	Telemetry *Telemetry
}

// Handled is one served request: the result and the bounded diagnostic data.
type Handled struct {
	// Result is the result to write to stdout.
	Result sdk.Result
	// Requests counts provider requests by operation and outcome.
	Requests map[string]int64
	// Detail is a short, credential-free reason for a failure result, for
	// caller-side diagnostics. Empty on success. Never echoed raw on stderr.
	Detail string
	// FailureClass is the bounded failure class on failure results, or empty.
	FailureClass string
	// Mode is the closed collection mode label ("space", "page_tree",
	// "discover_spaces", or "unknown").
	Mode string
	// MaxResultBytes is the configured encoded result byte cap.
	MaxResultBytes int
	// Cursor is the optional top-level cursor update to emit beside Result:
	// nil on a retryable or terminal result, and an unconfirmed sentinel
	// advance on a partial or degraded commit.
	Cursor *scopecursor.Update
	// CursorDecision is the closed cursor_decision label for the stderr
	// diagnostic line; empty when there is nothing to log.
	CursorDecision scopecursor.Decision
	// CursorReason is the closed reason token for CursorDecision, or empty.
	CursorReason string
}

// Handle serves one request. A request the collector cannot answer at all (an
// unsupported protocol or an incomplete claim) returns a bounded error without
// echoing raw input; every other outcome, including a bad activation config,
// is a result the host records.
func Handle(ctx context.Context, request Request, options HandleOptions) (Handled, error) {
	if err := stdio.RequireProtocol(request.ProtocolVersion, sdk.ProtocolVersionV1Alpha1); err != nil {
		return Handled{}, ErrUnsupportedProtocol
	}
	if err := validateClaim(request.Claim); err != nil {
		return Handled{}, fmt.Errorf("%w: %s", ErrInvalidClaim, err.Error())
	}
	clock := options.Clock
	if clock == nil {
		clock = time.Now
	}
	// The host injects host_scope_cursor beside the activation config. Strip
	// it before strict config decoding; a malformed value is a safe miss, never
	// a terminal result.
	state, found, activation, invalidReason := scopecursor.ExtractFromConfig(request.Config)
	cursorIn := CursorInput{State: state, Found: found, InvalidReason: invalidReason}
	config, err := ParseConfig(activation, options.Getenv)
	if err != nil {
		class := ClassifyConfigError(err)
		outcome := noCursor(cursorIn)
		return Handled{
			Result:         terminalResult(request.Claim, clock().UTC(), class),
			Requests:       map[string]int64{},
			Detail:         err.Error(),
			FailureClass:   AllowFailureClass(class),
			Mode:           "unknown",
			MaxResultBytes: defaultMaxResultBytes,
			CursorDecision: outcome.Decision,
			CursorReason:   outcome.Reason,
		}, nil
	}
	collector := &Collector{
		Config:    config,
		Client:    options.Client,
		HTTP:      options.HTTP,
		Clock:     clock,
		Telemetry: options.Telemetry,
	}
	result, outcome := collector.CollectWithCursor(ctx, request.Claim, cursorIn)
	failClass := failureDetail(result)
	if failClass != "" {
		failClass = AllowFailureClass(failClass)
	}
	return Handled{
		Result:         result,
		Requests:       collector.Requests(),
		Detail:         failureDetail(result),
		FailureClass:   failClass,
		Mode:           SyncMode(config),
		MaxResultBytes: config.MaxResultBytes,
		Cursor:         outcome.Update,
		CursorDecision: outcome.Decision,
		CursorReason:   outcome.Reason,
	}, nil
}

func failureDetail(result sdk.Result) string {
	for _, status := range result.Statuses {
		if status.Class == sdk.StatusFailure {
			return status.FailureClass
		}
	}
	return ""
}

func validateClaim(claim sdk.Claim) error {
	required := map[string]string{
		"claim.component_id":   claim.ComponentID,
		"claim.instance_id":    claim.InstanceID,
		"claim.collector_kind": claim.CollectorKind,
		"claim.source_system":  claim.SourceSystem,
		"claim.scope.id":       claim.Scope.ID,
		"claim.scope.kind":     claim.Scope.Kind,
		"claim.source_run_id":  claim.SourceRunID,
		"claim.generation_id":  claim.GenerationID,
		"claim.work_item_id":   claim.WorkItemID,
		"claim.fencing_token":  claim.FencingToken,
		"claim.config_handle":  claim.ConfigHandle,
	}
	for field, value := range required {
		if strings.TrimSpace(value) == "" {
			return fmt.Errorf("%s is required", field)
		}
	}
	if claim.Attempt < 1 {
		return errors.New("claim.attempt must be >= 1")
	}
	if claim.Deadline.IsZero() {
		return errors.New("claim.deadline is required")
	}
	return nil
}
