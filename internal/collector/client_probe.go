// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package collector

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"time"
)

const (
	// probeSort asks the v2 space-pages listing for the most recently modified
	// page first; the listing's version.createdAt is that page's last
	// modification time.
	probeSort = "-modified-date"
	// probeOperation labels probe requests in the per-claim request counts so
	// they are never mistaken for a full listing.
	probeOperation = "probe_modified"
)

// ErrProbeUnsupported means the modified-since probe cannot give a trustworthy
// answer for this space (an empty listing or an unreadable modification time).
// The caller must treat it like any probe failure and run the full scan.
var ErrProbeUnsupported = errors.New("confluence modified-since probe unsupported")

// ModifiedProber is the optional Client capability behind the host cursor
// watermark: one cheap request that says whether any current page in a space
// was modified at or after a time. A Client that does not implement it is
// always read in full.
type ModifiedProber interface {
	ProbeModifiedSince(ctx context.Context, spaceID string, since time.Time) (modified bool, err error)
}

// ProbeModifiedSince reports whether the most recently modified current page
// of the space was modified at or after since. It reads one record. It can
// miss changes that remove a page from the current listing (trash, archive,
// move out of the space) and permission changes, so a caller must not rely on
// it alone: the collector bounds that blind spot with a periodic full scan.
func (c *HTTPClient) ProbeModifiedSince(ctx context.Context, spaceID string, since time.Time) (bool, error) {
	values := url.Values{}
	values.Set("status", "current")
	values.Set("sort", probeSort)
	values.Set("limit", "1")
	var response struct {
		Results []struct {
			Version struct {
				CreatedAt string `json:"createdAt"`
			} `json:"version"`
		} `json:"results"`
	}
	endpoint := "/api/v2/spaces/" + url.PathEscape(spaceID) + "/pages"
	if err := c.getJSON(ctx, endpoint, values, &response); err != nil {
		return false, err
	}
	if len(response.Results) == 0 {
		// An empty listing is also what a fully deleted space looks like, so
		// it can never confirm "nothing changed".
		return false, ErrProbeUnsupported
	}
	modifiedAt, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(response.Results[0].Version.CreatedAt))
	if err != nil {
		return false, ErrProbeUnsupported
	}
	return !modifiedAt.Before(since), nil
}
