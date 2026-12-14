// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package confluence

import "strings"

// Document classes emitted on documentation_document. The value set matches
// the factschema documentation/v1 DocumentClass documented values.
const (
	DocumentClassRunbook      = "runbook"
	DocumentClassADR          = "adr"
	DocumentClassArchitecture = "architecture"
	DocumentClassGeneral      = "general"
)

// classifyDocument deterministically classifies a page as runbook, adr,
// architecture, or general from its labels (weight 3 per hit), title
// (weight 2), and heading texts (weight 1). The highest score wins; ties
// break adr over runbook over architecture, because an ADR mention is the
// most specific signal, and a zero score is general.
func classifyDocument(page Page, headings []string) string {
	scores := map[string]int{}
	for _, signal := range classSignals(page, headings) {
		for class, keywords := range classKeywords {
			for _, keyword := range keywords {
				if keywordMatches(signal.text, keyword) {
					scores[class] += signal.weight
				}
			}
		}
	}
	best := DocumentClassGeneral
	bestScore := 0
	for _, class := range []string{DocumentClassADR, DocumentClassRunbook, DocumentClassArchitecture} {
		if scores[class] > bestScore {
			best, bestScore = class, scores[class]
		}
	}
	return best
}

type classSignal struct {
	text   string
	weight int
}

func classSignals(page Page, headings []string) []classSignal {
	var signals []classSignal
	for _, label := range labelNames(page.Labels.Results) {
		signals = append(signals, classSignal{text: strings.ToLower(label), weight: 3})
	}
	signals = append(signals, classSignal{text: strings.ToLower(page.Title), weight: 2})
	for _, heading := range headings {
		signals = append(signals, classSignal{text: strings.ToLower(heading), weight: 1})
	}
	return signals
}

var classKeywords = map[string][]string{
	DocumentClassADR: {
		"adr", "architecture decision", "decision record",
	},
	DocumentClassRunbook: {
		"runbook", "playbook", "incident", "on-call", "oncall", "troubleshooting",
	},
	DocumentClassArchitecture: {
		"architecture", "system design", "design doc", "design document", "lld", "hld",
	},
}

// keywordMatches reports whether keyword appears in text. Short acronym
// keywords (adr, lld, hld) must appear as a whole token so ordinary words
// that merely contain the letters (for example "madrid") never classify a
// page; longer phrases match as substrings.
func keywordMatches(text, keyword string) bool {
	if len(keyword) > 3 {
		return strings.Contains(text, keyword)
	}
	for _, token := range tokenizeSignal(text) {
		if token == keyword {
			return true
		}
	}
	return false
}

func tokenizeSignal(text string) []string {
	return strings.FieldsFunc(text, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9')
	})
}

// safeAccountID returns an opaque source-system account id unchanged, or ""
// when the value looks like a personal email address: emitted facts carry
// account ids, never emails.
func safeAccountID(id string) string {
	id = strings.TrimSpace(id)
	if strings.Contains(id, "@") {
		return ""
	}
	return id
}

// documentAncestors returns the ordered ancestor page ids for a document:
// the provider-reported chain when present, else the direct parent alone
// (the snapshot derives full chains before facts are built; this keeps a
// directly-built page correct for its parent).
func documentAncestors(page Page) []string {
	if len(page.Ancestors) > 0 {
		out := make([]string, 0, len(page.Ancestors))
		for _, ancestor := range page.Ancestors {
			if id := strings.TrimSpace(ancestor.ID); id != "" {
				out = append(out, id)
			}
		}
		return out
	}
	if parent := strings.TrimSpace(page.ParentID); parent != "" {
		return []string{parent}
	}
	return nil
}
