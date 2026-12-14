// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package confluence

import (
	"strconv"
	"strings"
	"time"
)

// parseDiscoverSpaces reads the optional multi-space discovery keys from the
// source block: discover_spaces plus the space allowlist/denylist. Entries
// match a space by id or by key (keys case-insensitively). Absent keys leave
// the single-space / page-tree defaults untouched, so existing configs parse
// and behave exactly as before.
func parseDiscoverSpaces(cfg *Config, source map[string]any) error {
	value, present := source["discover_spaces"]
	if present && value != nil {
		enabled, ok := value.(bool)
		if !ok {
			return invalid("source.discover_spaces must be a boolean")
		}
		cfg.DiscoverSpaces = enabled
	}
	allowlist, err := stringListValue(source, "source", "space_allowlist")
	if err != nil {
		return err
	}
	denylist, err := stringListValue(source, "source", "space_denylist")
	if err != nil {
		return err
	}
	cfg.SpaceAllowlist = allowlist
	cfg.SpaceDenylist = denylist
	return parseUpdatedSinceValue(cfg, source)
}

// parseUpdatedSinceValue reads the optional incremental-sync watermark from
// the source block. The value is either an RFC3339 timestamp or a lookback
// duration understood by time.ParseDuration, optionally with a trailing "d"
// for days (for example "30d"). A lookback is resolved to an absolute cutoff
// against the claim's start time at collect time, because ParseConfig has no
// clock. An unparseable value is a config error naming the key, never the
// value's surroundings beyond the key itself.
func parseUpdatedSinceValue(cfg *Config, source map[string]any) error {
	raw, err := stringValue(source, "source", "updated_since")
	if err != nil {
		return err
	}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	if parsed, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		cfg.UpdatedSince = parsed.UTC()
		return nil
	}
	lookback, err := parseLookback(raw)
	if err != nil {
		return invalid("source.updated_since must be an RFC3339 timestamp or a lookback duration such as 24h or 30d")
	}
	cfg.UpdatedSinceLookback = lookback
	return nil
}

// parseLookback parses a duration with an optional trailing days suffix.
func parseLookback(raw string) (time.Duration, error) {
	if strings.HasSuffix(raw, "d") {
		days, err := strconv.Atoi(strings.TrimSuffix(raw, "d"))
		if err != nil || days <= 0 {
			return 0, errInvalidLookback
		}
		return time.Duration(days) * 24 * time.Hour, nil
	}
	parsed, err := time.ParseDuration(raw)
	if err != nil || parsed <= 0 {
		if err == nil {
			err = errInvalidLookback
		}
		return 0, err
	}
	return parsed, nil
}

var errInvalidLookback = invalid("source.updated_since must be an RFC3339 timestamp or a lookback duration such as 24h or 30d")

// stringListValue reads an optional list-of-strings config value. A single
// string is accepted as a one-entry list (YAML authors often write one entry
// inline); numbers are rejected rather than coerced, because a space id
// written as a bare number in a list is far more likely a typo than intent.
func stringListValue(block map[string]any, path, key string) ([]string, error) {
	value, present := block[key]
	if !present || value == nil {
		return nil, nil
	}
	switch typed := value.(type) {
	case string:
		if strings.TrimSpace(typed) == "" {
			return nil, nil
		}
		return []string{strings.TrimSpace(typed)}, nil
	case []any:
		out := make([]string, 0, len(typed))
		for _, item := range typed {
			text, ok := item.(string)
			if !ok {
				return nil, invalid("%s.%s must be a list of strings", path, key)
			}
			if strings.TrimSpace(text) != "" {
				out = append(out, strings.TrimSpace(text))
			}
		}
		return out, nil
	case []string:
		return typed, nil
	default:
		return nil, invalid("%s.%s must be a list of strings", path, key)
	}
}

// resolveUpdatedSince folds a configured lookback into an absolute cutoff
// against now, for callers that did not resolve it at collect time. A
// configured absolute timestamp always wins.
func resolveUpdatedSince(cfg Config, now time.Time) Config {
	if cfg.UpdatedSince.IsZero() && cfg.UpdatedSinceLookback > 0 {
		cfg.UpdatedSince = now.Add(-cfg.UpdatedSinceLookback).UTC()
	}
	return cfg
}
