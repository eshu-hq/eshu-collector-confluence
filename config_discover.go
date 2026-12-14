// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package confluence

import (
	"strings"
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
	return nil
}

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
