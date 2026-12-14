// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package confluence

import (
	"fmt"
	"strings"

	"golang.org/x/net/html"
)

// pageSection is one heading-delimited slice of a page body: the rendered
// storage fragment after its heading (the heading node itself is excluded
// from HTML and Plain, which carry only the section content), and the
// normalized plain text of that fragment. HeadingHTML keeps the rendered
// heading node so links inside the heading (`<h2><a ...>`) still emit as
// links of this section. HeadingText is credential-redacted before it feeds
// the anchor slug and the source refs.
type pageSection struct {
	ID           string
	HeadingText  string
	HeadingLevel int // 0 means the implicit root section (no heading)
	Anchor       string
	OrdinalPath  []int
	ParentID     string
	HTML         string
	HeadingHTML  string
	Plain        string
}

// splitSections splits a storage-format body into heading-structured
// sections on h1/h2/h3 elements. Content before the first heading forms the
// root section (heading text = the page title, anchor "body"); a body with
// no headings yields just that root section, and a body whose first block is
// a heading yields no empty root section. Ordinal paths are hierarchical.
// The root section occupies [1] whenever preamble content precedes the
// first heading, so that first h1 is [2], an h2 beneath it is [2 1], the
// next h2 is [2 2], and an h3 beneath that is [2 2 1]. When the body starts
// with a heading the empty root is dropped, so the first h1 is [1] and an
// h2 beneath it is [1 1]. A body the parser rejects yields one root section
// over the raw body. Heading text (page titles included) is redacted before
// it feeds anchors, source refs, or any emitted heading text.
func splitSections(body, pageTitle string) []pageSection {
	root, err := html.Parse(strings.NewReader(unescapeCDATA(body)))
	if err != nil {
		return []pageSection{{
			ID: "s1", HeadingText: redactPlainText(pageTitle), Anchor: "body",
			OrdinalPath: []int{1}, HTML: body, Plain: redactPlainText(plainText(body)),
		}}
	}
	bodyNode := findBodyNode(root)
	builder := &sectionBuilder{pageTitle: redactPlainText(pageTitle)}
	builder.beginRoot()
	processBlocks(bodyNode, builder)
	return builder.finish()
}

// sectionBuilder accumulates sections while walking blocks in document order.
type sectionBuilder struct {
	pageTitle string
	sections  []*pageSection
	current   *pageSection
	html      strings.Builder
	path      []int
	anchors   map[string]int
}

func (b *sectionBuilder) beginRoot() {
	b.anchors = map[string]int{}
	b.current = &pageSection{HeadingText: b.pageTitle, Anchor: "body", OrdinalPath: []int{1}}
	b.sections = append(b.sections, b.current)
	b.path = []int{1}
}

func (b *sectionBuilder) finish() []pageSection {
	b.flushCurrent()
	sections := b.sections
	// A leading empty root section (body started with a heading) is dropped;
	// every later section is kept even when its content is empty.
	if len(sections) > 1 && sections[0].HeadingLevel == 0 && strings.TrimSpace(sections[0].HTML) == "" {
		sections = sections[1:]
	}
	for i, section := range sections {
		section.ID = fmt.Sprintf("s%d", i+1)
		section.Plain = redactPlainText(strings.TrimSpace(plainText(section.HTML)))
		section.ParentID = parentSectionID(sections, i)
	}
	out := make([]pageSection, len(sections))
	for i, section := range sections {
		out[i] = *section
	}
	return out
}

// flushCurrent records the buffered HTML fragment on the current section.
func (b *sectionBuilder) flushCurrent() {
	if b.current == nil {
		return
	}
	b.current.HTML = b.html.String()
	b.html.Reset()
}

// startHeading opens a new section for a heading of the given level. The
// heading text is redacted before it feeds the anchor slug, and the rendered
// heading node is kept on the section so its links emit with the section.
func (b *sectionBuilder) startHeading(level int, headingText string, headingNode *html.Node) {
	headingText = redactPlainText(headingText)
	// A heading as the very first block discards the still-empty root
	// section, so the first heading starts at ordinal [1] (finish drops the
	// empty root).
	if len(b.sections) == 1 && b.current.HeadingLevel == 0 && strings.TrimSpace(b.html.String()) == "" {
		b.path = nil
	}
	b.flushCurrent()
	path := nextOrdinalPath(b.path, level)
	anchor := b.uniqueAnchor(sectionAnchor(headingText, path))
	b.current = &pageSection{
		HeadingText:  headingText,
		HeadingLevel: level,
		Anchor:       anchor,
		OrdinalPath:  path,
		HeadingHTML:  renderNode(headingNode),
	}
	b.sections = append(b.sections, b.current)
	b.path = path
}

// addBlock appends one rendered block to the current section's fragment.
func (b *sectionBuilder) addBlock(node *html.Node) {
	switch b.current {
	case nil:
		b.beginRoot()
	}
	b.html.WriteString(renderNode(node))
	b.html.WriteByte('\n')
}

// renderNode renders one node back to storage HTML, or "" when the renderer
// refuses it.
func renderNode(node *html.Node) string {
	if node == nil {
		return ""
	}
	var rendered strings.Builder
	if err := html.Render(&rendered, node); err != nil {
		return ""
	}
	return rendered.String()
}

func (b *sectionBuilder) uniqueAnchor(anchor string) string {
	b.anchors[anchor]++
	if count := b.anchors[anchor]; count > 1 {
		return fmt.Sprintf("%s-%d", anchor, count)
	}
	return anchor
}

// parentSectionID returns the nearest earlier section with a lower heading
// level (the root section, level 0, parents every top-level heading section
// that follows kept preamble content).
func parentSectionID(sections []*pageSection, index int) string {
	for j := index - 1; j >= 0; j-- {
		if sections[j].HeadingLevel < sections[index].HeadingLevel {
			return sections[j].ID
		}
	}
	return ""
}

// nextOrdinalPath advances the ordinal tracker for a heading at level and
// returns its hierarchical path. Jumps over a level (h1 then h3) pad the
// missing intermediate counters with 1.
func nextOrdinalPath(current []int, level int) []int {
	path := append([]int(nil), current...)
	switch {
	case len(path) == 0:
		path = make([]int, level)
		for i := range path {
			path[i] = 1
		}
	case level <= len(path):
		path = path[:level]
		path[level-1]++
	default:
		for len(path) < level-1 {
			path = append(path, 1)
		}
		path = append(path, 1)
	}
	return path
}

// processBlocks walks node's children in order, opening a section at every
// h1/h2/h3 and appending every other block (rendered) to the current one.
// Container elements (div/section/article/main) are flattened so a heading
// wrapped in a div still starts a section.
func processBlocks(node *html.Node, builder *sectionBuilder) {
	for child := node.FirstChild; child != nil; child = child.NextSibling {
		if child.Type != html.ElementNode {
			if child.Type == html.TextNode && strings.TrimSpace(child.Data) != "" {
				builder.addBlock(child)
			}
			continue
		}
		if level := headingLevel(child.Data); level > 0 {
			builder.startHeading(level, nodeText(child), child)
			continue
		}
		if isBlockContainer(child.Data) {
			processBlocks(child, builder)
			continue
		}
		builder.addBlock(child)
	}
}

func headingLevel(tag string) int {
	switch strings.ToLower(tag) {
	case "h1":
		return 1
	case "h2":
		return 2
	case "h3":
		return 3
	}
	return 0
}

func isBlockContainer(tag string) bool {
	switch strings.ToLower(tag) {
	case "div", "section", "article", "main":
		return true
	}
	return false
}

func findBodyNode(root *html.Node) *html.Node {
	var found *html.Node
	walkSubtree(root, func(node *html.Node) bool {
		if node.Type == html.ElementNode && node.Data == "body" {
			found = node
			return false
		}
		return true
	})
	if found == nil {
		return root
	}
	return found
}

// sectionAnchor normalizes a heading into a URL-style anchor slug: lowercase,
// runs of non-alphanumeric characters collapse to one hyphen, edges trimmed.
// A heading with no usable characters falls back to its ordinal path.
func sectionAnchor(heading string, ordinalPath []int) string {
	var slug strings.Builder
	lastHyphen := true // suppresses a leading hyphen
	for _, r := range strings.ToLower(heading) {
		switch {
		case r >= 'a' && r <= 'z' || r >= '0' && r <= '9':
			slug.WriteRune(r)
			lastHyphen = false
		case !lastHyphen:
			slug.WriteByte('-')
			lastHyphen = true
		}
	}
	anchor := strings.TrimRight(slug.String(), "-")
	if anchor == "" {
		parts := make([]string, len(ordinalPath))
		for i, n := range ordinalPath {
			parts[i] = fmt.Sprint(n)
		}
		return "section-" + strings.Join(parts, "-")
	}
	return anchor
}

// excerptOf bounds a plain-text excerpt used for the excerpt hash.
func excerptOf(plain string) string {
	const maxExcerptRunes = 280
	runes := []rune(plain)
	if len(runes) > maxExcerptRunes {
		return string(runes[:maxExcerptRunes])
	}
	return plain
}
