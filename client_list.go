// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package confluence

import (
	"context"
	"net/url"
	"strconv"
	"strings"
)

// ListSpaces reads the visible Confluence spaces, bounded by the per-request
// limit and maxTotalSpaces across the whole cursor walk. The returned bool is
// true when the walk stopped (at the total cap, the configurable cursor-page
// backstop, or a repeated cursor) while the provider still had more to return.
func (c *HTTPClient) ListSpaces(ctx context.Context, limit int, maxTotalSpaces int) ([]Space, bool, error) {
	values := url.Values{}
	values.Set("limit", strconv.Itoa(limit))
	maxTotalSpaces = normalizedMaxTotalPages(maxTotalSpaces)

	var out []Space
	seen := map[string]struct{}{}
	endpoint := "/api/v2/spaces"
	fetched := 0
	for endpoint != "" {
		if fetched >= c.cursorLimit() {
			return out, true, nil
		}
		if _, repeated := seen[endpoint]; repeated {
			return out, true, nil
		}
		seen[endpoint] = struct{}{}
		var response struct {
			Results []Space `json:"results"`
			Links   Links   `json:"_links"`
		}
		if err := c.getJSON(ctx, endpoint, values, &response); err != nil {
			return nil, false, err
		}
		fetched++
		out = append(out, response.Results...)
		endpoint = response.Links.Next
		values = nil
		if len(out) >= maxTotalSpaces {
			truncated := len(out) > maxTotalSpaces || endpoint != ""
			return out[:maxTotalSpaces], truncated, nil
		}
	}
	return out, false, nil
}

// ListSpacePages reads current pages visible in a Confluence space, bounded by
// both the per-request limit and maxTotalPages across the whole cursor walk.
// The Confluence Cloud v2 bulk listing (`GET /api/v2/spaces/{id}/pages`)
// accepts only id, depth, sort, status, title, body-format, cursor, and
// limit, and its PageBulk results never carry labels, so the listing asks for
// lightweight metadata only (no body-format): each listed page's body,
// labels, and version are fetched exactly once by GetPage; see
// fetchListedPages. The returned bool is true when the walk stopped (at
// maxTotalPages, the cursor-page backstop, or a repeated cursor) while the
// provider still had more data to return; it is never a false positive from
// the walk's own natural end.
func (c *HTTPClient) ListSpacePages(ctx context.Context, spaceID string, limit int, maxTotalPages int) ([]Page, bool, error) {
	values := url.Values{}
	values.Set("status", "current")
	values.Set("limit", strconv.Itoa(limit))
	maxTotalPages = normalizedMaxTotalPages(maxTotalPages)

	var out []Page
	seen := map[string]struct{}{}
	endpoint := "/api/v2/spaces/" + url.PathEscape(spaceID) + "/pages"
	fetched := 0
	for endpoint != "" {
		if fetched >= c.cursorLimit() {
			return out, true, nil
		}
		if _, repeated := seen[endpoint]; repeated {
			return out, true, nil
		}
		seen[endpoint] = struct{}{}
		var response pageListResponse
		if err := c.getJSON(ctx, endpoint, values, &response); err != nil {
			return nil, false, err
		}
		fetched++
		out = append(out, response.Results...)
		endpoint = response.Links.Next
		values = nil
		if len(out) >= maxTotalPages {
			truncated := len(out) > maxTotalPages || endpoint != ""
			return out[:maxTotalPages], truncated, nil
		}
	}
	return out, false, nil
}

// ListPageTree returns the root page id and descendant page ids, bounded by
// both the per-request limit and maxTotalPages (including the root id itself)
// across the whole cursor walk. See ListSpacePages for the truncated contract.
// The skipped count reports descendants the provider returned but that are not
// current pages (a non-page type, an archived/draft/trashed or otherwise
// non-current status, or a blank id): they are counted here instead of being
// silently dropped, so the caller's partial accounting stays accurate.
func (c *HTTPClient) ListPageTree(ctx context.Context, rootPageID string, limit int, maxTotalPages int) ([]string, int, bool, error) {
	values := url.Values{}
	values.Set("limit", strconv.Itoa(limit))
	maxTotalPages = normalizedMaxTotalPages(maxTotalPages)

	ids := []string{rootPageID}
	skipped := 0
	seen := map[string]struct{}{}
	endpoint := "/api/v2/pages/" + url.PathEscape(rootPageID) + "/descendants"
	fetched := 0
	for endpoint != "" {
		if fetched >= c.cursorLimit() {
			return ids, skipped, true, nil
		}
		if _, repeated := seen[endpoint]; repeated {
			return ids, skipped, true, nil
		}
		seen[endpoint] = struct{}{}
		var response struct {
			Results []struct {
				ID     string `json:"id"`
				Type   string `json:"type"`
				Status string `json:"status"`
			} `json:"results"`
			Links Links `json:"_links"`
		}
		if err := c.getJSON(ctx, endpoint, values, &response); err != nil {
			return nil, 0, false, err
		}
		fetched++
		for _, result := range response.Results {
			if strings.TrimSpace(result.ID) == "" || !strings.EqualFold(result.Type, "page") ||
				(result.Status != "" && !strings.EqualFold(result.Status, "current")) {
				skipped++
				continue
			}
			ids = append(ids, result.ID)
		}
		endpoint = response.Links.Next
		values = nil
		if len(ids) >= maxTotalPages {
			truncated := len(ids) > maxTotalPages || endpoint != ""
			return ids[:maxTotalPages], skipped, truncated, nil
		}
	}
	return ids, skipped, false, nil
}

// normalizedMaxTotalPages defends the list walks against a caller that left
// the cap at zero.
func normalizedMaxTotalPages(value int) int {
	if value <= 0 {
		return defaultMaxTotalPages
	}
	return value
}

// cursorLimit returns the configured cursor-page backstop for one walk.
func (c *HTTPClient) cursorLimit() int {
	if c.maxCursorPages > 0 {
		return c.maxCursorPages
	}
	return maxCursorPages
}
