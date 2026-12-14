// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package confluence

import (
	"sort"
	"strings"
	"time"
)

// selectSpaces cleans discovered spaces, drops blank ids and non-current
// (archived) spaces, applies the allowlist (empty means all) and denylist by
// space id or key (keys case-insensitively), dedupes by id, and sorts by id so
// the sweep order is deterministic.
func selectSpaces(spaces []Space, allowlist, denylist []string) []Space {
	var out []Space
	seen := map[string]struct{}{}
	for _, space := range spaces {
		space = Space{
			ID: cleanText(space.ID), Key: cleanText(space.Key),
			Name: cleanText(space.Name), Status: cleanText(space.Status),
		}
		if space.ID == "" || strings.EqualFold(space.Status, "archived") {
			continue
		}
		if len(allowlist) > 0 && !spaceMatches(space, allowlist) {
			continue
		}
		if spaceMatches(space, denylist) {
			continue
		}
		if _, dup := seen[space.ID]; dup {
			continue
		}
		seen[space.ID] = struct{}{}
		out = append(out, space)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func spaceMatches(space Space, values []string) bool {
	for _, value := range values {
		if space.ID == value || (space.Key != "" && strings.EqualFold(space.Key, value)) {
			return true
		}
	}
	return false
}

// pageNeedsDetailFetch reports whether a listed page is missing data only a
// GetPage call can supply: its storage body, its version, or its labels
// field. A present-but-empty labels result counts as present; a nil result
// (field absent from the listing) counts as missing.
func pageNeedsDetailFetch(page Page) bool {
	if strings.TrimSpace(page.Body.Storage.Value) == "" {
		return true
	}
	if page.Version.Number == 0 {
		return true
	}
	return page.Labels.Results == nil
}

// pageBeforeCutoff reports whether the page's current version predates the
// incremental cutoff. An unparseable or absent timestamp cannot prove the
// page stale, so it is kept.
func pageBeforeCutoff(page Page, cutoff time.Time) bool {
	if cutoff.IsZero() {
		return false
	}
	createdAt, err := time.Parse(time.RFC3339Nano, page.Version.CreatedAt)
	if err != nil {
		return false
	}
	return createdAt.Before(cutoff)
}

// filterUpdatedSince drops pages outside the incremental window. Filtered
// pages are not counted in skipped: the window is an operator-chosen sync
// scope, not a read failure.
func filterUpdatedSince(pages []Page, cutoff time.Time) []Page {
	if cutoff.IsZero() {
		return pages
	}
	out := make([]Page, 0, len(pages))
	for _, page := range pages {
		if !pageBeforeCutoff(page, cutoff) {
			out = append(out, page)
		}
	}
	return out
}

// applyAncestors fills each page's ancestor chain: the provider-reported
// chain when present, otherwise the chain derived by walking ParentID links
// within the snapshot (ordered root to direct parent). A parent outside the
// snapshot simply ends the derived chain.
func applyAncestors(pages []Page) []Page {
	byID := make(map[string]Page, len(pages))
	for _, page := range pages {
		byID[page.ID] = page
	}
	for i := range pages {
		if len(pages[i].Ancestors) > 0 {
			continue
		}
		var chain []string
		seen := map[string]struct{}{pages[i].ID: {}}
		for parent := pages[i].ParentID; parent != ""; {
			if _, dup := seen[parent]; dup {
				break
			}
			seen[parent] = struct{}{}
			chain = append(chain, parent)
			next, ok := byID[parent]
			if !ok {
				break
			}
			parent = next.ParentID
		}
		for left, right := 0, len(chain)-1; left < right; left, right = left+1, right-1 {
			chain[left], chain[right] = chain[right], chain[left]
		}
		for _, id := range chain {
			pages[i].Ancestors = append(pages[i].Ancestors, PageAncestor{ID: id})
		}
	}
	return pages
}
