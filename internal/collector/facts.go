// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package collector

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	sdk "github.com/eshu-hq/eshu-sdk/collector"
	documentationv1 "github.com/eshu-hq/eshu-sdk/factschema/documentation/v1"
	"github.com/eshu-hq/eshu-sdk/factschema/identity"
)

const (
	// resultOverheadBytes reserves room in the result budget for the claim,
	// generation, and status envelope around the facts.
	resultOverheadBytes = 16 << 10
	// sourceReserveBytes reserves room for the documentation_source fact, which
	// is built last because its metadata counts what the pages produced.
	sourceReserveBytes = 8 << 10
)

// factBuilder turns one snapshot into SDK facts for one claim.
type factBuilder struct {
	claim      sdk.Claim
	cfg        Config
	observedAt time.Time
	telemetry  *Telemetry
}

// pageGroup is every fact one page produces and their encoded size.
type pageGroup struct {
	facts []sdk.Fact
	bytes int
}

// assembled is the fact set for one claim and what was left out of it.
type assembled struct {
	facts []sdk.Fact
	// spaceKeys carries the multi-space discovery keys for the source fact.
	spaceKeys []string
	// pageCount is the number of pages whose facts are in the result.
	pageCount int
	// skipped counts pages left out: unreadable, oversize, or over budget.
	skipped int
	// truncated reports the cursor walk or the result budget cut the page set.
	truncated bool
}

func (b factBuilder) documentID(page Page) string { return "doc:confluence:" + page.ID }

// assemble builds the source fact and every page's facts within the result
// byte budget. Pages are visited in id order and a page is included whole or
// not at all: the source fact's counts always describe the included pages.
func (b factBuilder) assemble(ctx context.Context, snap snapshot) (assembled, error) {
	out := assembled{skipped: snap.skipped, truncated: snap.truncated, spaceKeys: snap.spaceKeys}
	budget := b.cfg.MaxResultBytes - resultOverheadBytes - sourceReserveBytes
	used := 0
	var pageFacts []sdk.Fact
	for _, page := range snap.pages {
		if err := ctx.Err(); err != nil {
			return assembled{}, err
		}
		if len(page.Body.Storage.Value) > b.cfg.MaxPageBytes {
			out.skipped++
			b.telemetry.RecordPagesSkipped(ctx, SkipReasonOversizePage, 1)
			continue
		}
		group, err := b.pageFacts(page, snap.spaceKeyFor(page))
		if err != nil {
			return assembled{}, err
		}
		if used+group.bytes > budget {
			// Skip this page and keep trying smaller later ones: the choice is
			// deterministic because pages are visited in id order.
			out.skipped++
			out.truncated = true
			b.telemetry.RecordPagesSkipped(ctx, SkipReasonResultBudget, 1)
			continue
		}
		used += group.bytes
		pageFacts = append(pageFacts, group.facts...)
		out.pageCount++
	}
	source, err := b.sourceFact(snap.space, out)
	if err != nil {
		return assembled{}, err
	}
	out.facts = append([]sdk.Fact{source}, pageFacts...)
	return out, nil
}

func (b factBuilder) sourceID() string { return b.claim.Scope.ID }

// discoverExternalID is the stable documentation_source identity for
// multi-space discovery, derived from the configured site host rather than
// whichever space the sweep happened to read first: adding or archiving a
// space never mutates it, and a sweep that selects zero spaces still stamps
// a non-empty external id. The claim scope id is the fallback when the base
// URL carries no host.
func (b factBuilder) discoverExternalID() string {
	if parsed, err := url.Parse(b.cfg.BaseURL); err == nil {
		if host := strings.ToLower(parsed.Host); host != "" {
			return "site:" + host
		}
	}
	return b.claim.Scope.ID
}

func (b factBuilder) sourceFact(space Space, state assembled) (sdk.Fact, error) {
	externalID := firstNonEmpty(space.ID, b.cfg.RootPageID)
	if b.cfg.DiscoverSpaces {
		externalID = b.discoverExternalID()
	}
	metadata := map[string]string{
		"page_count":       strconv.Itoa(state.pageCount),
		"failure_count":    strconv.Itoa(state.skipped),
		"sync_status":      syncStatus(state.skipped),
		"coverage_warning": coverageWarning(state.truncated),
		"max_total_pages":  strconv.Itoa(normalizedMaxTotalPages(b.cfg.MaxTotalPages)),
	}
	if len(state.spaceKeys) > 1 {
		metadata["space_count"] = strconv.Itoa(len(state.spaceKeys))
	}
	labels := state.spaceKeys
	if len(labels) == 0 {
		labels = nonEmptyStrings(firstNonEmpty(space.Key, b.cfg.SpaceKey))
	}
	payload, err := encodeSource(documentationv1.Source{
		SourceID:       b.sourceID(),
		SourceSystem:   SourceSystem,
		ExternalID:     externalID,
		DisplayName:    strPtr(firstNonEmpty(space.Name, space.Key, b.cfg.RootPageID, externalID)),
		BaseURI:        strPtr(b.cfg.BaseURL),
		SourceType:     strPtr(b.sourceType()),
		Labels:         labels,
		ACLSummary:     partialACL(sourceACLPartialCause),
		SourceMetadata: metadata,
	})
	if err != nil {
		return sdk.Fact{}, fmt.Errorf("encode documentation_source: %w", err)
	}
	key := identity.StableID(FactKindSource, map[string]any{
		"source_id":     b.sourceID(),
		"source_system": SourceSystem,
		"external_id":   externalID,
	})
	return b.fact(FactKindSource, SchemaVersion, key, payload, b.cfg.BaseURL, externalID), nil
}

func (b factBuilder) sourceType() string {
	if b.cfg.DiscoverSpaces {
		return "confluence_spaces"
	}
	if b.cfg.SpaceID != "" {
		return "confluence_space"
	}
	return "confluence_page_tree"
}

// pageFacts builds the document, section, and link facts for one page. The
// body splits into heading-structured sections; each section's content is
// normalized plain text and its text_hash is computed over that plain text,
// never the raw storage HTML. Links attach to the section they were found in.
func (b factBuilder) pageFacts(page Page, spaceKey string) (pageGroup, error) {
	body := page.Body.Storage.Value
	format := firstNonEmpty(page.Body.Storage.Representation, "storage")
	revision := strconv.Itoa(page.Version.Number)
	documentID := b.documentID(page)
	uri := canonicalURI(b.cfg.BaseURL, page)
	sections := splitSections(body, page.Title)

	var facts []sdk.Fact
	documentPayload, err := encodeDocument(documentv1(b.sourceID(), documentID, revision, format, uri, page, spaceKey, sectionHeadings(sections)))
	if err != nil {
		return pageGroup{}, fmt.Errorf("encode documentation_document: %w", err)
	}
	documentKey := identity.StableID(FactKindDocument, map[string]any{
		"source_id":   b.sourceID(),
		"document_id": documentID,
		"external_id": page.ID,
		"revision_id": revision,
	})
	facts = append(facts, b.fact(FactKindDocument, SchemaVersion, documentKey, documentPayload, uri, page.ID))

	linkSeq := 0
	for _, sec := range sections {
		textHash := hashText(sec.Plain)
		excerptHash := hashText(excerptOf(sec.Plain))
		section := documentationv1.Section{
			DocumentID:      documentID,
			RevisionID:      revision,
			SectionID:       sec.ID,
			SectionAnchor:   strPtr(sec.Anchor),
			HeadingText:     strPtr(sec.HeadingText),
			OrdinalPath:     sec.OrdinalPath,
			Content:         strPtr(sec.Plain),
			ContentFormat:   strPtr("text"),
			TextHash:        strPtr(textHash),
			ExcerptHash:     strPtr(excerptHash),
			ParentSectionID: strPtr(sec.ParentID),
			SourceStartRef:  strPtr("storage:" + sec.Anchor),
			SourceEndRef:    strPtr("storage:" + sec.Anchor),
			SourceMetadata:  map[string]string{"source_format": format},
		}
		if sec.HeadingLevel > 0 {
			level := sec.HeadingLevel
			section.HeadingLevel = &level
		}
		sectionPayload, err := encodeSection(section)
		if err != nil {
			return pageGroup{}, fmt.Errorf("encode documentation_section: %w", err)
		}
		sectionKey := identity.StableID(FactKindSection, map[string]any{
			"document_id":    documentID,
			"revision_id":    revision,
			"section_id":     sec.ID,
			"section_anchor": sec.Anchor,
			"ordinal_path":   sec.OrdinalPath,
			"text_hash":      textHash,
			"excerpt_hash":   excerptHash,
		})
		facts = append(facts, b.fact(FactKindSection, SectionSchemaVersion, sectionKey, sectionPayload, uri, page.ID))

		// Links inside the heading itself (`<h2><a ...>`) belong to this
		// section and precede its body links in document order.
		sectionLinks := extractLinks(sec.HeadingHTML)
		sectionLinks = append(sectionLinks, extractLinks(sec.HTML)...)
		for _, link := range sectionLinks {
			linkSeq++
			linkID := "link:" + strconv.Itoa(linkSeq)
			kind := link.targetKind
			if kind == "" {
				kind = targetKind(link.href)
			}
			linkPayload, err := encodeLink(documentationv1.Link{
				DocumentID:     documentID,
				RevisionID:     strPtr(revision),
				SectionID:      strPtr(sec.ID),
				LinkID:         linkID,
				TargetURI:      link.href,
				TargetKind:     strPtr(kind),
				AnchorText:     anchorTextPtr(link.text),
				AnchorTextHash: strPtr(hashText(link.text)),
				MacroType:      strPtr(link.macroType),
			})
			if err != nil {
				return pageGroup{}, fmt.Errorf("encode documentation_link: %w", err)
			}
			linkKey := identity.StableID(FactKindLink, map[string]any{
				"document_id": documentID,
				"revision_id": revision,
				"section_id":  sec.ID,
				"link_id":     linkID,
				"target_uri":  link.href,
			})
			facts = append(facts, b.fact(FactKindLink, SchemaVersion, linkKey, linkPayload, uri, page.ID))
		}
	}
	size, err := encodedSize(facts)
	if err != nil {
		return pageGroup{}, err
	}
	return pageGroup{facts: facts, bytes: size}, nil
}

func sectionHeadings(sections []pageSection) []string {
	headings := make([]string, 0, len(sections))
	for _, sec := range sections {
		if sec.HeadingLevel > 0 {
			headings = append(headings, sec.HeadingText)
		}
	}
	return headings
}

// anchorTextPtr returns the plaintext anchor text, or nil when the text is
// empty or is itself a personal email address (hash-only then).
func anchorTextPtr(text string) *string {
	if text == "" || isEmailLikeAnchor(text) {
		return nil
	}
	redacted := redactPlainText(text)
	return &redacted
}

func documentv1(sourceID, documentID, revision, format, uri string, page Page, spaceKey string, headings []string) documentationv1.Document {
	var owners []documentationv1.OwnerRef
	if owner := safeAccountID(firstNonEmpty(page.OwnerID, page.AuthorID)); owner != "" {
		owners = []documentationv1.OwnerRef{{Kind: strPtr("confluence_user"), ID: strPtr(owner)}}
	}
	return documentationv1.Document{
		DocumentID:       documentID,
		SourceID:         strPtr(sourceID),
		ExternalID:       strPtr(page.ID),
		RevisionID:       strPtr(revision),
		CanonicalURI:     strPtr(uri),
		Title:            strPtr(redactPlainText(page.Title)),
		ParentDocumentID: strPtr(parentDocumentID(page.ParentID)),
		DocumentType:     strPtr("page"),
		Format:           strPtr(format),
		Labels:           labelNames(page.Labels.Results),
		OwnerRefs:        owners,
		ACLSummary:       partialACL(pageACLPartialCause),
		SourceMetadata: map[string]string{
			"space_id":  page.SpaceID,
			"status":    page.Status,
			"owner_id":  safeAccountID(page.OwnerID),
			"author_id": safeAccountID(page.AuthorID),
		},
		ContentHash:       strPtr(hashText(page.Body.Storage.Value)),
		DocumentUpdatedAt: strPtr(page.Version.CreatedAt),
		DocumentClass:     strPtr(classifyDocument(page, headings)),
		Ancestors:         documentAncestors(page),
		SpaceKey:          strPtr(spaceKey),
		VersionAuthorID:   strPtr(safeAccountID(page.Version.AuthorID)),
	}
}

// fact wraps one payload in an SDK fact bound to the claim's scope and
// generation.
func (b factBuilder) fact(kind, schemaVersion, key string, payload map[string]any, uri, recordID string) sdk.Fact {
	return sdk.Fact{
		Kind:             kind,
		SchemaVersion:    schemaVersion,
		StableKey:        key,
		SourceConfidence: sdk.SourceConfidenceObserved,
		ObservedAt:       b.observedAt,
		SourceRef: sdk.SourceRef{
			SourceSystem: b.claim.SourceSystem,
			ScopeID:      b.claim.Scope.ID,
			GenerationID: b.claim.GenerationID,
			FactKey:      key,
			URI:          uri,
			RecordID:     recordID,
		},
		Payload: payload,
	}
}

func encodedSize(facts []sdk.Fact) (int, error) {
	total := 0
	for _, fact := range facts {
		raw, err := json.Marshal(fact)
		if err != nil {
			return 0, fmt.Errorf("encode %s fact: %w", fact.Kind, err)
		}
		total += len(raw) + 1
	}
	return total, nil
}

func syncStatus(skipped int) string {
	if skipped > 0 {
		return "partial"
	}
	return "complete"
}

// Coverage warning values on the source fact, matching the in-tree collector.
const (
	coverageComplete  = "complete"
	coverageTruncated = "truncated"
)

func coverageWarning(truncated bool) string {
	if truncated {
		return coverageTruncated
	}
	return coverageComplete
}

// freshnessHint is an exact identity for the content of one fact set. The core
// store skips a snapshot whose hint equals the active generation's, so the
// hint must change whenever any emitted kind, stable key, or payload changes.
// ExtractorVersion and the declared schema versions are folded in so a new
// collector release stores a fresh generation. Timestamps and the generation
// id are excluded: they differ on every claim and carry no content.
func freshnessHint(facts []sdk.Fact) string {
	type entry struct{ kind, key, payload string }
	entries := make([]entry, 0, len(facts))
	for _, fact := range facts {
		raw, err := json.Marshal(fact.Payload)
		if err != nil {
			raw = nil
		}
		entries = append(entries, entry{fact.Kind, fact.StableKey, string(raw)})
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].kind != entries[j].kind {
			return entries[i].kind < entries[j].kind
		}
		return entries[i].key < entries[j].key
	})
	hash := sha256.New()
	_, _ = fmt.Fprintf(hash, "confluence-extractor:%s\x00%s\x00%s\x00", ExtractorVersion, SchemaVersion, SectionSchemaVersion)
	for _, item := range entries {
		_, _ = fmt.Fprintf(hash, "%s\x00%s\x00%s\x01", item.kind, item.key, item.payload)
	}
	return "sha256:" + hex.EncodeToString(hash.Sum(nil))
}
