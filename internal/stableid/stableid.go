// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package stableid

import "github.com/eshu-hq/eshu-sdk/factschema/identity"

// Fact kinds the stable keys are derived for. They are the fact_type values
// the in-tree helpers hash, so they must not change.
const (
	sourceKind   = "documentation_source"
	documentKind = "documentation_document"
	sectionKind  = "documentation_section"
	linkKind     = "documentation_link"
)

// Source returns the stable key of a documentation_source fact.
func Source(sourceID, sourceSystem, externalID string) string {
	return identity.StableID(sourceKind, map[string]any{
		"source_id":     sourceID,
		"source_system": sourceSystem,
		"external_id":   externalID,
	})
}

// Document returns the stable key of a documentation_document fact.
func Document(sourceID, documentID, externalID, revisionID string) string {
	return identity.StableID(documentKind, map[string]any{
		"source_id":   sourceID,
		"document_id": documentID,
		"external_id": externalID,
		"revision_id": revisionID,
	})
}

// SectionIdentity carries the fields that identify one documentation section
// revision.
type SectionIdentity struct {
	DocumentID    string
	RevisionID    string
	SectionID     string
	SectionAnchor string
	OrdinalPath   []int
	TextHash      string
	ExcerptHash   string
}

// Section returns the stable key of a documentation_section fact.
func Section(id SectionIdentity) string {
	return identity.StableID(sectionKind, map[string]any{
		"document_id":    id.DocumentID,
		"revision_id":    id.RevisionID,
		"section_id":     id.SectionID,
		"section_anchor": id.SectionAnchor,
		"ordinal_path":   id.OrdinalPath,
		"text_hash":      id.TextHash,
		"excerpt_hash":   id.ExcerptHash,
	})
}

// LinkIdentity carries the fields that identify one documentation link.
type LinkIdentity struct {
	DocumentID string
	RevisionID string
	SectionID  string
	LinkID     string
	TargetURI  string
}

// Link returns the stable key of a documentation_link fact.
func Link(id LinkIdentity) string {
	return identity.StableID(linkKind, map[string]any{
		"document_id": id.DocumentID,
		"revision_id": id.RevisionID,
		"section_id":  id.SectionID,
		"link_id":     id.LinkID,
		"target_uri":  id.TargetURI,
	})
}
