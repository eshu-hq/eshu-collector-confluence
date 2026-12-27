// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package collector

import (
	"context"
	"strings"
	"time"

	sdk "github.com/eshu-hq/eshu-sdk/collector"

	"github.com/eshu-hq/eshu-collector-confluence/internal/scopecursor"
)

const (
	// CursorDigestVersion names the cursor_value scheme: the fact-set content
	// digest (the generation freshness hint). Bump it to force every stored
	// cursor to miss.
	CursorDigestVersion = "confluence-cursor-v1"
	// CursorUnconfirmedSentinel is the cursor_value emitted on any committed
	// partial or degraded read. Advancing to this sentinel (hold=false with
	// empty watermark_at, etag, serial, and metadata) clears the prior
	// watermark and metadata in core Eshu so the next claim runs a full read
	// instead of falsely short-circuiting against a pre-partial cursor.
	CursorUnconfirmedSentinel = "confluence-unconfirmed"
	// DefaultFullReconcileMaxAge is the longest a stored cursor may short-
	// circuit a claim before a full space read is forced. The watermark probe
	// cannot see a trashed or archived page, a move out of the space, or a
	// permission change, so this age cap bounds how long such a change stays
	// unseen.
	DefaultFullReconcileMaxAge = 6 * time.Hour
	// watermarkOverlap is how far behind the claim start the persisted
	// watermark sits, so an edit that lands while a claim runs is still
	// ahead of the next probe.
	watermarkOverlap = 5 * time.Minute
	// clockSkewTolerance is how far ahead of this claim's clock a stored
	// timestamp may sit before the cursor is distrusted.
	clockSkewTolerance = 5 * time.Minute
)

// Closed reason tokens that accompany a cursor decision on stderr.
const (
	reasonNoCursor      = "no_cursor"
	reasonUnconfirmed   = "unconfirmed"
	reasonEmptyCursor   = "empty_cursor"
	reasonGuardMismatch = "guard_mismatch"
	reasonBackstopDue   = "backstop_due"
	reasonClockSkew     = "clock_skew"
	reasonNoWatermark   = "no_watermark"
	reasonProbeModified = "probe_modified"
	reasonProbeFailed   = "probe_failed"
	reasonDigestMatch   = "digest_match"
	reasonProbeMatch    = "probe_match"
	reasonPartial       = "partial"
	reasonDegraded      = "degraded"
)

// CursorInput is the host-owned cursor state for one claim, as extracted from
// Request.Config["host_scope_cursor"]. The zero value is a cursor miss.
type CursorInput struct {
	State scopecursor.State
	// Found reports a valid injected cursor.
	Found bool
	// InvalidReason is the closed reason token when an injected cursor was
	// ignored as malformed.
	InvalidReason string
}

// CursorOutcome is what one claim reports about the cursor: the optional
// top-level cursor update for the result and the decision for stderr.
type CursorOutcome struct {
	// Update is nil on retryable and terminal results, an unconfirmed sentinel
	// advance on a partial or degraded result, and a digest advance or refresh
	// otherwise.
	Update *scopecursor.Update
	// Decision is the closed cursor_decision label; empty when nothing
	// needs logging.
	Decision scopecursor.Decision
	// Reason is the closed reason token, possibly empty.
	Reason string
}

// cursorPlan is the pre-read verdict on whether a stored cursor can be
// trusted for this claim.
type cursorPlan struct {
	fingerprint string
	// resume reports a valid, guard-matched, in-date cursor with a sane
	// watermark: a matching content digest may end the claim unchanged.
	resume bool
	// probeSince is non-nil when the modified-since probe may run.
	probeSince *time.Time
	decision   scopecursor.Decision
	reason     string
}

func (c *Collector) fullReconcileMaxAge() time.Duration {
	if c.FullReconcileMaxAge > 0 {
		return c.FullReconcileMaxAge
	}
	return DefaultFullReconcileMaxAge
}

// probeable reports whether the claim reads one space, the only mode the
// modified-since probe describes. Discovery cannot see a newly added space
// through one space's listing, and a page tree has no space-wide listing.
func probeable(cfg Config) bool {
	return cfg.SpaceID != "" && !cfg.DiscoverSpaces && cfg.RootPageID == ""
}

func (c *Collector) planCursor(cfg Config, claim sdk.Claim, in CursorInput, now time.Time) cursorPlan {
	plan := cursorPlan{
		fingerprint: configFingerprint(cfg, claim.Scope.ID),
		decision:    scopecursor.DecisionAdvanced,
	}
	state := in.State
	switch {
	case in.InvalidReason != "":
		plan.decision, plan.reason = scopecursor.DecisionIgnoredInvalid, in.InvalidReason
	case !in.Found:
		plan.decision, plan.reason = scopecursor.DecisionMiss, reasonNoCursor
	case strings.TrimSpace(state.CursorValue) == CursorUnconfirmedSentinel:
		plan.decision, plan.reason = scopecursor.DecisionMiss, reasonUnconfirmed
	case strings.TrimSpace(state.CursorValue) == "":
		plan.reason = reasonEmptyCursor
	case !scopecursor.GuardMatch(state, plan.fingerprint, CursorDigestVersion):
		plan.reason = reasonGuardMismatch
	case fullAtAhead(state, now):
		plan.decision, plan.reason = scopecursor.DecisionBackstopForced, reasonClockSkew
	case scopecursor.BackstopDue(state, now, c.fullReconcileMaxAge()):
		plan.decision, plan.reason = scopecursor.DecisionBackstopForced, reasonBackstopDue
	case state.WatermarkAt == nil:
		plan.reason = reasonNoWatermark
	case state.WatermarkAt.After(now.Add(clockSkewTolerance)):
		plan.reason = reasonClockSkew
	default:
		plan.resume = true
		if probeable(cfg) {
			plan.probeSince = state.WatermarkAt
		}
	}
	return plan
}

// fullAtAhead reports a stored full_at later than this claim's clock allows,
// which would otherwise postpone the age cap indefinitely.
func fullAtAhead(state scopecursor.State, now time.Time) bool {
	fullAt, ok := fullAtOf(state)
	return ok && fullAt.After(now.Add(clockSkewTolerance))
}

func fullAtOf(state scopecursor.State) (time.Time, bool) {
	raw := strings.TrimSpace(state.Metadata[scopecursor.MetaFullAt])
	if raw == "" {
		return time.Time{}, false
	}
	parsed, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return time.Time{}, false
	}
	return parsed.UTC(), true
}

// watermarkFor is the watermark persisted after a claim that began at
// probeStart: at least the overlap behind it, rounded down to the minute.
func watermarkFor(probeStart time.Time) time.Time {
	return probeStart.Add(-watermarkOverlap).UTC().Truncate(time.Minute)
}

// probe runs the modified-since probe when the plan allows it and the client
// supports it. It reports whether the probe positively confirmed that no page
// changed since the watermark; any other result (modified, unsupported, a
// provider or transport error) returns confirmed=false with a reason, so the
// claim fails open to the authoritative full read.
func (c *Collector) probe(ctx context.Context, client Client, cfg Config, plan cursorPlan) (confirmed bool, reason string) {
	if plan.probeSince == nil {
		return false, plan.reason
	}
	prober, ok := client.(ModifiedProber)
	if !ok {
		return false, reasonProbeFailed
	}
	modified, err := prober.ProbeModifiedSince(ctx, cfg.SpaceID, *plan.probeSince)
	if err != nil {
		return false, reasonProbeFailed
	}
	if modified {
		return false, reasonProbeModified
	}
	return true, reasonProbeMatch
}

// probeUnchanged ends a claim with zero facts after the probe saw nothing
// modified. The stored digest and full_at carry forward unchanged, so the
// age cap still measures from the last real full read; only the watermark
// moves up.
func probeUnchanged(claim sdk.Claim, startedAt, finishedAt time.Time, plan cursorPlan, state scopecursor.State) (sdk.Result, CursorOutcome) {
	fullAt, _ := fullAtOf(state)
	watermark := watermarkFor(startedAt)
	if state.WatermarkAt != nil && state.WatermarkAt.After(watermark) {
		watermark = state.WatermarkAt.UTC()
	}
	return unchangedResult(claim, startedAt, finishedAt), CursorOutcome{
		Update: &scopecursor.Update{
			CursorValue: state.CursorValue,
			WatermarkAt: watermark.Format(time.RFC3339),
			Metadata:    scopecursor.NewMetadata(plan.fingerprint, CursorDigestVersion, fullAt, nil),
		},
		Decision: scopecursor.DecisionUnchanged,
		Reason:   reasonProbeMatch,
	}
}

func unchangedResult(claim sdk.Claim, startedAt, finishedAt time.Time) sdk.Result {
	result := base(claim, sdk.ResultUnchanged, startedAt)
	result.Statuses = []sdk.Status{{
		Class:           sdk.StatusProgress,
		FactCount:       0,
		SourceLatencyMS: int(finishedAt.Sub(startedAt) / time.Millisecond),
	}}
	return result
}

// unconfirmedSentinel returns an explicit advance that clears watermark_at and
// metadata in core's cursor store so the next claim runs a full read.
func unconfirmedSentinel() *scopecursor.Update {
	return &scopecursor.Update{CursorValue: CursorUnconfirmedSentinel}
}

// isDegradedResult reports whether a committed result is partial or carries
// warning/partial status metadata that makes the snapshot unconfirmed.
func isDegradedResult(result sdk.Result) bool {
	if result.State == sdk.ResultPartial {
		return true
	}
	for _, status := range result.Statuses {
		if status.Partial || status.WarningCount > 0 || status.Class == sdk.StatusWarning {
			return true
		}
	}
	return false
}

// afterFullRead turns the result of an authoritative full read into the final
// result and cursor. A partial or degraded commit advances to the unconfirmed
// sentinel (clearing watermark and metadata so the next claim runs a full
// read); a clean complete read whose digest equals the stored one (under a
// trusted cursor) ends unchanged; any other clean complete read advances it.
func afterFullRead(claim sdk.Claim, startedAt, finishedAt time.Time, plan cursorPlan, state scopecursor.State, result sdk.Result, probeReason string) (sdk.Result, CursorOutcome) {
	switch result.State {
	case sdk.ResultPartial, sdk.ResultComplete:
	default:
		return result, CursorOutcome{}
	}
	if isDegradedResult(result) {
		reason := reasonPartial
		if result.State != sdk.ResultPartial {
			reason = reasonDegraded
		}
		return result, CursorOutcome{
			Update:   unconfirmedSentinel(),
			Decision: scopecursor.DecisionAdvanced,
			Reason:   reason,
		}
	}
	digest := result.Generation.FreshnessHint
	update := &scopecursor.Update{
		CursorValue: digest,
		WatermarkAt: watermarkFor(startedAt).Format(time.RFC3339),
		Metadata:    scopecursor.NewMetadata(plan.fingerprint, CursorDigestVersion, startedAt, nil),
	}
	if plan.resume && state.CursorValue != "" && state.CursorValue != CursorUnconfirmedSentinel && state.CursorValue == digest {
		return unchangedResult(claim, startedAt, finishedAt),
			CursorOutcome{Update: update, Decision: scopecursor.DecisionUnchanged, Reason: reasonDigestMatch}
	}
	decision, reason := plan.decision, plan.reason
	if plan.resume {
		decision, reason = scopecursor.DecisionAdvanced, probeReason
	}
	return result, CursorOutcome{Update: update, Decision: decision, Reason: reason}
}

// noCursor is the outcome of a claim that must not touch the cursor. It still
// reports an ignored malformed cursor so the diagnostic line is not lost.
func noCursor(in CursorInput) CursorOutcome {
	if in.InvalidReason != "" {
		return CursorOutcome{Decision: scopecursor.DecisionIgnoredInvalid, Reason: in.InvalidReason}
	}
	return CursorOutcome{}
}
