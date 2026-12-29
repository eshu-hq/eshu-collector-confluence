// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package collector

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	sdk "github.com/eshu-hq/eshu-sdk/collector"
)

// countingClient is a Client fake that counts GetPage calls, for the
// single-body-fetch proofs.
type countingClient struct {
	listed       []Page
	detail       map[string]Page
	getPageCalls atomic.Int32
	listCalls    atomic.Int32
}

func (c *countingClient) GetSpace(context.Context, string) (Space, error) {
	return Space{ID: "12345", Key: "ENG", Name: "Engineering"}, nil
}

func (c *countingClient) ListSpaces(context.Context, int, int) ([]Space, bool, error) {
	return []Space{{ID: "12345", Key: "ENG", Name: "Engineering"}}, false, nil
}

func (c *countingClient) ListSpacePages(context.Context, string, int, int) ([]Page, bool, error) {
	c.listCalls.Add(1)
	return c.listed, false, nil
}

func (c *countingClient) ListPageTree(context.Context, string, int, int) ([]string, PageTreeSkips, bool, error) {
	ids := make([]string, 0, len(c.listed))
	for _, page := range c.listed {
		ids = append(ids, page.ID)
	}
	return ids, PageTreeSkips{}, false, nil
}

func (c *countingClient) GetPage(_ context.Context, id string) (Page, error) {
	c.getPageCalls.Add(1)
	return c.detail[id], nil
}

func countingConfig() Config {
	return Config{
		BaseURL:          "https://confluence.example.invalid/wiki",
		SpaceID:          "12345",
		PageLimit:        100,
		MaxTotalPages:    5000,
		ClaimTimeout:     time.Minute,
		FetchConcurrency: 2,
		MaxPageBytes:     defaultMaxPageBytes,
		MaxResultBytes:   defaultMaxResultBytes,
		MaxResponseBytes: defaultMaxResponseBytes,
	}
}

func completeListedPage(id, title, body string) Page {
	return Page{
		ID: id, Status: "current", Title: title, SpaceID: "12345",
		Version: PageVersion{Number: 1, CreatedAt: "2026-09-01T10:00:00.000Z"},
		Body:    PageBody{Storage: BodyRepresentation{Value: body, Representation: "storage"}},
		Labels:  labelResults{Results: []Label{{Name: "runbook"}}},
	}
}

// TestListedBodyIsFetchedOnce proves the single-fetch contract against the
// real Confluence Cloud v2 API: the bulk listing carries no body or labels,
// so Collect issues exactly one GetPage per listed page — never zero (a
// listed page has no body to reuse) and never two body transfers for the
// same page. Sparse detail responses still merge under listed fields.
func TestListedBodyIsFetchedOnce(t *testing.T) {
	t.Parallel()

	body := `<p>Only <a href="https://docs.example.invalid/once">once</a></p>`
	complete := &countingClient{
		listed: []Page{
			completeListedPage("1001", "One", body),
			completeListedPage("1002", "Two", body),
		},
		detail: map[string]Page{
			"1001": completeListedPage("1001", "One", body),
			"1002": completeListedPage("1002", "Two", body),
		},
	}
	cfg := countingConfig()
	outcome := (&Collector{Config: cfg, Client: complete, Clock: fixedClock()}).Collect(t.Context(), testClaim())
	if outcome.State != sdk.ResultComplete {
		t.Fatalf("State = %q, want complete (statuses %#v)", outcome.State, outcome.Statuses)
	}
	assertHostAccepts(t, outcome)
	if got := complete.getPageCalls.Load(); got != 2 {
		t.Errorf("GetPage calls = %d, want exactly one per listed page (2)", got)
	}
	if got := kindCounts(outcome)[FactKindDocument]; got != 2 {
		t.Errorf("documents = %d, want both listed pages", got)
	}

	sparseListed := completeListedPage("1001", "One", "")
	sparseListed.Labels = labelResults{} // labels field absent
	sparse := &countingClient{
		listed: []Page{sparseListed},
		detail: map[string]Page{"1001": completeListedPage("1001", "One", body)},
	}
	outcome = (&Collector{Config: cfg, Client: sparse, Clock: fixedClock()}).Collect(t.Context(), testClaim())
	if got := sparse.getPageCalls.Load(); got != 1 {
		t.Errorf("GetPage calls = %d, want exactly 1 for the sparse listed page", got)
	}
	if got := kindCounts(outcome)[FactKindDocument]; got != 1 {
		t.Errorf("documents = %d, want the detail-fetched page", got)
	}
}

func factsOfKind(result sdk.Result, kind string) []sdk.Fact {
	var out []sdk.Fact
	for _, fact := range result.Facts {
		if fact.Kind == kind {
			out = append(out, fact)
		}
	}
	return out
}

func TestSplitSectionsByHeadings(t *testing.T) {
	t.Parallel()

	body := `<p>preamble <a href="https://docs.example.invalid/pre">pre</a></p>` +
		`<h1>Getting Started</h1><p>intro</p>` +
		`<h2>Install Steps!</h2><p>do it</p>` +
		`<h3>Deep Dive</h3><p>details</p>` +
		`<h2>Install Steps!</h2><p>again</p>` +
		`<h1>Usage</h1><p>use it</p>`
	sections := splitSections(body, "Page Title")
	type want struct {
		id, heading, anchor, parent, plain string
		level                              int
		ordinal                            []int
	}
	wants := []want{
		{id: "s1", heading: "Page Title", anchor: "body", parent: "", plain: "preamble pre", level: 0, ordinal: []int{1}},
		{id: "s2", heading: "Getting Started", anchor: "getting-started", parent: "s1", plain: "intro", level: 1, ordinal: []int{2}},
		{id: "s3", heading: "Install Steps!", anchor: "install-steps", parent: "s2", plain: "do it", level: 2, ordinal: []int{2, 1}},
		{id: "s4", heading: "Deep Dive", anchor: "deep-dive", parent: "s3", plain: "details", level: 3, ordinal: []int{2, 1, 1}},
		{id: "s5", heading: "Install Steps!", anchor: "install-steps-2", parent: "s2", plain: "again", level: 2, ordinal: []int{2, 2}},
		{id: "s6", heading: "Usage", anchor: "usage", parent: "s1", plain: "use it", level: 1, ordinal: []int{3}},
	}
	if len(sections) != len(wants) {
		t.Fatalf("sections = %d, want %d: %+v", len(sections), len(wants), sections)
	}
	for i, want := range wants {
		got := sections[i]
		if got.ID != want.id || got.HeadingText != want.heading || got.Anchor != want.anchor ||
			got.ParentID != want.parent || got.Plain != want.plain || got.HeadingLevel != want.level ||
			!reflect.DeepEqual(got.OrdinalPath, want.ordinal) {
			t.Errorf("section %d = %+v, want %+v", i, got, want)
		}
	}

	// A body starting with a heading has no empty root section, and its first
	// h1 is ordinal [1].
	sections = splitSections(`<h1>Top</h1><p>x</p><h2>Sub</h2><p>y</p>`, "T")
	if len(sections) != 2 || sections[0].HeadingLevel != 1 || !reflect.DeepEqual(sections[0].OrdinalPath, []int{1}) ||
		!reflect.DeepEqual(sections[1].OrdinalPath, []int{1, 1}) {
		t.Errorf("heading-first sections = %+v, want h1 [1] then h2 [1 1]", sections)
	}

	// A heading level jump pads intermediate counters with 1.
	sections = splitSections(`<h1>A</h1><p>x</p><h3>C</h3><p>y</p>`, "T")
	if len(sections) != 2 || !reflect.DeepEqual(sections[1].OrdinalPath, []int{1, 1, 1}) {
		t.Errorf("level-jump sections = %+v, want second ordinal [1 1 1]", sections)
	}

	// No headings: one clean root section.
	sections = splitSections(`<p>only <b>text</b></p>`, "My Title")
	if len(sections) != 1 || sections[0].HeadingLevel != 0 || sections[0].Anchor != "body" ||
		sections[0].HeadingText != "My Title" || sections[0].Plain != "only text" ||
		!reflect.DeepEqual(sections[0].OrdinalPath, []int{1}) {
		t.Errorf("no-heading sections = %+v, want one root section", sections)
	}
}

func TestHeadingSectionFactsCarryPlainTextHash(t *testing.T) {
	t.Parallel()

	body := `<h1>Run the Thing</h1><p>first <b>bold</b> step</p><h2>Rollback</h2><p>undo it</p>`
	client := &countingClient{listed: []Page{completeListedPage("1001", "Ops", body)}}
	outcome := (&Collector{Config: countingConfig(), Client: client, Clock: fixedClock()}).Collect(t.Context(), testClaim())
	assertHostAccepts(t, outcome)
	sections := factsOfKind(outcome, FactKindSection)
	if len(sections) != 2 {
		t.Fatalf("section facts = %d, want 2", len(sections))
	}
	first := sections[0].Payload
	if first["heading_text"] != "Run the Thing" || first["heading_level"] != float64(1) {
		t.Errorf("first section heading = %v/%v, want Run the Thing/1", first["heading_text"], first["heading_level"])
	}
	if first["content"] != "first bold step" {
		t.Errorf("content = %q, want normalized plain text", first["content"])
	}
	if first["text_hash"] != hashText("first bold step") {
		t.Errorf("text_hash = %v, want hash of plain text %s", first["text_hash"], hashText("first bold step"))
	}
	if first["text_hash"] == hashText(first["content"].(string)+"<p>") {
		t.Error("text_hash computed over raw HTML")
	}
	if first["content_format"] != "text" {
		t.Errorf("content_format = %v, want text", first["content_format"])
	}
	second := sections[1].Payload
	if second["heading_level"] != float64(2) || second["section_anchor"] != "rollback" {
		t.Errorf("second section = %v/%v, want level 2 anchor rollback", second["heading_level"], second["section_anchor"])
	}
	ordinal, _ := second["ordinal_path"].([]any)
	if len(ordinal) != 2 || ordinal[0] != float64(1) || ordinal[1] != float64(1) {
		t.Errorf("ordinal_path = %v, want [1 1]", second["ordinal_path"])
	}
	doc := factsOfKind(outcome, FactKindDocument)[0].Payload
	if doc["document_class"] != "runbook" {
		t.Errorf("document_class = %v, want runbook (label)", doc["document_class"])
	}
}

func TestClassifyDocument(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		page     Page
		headings []string
		want     string
	}{
		{"runbook label", Page{Title: "X", Labels: labelResults{Results: []Label{{Name: "runbook"}}}}, nil, "runbook"},
		{"adr title", Page{Title: "ADR-0007: Use Postgres"}, nil, "adr"},
		{"adr heading phrase", Page{Title: "Storage choice"}, []string{"Architecture Decision Record"}, "adr"},
		{"architecture heading", Page{Title: "Platform"}, []string{"System Design Overview"}, "architecture"},
		{"architecture title", Page{Title: "Architecture LLD"}, nil, "architecture"},
		{"general", Page{Title: "Team Offsite Notes"}, []string{"Agenda"}, "general"},
		{"madrid is not adr", Page{Title: "Madrid travel notes"}, nil, "general"},
		{"label beats heading", Page{Title: "X", Labels: labelResults{Results: []Label{{Name: "runbook"}}}}, []string{"System Design"}, "runbook"},
	}
	for _, tc := range cases {
		if got := classifyDocument(tc.page, tc.headings); got != tc.want {
			t.Errorf("%s: classify = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestExtractLinksMacrosAndSanitization(t *testing.T) {
	t.Parallel()

	body := `<ac:structured-macro ac:name="jira"><ac:parameter ac:name="key">ABC-123</ac:parameter></ac:structured-macro>` +
		`<ac:structured-macro ac:name="jira"><ac:parameter ac:name="jqlQuery">project = XY AND status = Done</ac:parameter></ac:structured-macro>` +
		`<ac:structured-macro ac:name="code"><ac:plain-text-body>curl https://example.invalid/run?token=sekrit&amp;mode=fast now</ac:plain-text-body></ac:structured-macro>` +
		`<ac:link><ri:page ri:space-key="ENG" ri:content-title="Design Notes"/><ac:plain-text-link-body>Design</ac:plain-text-link-body></ac:link>` +
		`<p><ri:page ri:content-id="777"/></p>` +
		`<a href="https://github.com/eshu-hq/eshu">code</a>` +
		`<a href="https://user:pw@docs.example.invalid/x?password=hunter2&amp;ok=1">dirty</a>`
	links := extractLinks(body)
	byHrefPrefix := map[string]extractedLink{}
	for _, link := range links {
		byHrefPrefix[link.href] = link
	}
	jira, ok := byHrefPrefix["jira://ABC-123"]
	if !ok || jira.macroType != "jira" || jira.targetKind != "work_item" {
		t.Errorf("jira key link = %+v (present %v), want jira/work_item jira://ABC-123", jira, ok)
	}
	if jira.text == "" {
		t.Error("jira link anchor text is empty, want plaintext")
	}
	jqlFound := false
	for _, link := range links {
		if strings.HasPrefix(link.href, "jira://search?q=") && link.macroType == "jira" && link.targetKind == "work_item" {
			if strings.Contains(link.href, " ") {
				t.Errorf("jql href not escaped: %q", link.href)
			}
			jqlFound = true
		}
		if strings.Contains(link.href, "sekrit") || strings.Contains(link.href, "hunter2") || strings.Contains(link.href, "pw@") {
			t.Errorf("credential leaked into href %q", link.href)
		}
	}
	if !jqlFound {
		t.Errorf("jql jira link missing from %v", links)
	}
	codeFound := false
	for _, link := range links {
		if link.macroType == "code" {
			codeFound = true
			if link.href != "https://example.invalid/run?mode=fast" {
				t.Errorf("code macro href = %q, want credential param stripped", link.href)
			}
			if link.text != link.href {
				t.Errorf("code macro anchor = %q, want plaintext URL", link.text)
			}
		}
	}
	if !codeFound {
		t.Error("code macro link missing")
	}
	if link, ok := byHrefPrefix["confluence:page-title:ENG/Design Notes"]; !ok || link.text != "Design" {
		t.Errorf("ri:page space/title link = %+v (present %v)", link, ok)
	}
	if _, ok := byHrefPrefix["confluence:page:777"]; !ok {
		t.Errorf("standalone ri:page link missing from %v", links)
	}
	if link, ok := byHrefPrefix["https://github.com/eshu-hq/eshu"]; !ok || targetKind(link.href) != "repository" {
		t.Errorf("github link = %+v (present %v), want repository kind", link, ok)
	}
	if _, ok := byHrefPrefix["https://docs.example.invalid/x?ok=1"]; !ok {
		t.Errorf("sanitized dirty link missing; links = %v", links)
	}
}

func TestMacroLinkFactsCarryPlaintextAnchor(t *testing.T) {
	t.Parallel()

	body := `<p>See <ac:structured-macro ac:name="jira"><ac:parameter ac:name="key">ABC-123</ac:parameter></ac:structured-macro> now</p>`
	client := &countingClient{listed: []Page{completeListedPage("1001", "Refs", body)}}
	outcome := (&Collector{Config: countingConfig(), Client: client, Clock: fixedClock()}).Collect(t.Context(), testClaim())
	assertHostAccepts(t, outcome)
	links := factsOfKind(outcome, FactKindLink)
	if len(links) != 1 {
		t.Fatalf("link facts = %d, want the jira macro link", len(links))
	}
	payload := links[0].Payload
	if payload["macro_type"] != "jira" || payload["target_kind"] != "work_item" ||
		payload["target_uri"] != "jira://ABC-123" {
		t.Errorf("link payload = %v, want jira/work_item/jira://ABC-123", payload)
	}
	if payload["anchor_text"] == nil || payload["anchor_text_hash"] == nil {
		t.Errorf("anchor fields = %v/%v, want plaintext and hash", payload["anchor_text"], payload["anchor_text_hash"])
	}
	raw, _ := json.Marshal(payload)
	if strings.Contains(string(raw), "owner_id") {
		t.Errorf("unexpected owner field in link payload: %s", raw)
	}
}
