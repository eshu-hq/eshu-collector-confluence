// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package collector

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
)

// snapshot is the bounded page set read for one claimed scope.
type snapshot struct {
	space Space
	// spaceKeys holds every synced space's key (multi-space discovery), in
	// selected-id order; empty in single-space and page-tree modes.
	spaceKeys []string
	// spaceKeyByPage maps a page id to its space's key for the
	// documentation_document space_key field.
	spaceKeyByPage map[string]string
	// pages holds the latest current version of each readable page, sorted by
	// page id so output order never depends on provider or worker timing.
	pages []Page
	// skipped counts pages left out because the credential cannot read them.
	skipped int
	// truncated reports that a cursor walk stopped before the provider ran out.
	truncated bool
}

// spaceKeyFor returns the space key recorded for a page, falling back to the
// snapshot space's key.
func (s snapshot) spaceKeyFor(page Page) string {
	if key := s.spaceKeyByPage[page.ID]; key != "" {
		return key
	}
	return s.space.Key
}

// readSnapshot lists and fetches the bounded page set for the configured
// target: discovered spaces, one space, or one root page tree.
func readSnapshot(ctx context.Context, client Client, cfg Config, telemetry *Telemetry) (snapshot, error) {
	if cfg.DiscoverSpaces {
		return readDiscoveredSpaces(ctx, client, cfg, telemetry)
	}
	if cfg.SpaceID != "" {
		return readSpace(ctx, client, cfg, telemetry)
	}
	return readPageTree(ctx, client, cfg, telemetry)
}

// readDiscoveredSpaces syncs every space ListSpaces returns that the
// allowlist/denylist selects, plus an explicitly configured SpaceID when it
// was not discovered. Pages merge sorted by id; skipped and truncated
// accumulate across spaces so the source fact reports the whole sweep.
func readDiscoveredSpaces(ctx context.Context, client Client, cfg Config, telemetry *Telemetry) (snapshot, error) {
	spaces, truncated, err := client.ListSpaces(ctx, cfg.PageLimit, cfg.MaxTotalPages)
	if err != nil {
		return snapshot{}, fmt.Errorf("list confluence spaces: %w", err)
	}
	selected := selectSpaces(spaces, cfg.SpaceAllowlist, cfg.SpaceDenylist)
	known := make(map[string]bool, len(selected))
	for _, space := range selected {
		known[space.ID] = true
	}
	out := snapshot{truncated: truncated, spaceKeyByPage: map[string]string{}}
	mergeSpaceKeys := func(snap snapshot) {
		for id, key := range snap.spaceKeyByPage {
			out.spaceKeyByPage[id] = key
		}
	}
	spaceSet := false
	for _, space := range selected {
		knownSpace := space
		snap, err := readSpaceKnown(ctx, client, cfg, space.ID, &knownSpace, telemetry)
		if err != nil {
			if errors.Is(err, ErrPermissionDenied) {
				// One unreadable space must not abort the whole sweep:
				// count it skipped so the result is partial and the
				// remaining readable spaces still sync.
				out.skipped++
				telemetry.RecordPagesSkipped(ctx, SkipReasonPermissionDenied, 1)
				continue
			}
			return snapshot{}, err
		}
		if !spaceSet {
			out.space = snap.space
			spaceSet = true
		}
		out.spaceKeys = append(out.spaceKeys, firstNonEmpty(snap.space.Key, snap.space.ID))
		out.pages = append(out.pages, snap.pages...)
		out.skipped += snap.skipped
		out.truncated = out.truncated || snap.truncated
		mergeSpaceKeys(snap)
	}
	if cfg.SpaceID != "" && !known[cfg.SpaceID] {
		snap, err := readSpace(ctx, client, cfg, telemetry)
		switch {
		case err != nil && errors.Is(err, ErrPermissionDenied):
			out.skipped++
			telemetry.RecordPagesSkipped(ctx, SkipReasonPermissionDenied, 1)
		case err != nil:
			return snapshot{}, err
		default:
			if !spaceSet {
				out.space = snap.space
			}
			out.spaceKeys = append(out.spaceKeys, firstNonEmpty(snap.space.Key, snap.space.ID))
			out.pages = append(out.pages, snap.pages...)
			out.skipped += snap.skipped
			out.truncated = out.truncated || snap.truncated
			mergeSpaceKeys(snap)
		}
	}
	pages, _, _ := latestCurrentPages(out.pages)
	out.pages = pages
	return out, nil
}

func readSpace(ctx context.Context, client Client, cfg Config, telemetry *Telemetry) (snapshot, error) {
	return readSpaceKnown(ctx, client, cfg, cfg.SpaceID, nil, telemetry)
}

// readSpaceKnown reads one space. When known is non-nil (multi-space
// discovery already listed the space) the GetSpace call is skipped. The v2
// bulk listing carries no body or labels, so every listed page's body,
// labels, and version are fetched exactly once by GetPage; see
// fetchListedPages.
func readSpaceKnown(ctx context.Context, client Client, cfg Config, spaceID string, known *Space, telemetry *Telemetry) (snapshot, error) {
	space := Space{ID: spaceID}
	if known != nil {
		space = *known
	} else {
		fetchedSpace, err := client.GetSpace(ctx, spaceID)
		if err != nil {
			return snapshot{}, fmt.Errorf("get confluence space: %w", err)
		}
		space = fetchedSpace
	}
	space = Space{
		ID: cleanText(space.ID), Key: cleanText(space.Key),
		Name: cleanText(space.Name), Status: cleanText(space.Status),
	}
	listed, truncated, err := client.ListSpacePages(ctx, spaceID, cfg.PageLimit, cfg.MaxTotalPages)
	if err != nil {
		return snapshot{}, fmt.Errorf("list confluence space pages: %w", err)
	}
	listedPages := make([]Page, 0, len(listed))
	skipped := 0
	for _, page := range listed {
		page = cleanPage(page)
		if strings.TrimSpace(page.ID) == "" {
			skipped++
			telemetry.RecordPagesSkipped(ctx, SkipReasonMissingID, 1)
			continue
		}
		listedPages = append(listedPages, page)
	}
	fetched, fetchSkipped, err := fetchListedPages(ctx, client, listedPages, cfg.FetchConcurrency)
	if err != nil {
		return snapshot{}, err
	}
	telemetry.RecordPagesSkipped(ctx, SkipReasonPermissionDenied, fetchSkipped)
	skipped += fetchSkipped
	pages := make([]Page, 0, len(fetched))
	for _, item := range fetched {
		pages = append(pages, mergePageDetails(listedPages[item.index], item.page))
	}
	current, droppedMissing, droppedNonCurrent := latestCurrentPages(pages)
	telemetry.RecordPagesSkipped(ctx, SkipReasonMissingID, droppedMissing)
	telemetry.RecordPagesSkipped(ctx, SkipReasonNonCurrent, droppedNonCurrent)
	skipped += droppedMissing + droppedNonCurrent
	key := firstNonEmpty(space.Key, cfg.SpaceKey)
	byPage := make(map[string]string, len(current))
	for _, page := range current {
		if key != "" {
			byPage[page.ID] = key
		}
	}
	return snapshot{
		space:          space,
		pages:          applyAncestors(current),
		spaceKeyByPage: byPage,
		skipped:        skipped,
		truncated:      truncated,
	}, nil
}

func readPageTree(ctx context.Context, client Client, cfg Config, telemetry *Telemetry) (snapshot, error) {
	ids, listSkipped, truncated, err := client.ListPageTree(ctx, cfg.RootPageID, cfg.PageLimit, cfg.MaxTotalPages)
	if err != nil {
		return snapshot{}, fmt.Errorf("list confluence page tree: %w", err)
	}
	telemetry.RecordPagesSkipped(ctx, SkipReasonMissingID, listSkipped.MissingID)
	telemetry.RecordPagesSkipped(ctx, SkipReasonNonPage, listSkipped.NonPage)
	telemetry.RecordPagesSkipped(ctx, SkipReasonNonCurrent, listSkipped.NonCurrent)
	fetched, skipped, err := fetchPages(ctx, client, ids, cfg.FetchConcurrency)
	if err != nil {
		return snapshot{}, err
	}
	telemetry.RecordPagesSkipped(ctx, SkipReasonPermissionDenied, skipped)
	skipped += listSkipped.Total()
	pages := make([]Page, 0, len(fetched))
	for _, item := range fetched {
		pages = append(pages, item.page)
	}
	current, droppedMissing, droppedNonCurrent := latestCurrentPages(pages)
	telemetry.RecordPagesSkipped(ctx, SkipReasonMissingID, droppedMissing)
	telemetry.RecordPagesSkipped(ctx, SkipReasonNonCurrent, droppedNonCurrent)
	skipped += droppedMissing + droppedNonCurrent
	return snapshot{
		space:     Space{ID: firstSpaceID(pages), Key: cfg.SpaceKey},
		pages:     applyAncestors(current),
		skipped:   skipped,
		truncated: truncated,
	}, nil
}

// fetchedPage is one successfully fetched page and the position of its id in
// the input list.
type fetchedPage struct {
	index int
	page  Page
}

// fetchPages fetches page details with at most workers requests in flight. A
// page the credential cannot read is skipped and counted. Results keep input
// order. The first failure stops new fetches from being dispatched but lets the
// requests already in flight finish, and the failure at the lowest input index
// wins. Pages are dispatched in input order, so every index below a failing one
// was already dispatched and the winner does not depend on worker timing.
func fetchPages(ctx context.Context, client Client, ids []string, workers int) ([]fetchedPage, int, error) {
	stubs := make([]Page, len(ids))
	for index, id := range ids {
		stubs[index] = Page{ID: id}
	}
	return fetchListedPages(ctx, client, stubs, workers)
}

// fetchListedPages is fetchPages over already-listed pages: every page is
// fetched exactly once with GetPage (the v2 bulk listing carries no body or
// labels, so no listed page can be reused as-is), and its outcome keeps the
// input index. Listed fields still merge under the detail response, so a
// sparse detail never erases data the listing returned.
func fetchListedPages(ctx context.Context, client Client, listed []Page, workers int) ([]fetchedPage, int, error) {
	ids := make([]string, len(listed))
	for index, page := range listed {
		ids[index] = page.ID
	}
	if workers < 1 {
		workers = 1
	}
	type outcome struct {
		page    Page
		denied  bool
		err     error
		started bool
	}
	outcomes := make([]outcome, len(ids))
	failed := make(chan struct{})
	var failOnce sync.Once

	jobs := make(chan int)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for index := range jobs {
				page, err := client.GetPage(ctx, ids[index])
				outcomes[index].started = true
				switch {
				case err == nil:
					outcomes[index].page = cleanPage(page)
				case errors.Is(err, ErrPermissionDenied):
					outcomes[index].denied = true
				default:
					outcomes[index].err = fmt.Errorf("get confluence page: %w", err)
					failOnce.Do(func() { close(failed) })
				}
			}
		}()
	}
dispatch:
	for index := range ids {
		select {
		case jobs <- index:
		case <-failed:
			break dispatch
		case <-ctx.Done():
			break dispatch
		}
	}
	close(jobs)
	wg.Wait()

	// The caller's context failing outranks any fetch error it caused.
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	for index := range outcomes {
		if outcomes[index].err != nil {
			return nil, 0, outcomes[index].err
		}
	}
	fetched := make([]fetchedPage, 0, len(ids))
	skipped := 0
	for index, item := range outcomes {
		switch {
		case item.denied:
			skipped++
		case item.started:
			fetched = append(fetched, fetchedPage{index: index, page: item.page})
		}
	}
	return fetched, skipped, nil
}

// mergePageDetails fills fields the detail response left empty from the list
// response, so a sparse detail never erases data the list already returned.
func mergePageDetails(listed Page, detail Page) Page {
	if detail.ID == "" {
		detail.ID = listed.ID
	}
	if detail.Status == "" {
		detail.Status = listed.Status
	}
	if detail.Title == "" {
		detail.Title = listed.Title
	}
	if detail.SpaceID == "" {
		detail.SpaceID = listed.SpaceID
	}
	if detail.ParentID == "" {
		detail.ParentID = listed.ParentID
	}
	if detail.OwnerID == "" {
		detail.OwnerID = listed.OwnerID
	}
	if detail.AuthorID == "" {
		detail.AuthorID = listed.AuthorID
	}
	if detail.Version.Number == 0 {
		detail.Version = listed.Version
	}
	if detail.Body.Storage.Value == "" {
		detail.Body = listed.Body
	}
	if len(detail.Labels.Results) == 0 {
		detail.Labels = listed.Labels
	}
	if len(detail.Ancestors) == 0 {
		detail.Ancestors = listed.Ancestors
	}
	if detail.Links.Base == "" {
		detail.Links.Base = listed.Links.Base
	}
	if detail.Links.WebUI == "" {
		detail.Links.WebUI = listed.Links.WebUI
	}
	return detail
}

// latestCurrentPages keeps the highest-version current page for each id and
// returns them sorted by id. Pages without an id cannot be identified and
// non-current pages (archived, draft, trashed) are dropped and counted in the
// returned dropped tallies, so the snapshot's skipped count stays accurate
// instead of silently swallowing them. A superseded duplicate of a kept page
// is not counted: the page itself is in the snapshot.
func latestCurrentPages(pages []Page) ([]Page, int, int) {
	latest := map[string]Page{}
	droppedMissing := 0
	droppedNonCurrent := 0
	for _, page := range pages {
		if strings.TrimSpace(page.ID) == "" {
			droppedMissing++
			continue
		}
		if page.Status != "" && page.Status != "current" {
			droppedNonCurrent++
			continue
		}
		if existing, ok := latest[page.ID]; !ok || page.Version.Number > existing.Version.Number {
			latest[page.ID] = page
		}
	}
	out := make([]Page, 0, len(latest))
	for _, page := range latest {
		out = append(out, page)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, droppedMissing, droppedNonCurrent
}

func firstSpaceID(pages []Page) string {
	for _, page := range pages {
		if strings.TrimSpace(page.SpaceID) != "" {
			return page.SpaceID
		}
	}
	return ""
}

// cleanPage strips characters the store cannot hold from every provider string
// the facts will carry.
func cleanPage(page Page) Page {
	page.ID = cleanText(page.ID)
	page.Status = cleanText(page.Status)
	page.Title = cleanText(page.Title)
	page.SpaceID = cleanText(page.SpaceID)
	page.ParentID = cleanText(page.ParentID)
	page.OwnerID = cleanText(page.OwnerID)
	page.AuthorID = cleanText(page.AuthorID)
	page.Version.CreatedAt = cleanText(page.Version.CreatedAt)
	page.Version.AuthorID = cleanText(page.Version.AuthorID)
	page.Body.Storage.Value = cleanText(page.Body.Storage.Value)
	page.Body.Storage.Representation = cleanText(page.Body.Storage.Representation)
	page.Links.Base = cleanText(page.Links.Base)
	page.Links.WebUI = cleanText(page.Links.WebUI)
	// A nil labels result stays nil: it means the field was absent (for
	// example in a listing), which mergePageDetails must distinguish from a
	// present-but-empty result.
	if page.Labels.Results != nil {
		labels := make([]Label, 0, len(page.Labels.Results))
		for _, label := range page.Labels.Results {
			labels = append(labels, Label{Name: cleanText(label.Name)})
		}
		page.Labels = labelResults{Results: labels}
	}
	ancestors := make([]PageAncestor, 0, len(page.Ancestors))
	for _, ancestor := range page.Ancestors {
		if id := cleanText(ancestor.ID); id != "" {
			ancestors = append(ancestors, PageAncestor{ID: id})
		}
	}
	page.Ancestors = ancestors
	return page
}
