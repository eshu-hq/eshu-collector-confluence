// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package confluence

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/eshu-hq/eshu-sdk/collector"
)

func documentsByID(t *testing.T, result sdk.Result) map[string]map[string]any {
	t.Helper()
	out := map[string]map[string]any{}
	for _, fact := range factsOfKind(result, FactKindDocument) {
		id, _ := fact.Payload["external_id"].(string)
		out[id] = fact.Payload
	}
	return out
}

func TestDocumentAncestorsSpaceKeyAndVersionAuthor(t *testing.T) {
	t.Parallel()

	site := newFakeSite(t)
	root := samplePage("1001", "Root")
	root.Version.AuthorID = "712020:account-1"
	root.AuthorID = "person@example.invalid"
	root.OwnerID = "owner@example.invalid"
	site.addPage(root)
	child := samplePage("1002", "Child")
	child.ParentID = "1001"
	child.Version.AuthorID = "712020:account-2"
	child.Ancestors = []PageAncestor{{ID: "1001"}}
	site.addPage(child)
	grandchild := samplePage("1003", "Grandchild")
	grandchild.ParentID = "1002"
	site.addPage(grandchild)

	outcome := collectOnce(t, site, testConfig(site), testClaim())
	assertHostAccepts(t, outcome)
	docs := documentsByID(t, outcome)
	if got := docs["1001"]["version_author_id"]; got != "712020:account-1" {
		t.Errorf("root version_author_id = %v, want opaque account id", got)
	}
	if got := docs["1001"]["space_key"]; got != "ENG" {
		t.Errorf("space_key = %v, want ENG from the space", got)
	}
	if ancestors := docs["1002"]["ancestors"]; fmt.Sprint(ancestors) != "[1001]" {
		t.Errorf("child ancestors = %v, want [1001]", ancestors)
	}
	if ancestors := docs["1003"]["ancestors"]; fmt.Sprint(ancestors) != "[1001 1002]" {
		t.Errorf("grandchild ancestors = %v, want root-to-parent [1001 1002]", ancestors)
	}
	raw, _ := json.Marshal(outcome.Facts)
	for _, leak := range []string{"person@example.invalid", "owner@example.invalid"} {
		if strings.Contains(string(raw), leak) {
			t.Errorf("personal email leaked into facts: %s", leak)
		}
	}
}

func multiSpaceSite(t *testing.T) *fakeSite {
	t.Helper()
	site := newFakeSite(t)
	site.addPage(samplePage("1001", "Eng Page"))
	site.addSpace(Space{ID: "999", Key: "OPS", Name: "Operations"})
	opsPage := samplePage("2001", "Ops Page")
	opsPage.SpaceID = "999"
	site.addPage(opsPage)
	return site
}

func TestMultiSpaceDiscoveryAllowDeny(t *testing.T) {
	t.Parallel()

	site := multiSpaceSite(t)
	discover := func(mutate func(*Config)) sdk.Result {
		cfg := testConfig(site)
		cfg.SpaceID = ""
		cfg.DiscoverSpaces = true
		if mutate != nil {
			mutate(&cfg)
		}
		return collectOnce(t, site, cfg, testClaim())
	}

	all := discover(nil)
	assertHostAccepts(t, all)
	if got := kindCounts(all)[FactKindDocument]; got != 2 {
		t.Fatalf("documents = %d, want both spaces' pages", got)
	}
	docs := documentsByID(t, all)
	if docs["2001"]["space_key"] != "OPS" || docs["1001"]["space_key"] != "ENG" {
		t.Errorf("space keys = %v/%v, want OPS/ENG", docs["2001"]["space_key"], docs["1001"]["space_key"])
	}
	source := factsOfKind(all, FactKindSource)[0].Payload
	labels, _ := source["labels"].([]any)
	if len(labels) != 2 {
		t.Errorf("source labels = %v, want both space keys", source["labels"])
	}
	if meta := source["source_metadata"].(map[string]any); meta["space_count"] != "2" {
		t.Errorf("space_count = %v, want 2", meta["space_count"])
	}
	if source["source_type"] != "confluence_spaces" {
		t.Errorf("source_type = %v, want confluence_spaces", source["source_type"])
	}

	denied := discover(func(cfg *Config) { cfg.SpaceDenylist = []string{"ops"} })
	if got := kindCounts(denied)[FactKindDocument]; got != 1 {
		t.Errorf("denylist documents = %d, want only ENG (denylist by key, case-insensitive)", got)
	}
	allowed := discover(func(cfg *Config) { cfg.SpaceAllowlist = []string{"999"} })
	docs = documentsByID(t, allowed)
	if len(docs) != 1 || docs["2001"] == nil {
		t.Errorf("allowlist-by-id documents = %v, want only the OPS page", docs)
	}
	allowedKey := discover(func(cfg *Config) { cfg.SpaceAllowlist = []string{"eng"} })
	if got := kindCounts(allowedKey)[FactKindDocument]; got != 1 {
		t.Errorf("allowlist-by-key documents = %d, want only ENG", got)
	}
}

func TestUpdatedSinceFiltersStalePages(t *testing.T) {
	t.Parallel()

	site := newFakeSite(t)
	old := samplePage("1001", "Old")
	old.Version.CreatedAt = "2026-08-01T00:00:00.000Z"
	site.addPage(old)
	fresh := samplePage("1002", "Fresh")
	fresh.Version.CreatedAt = "2026-09-20T00:00:00.000Z"
	site.addPage(fresh)

	cfg := testConfig(site)
	cfg.UpdatedSince = time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	outcome := collectOnce(t, site, cfg, testClaim())
	assertHostAccepts(t, outcome)
	docs := documentsByID(t, outcome)
	if len(docs) != 1 || docs["1002"] == nil {
		t.Fatalf("documents = %v, want only the fresh page inside the window", docs)
	}
	if outcome.State != sdk.ResultComplete {
		t.Errorf("State = %q, want complete: window filtering is not a read failure", outcome.State)
	}
	meta := outcome.Facts[0].Payload["source_metadata"].(map[string]any)
	if meta["failure_count"] != "0" {
		t.Errorf("failure_count = %v, want 0 for clean window filtering", meta["failure_count"])
	}
}

func TestUpdatedSinceConfigParsing(t *testing.T) {
	t.Parallel()

	raw := validRaw()
	raw["source"].(map[string]any)["updated_since"] = "2026-09-01T00:00:00Z"
	cfg, err := ParseConfig(raw, envFrom(basicEnv))
	if err != nil || cfg.UpdatedSince.IsZero() {
		t.Fatalf("RFC3339 updated_since: cfg=%+v err=%v", cfg.UpdatedSince, err)
	}
	raw["source"].(map[string]any)["updated_since"] = "30d"
	cfg, err = ParseConfig(raw, envFrom(basicEnv))
	if err != nil || cfg.UpdatedSinceLookback != 30*24*time.Hour {
		t.Fatalf("30d lookback: %v err=%v", cfg.UpdatedSinceLookback, err)
	}
	resolved := resolveUpdatedSince(cfg, testNow())
	if want := testNow().Add(-30 * 24 * time.Hour); !resolved.UpdatedSince.Equal(want) {
		t.Errorf("resolved cutoff = %v, want %v", resolved.UpdatedSince, want)
	}
	raw["source"].(map[string]any)["updated_since"] = "whenever"
	if _, err := ParseConfig(raw, envFrom(basicEnv)); err == nil {
		t.Error("updated_since=whenever accepted, want a config error")
	} else if ClassifyConfigError(err) != FailureInvalidConfig {
		t.Errorf("class = %q, want invalid-config", ClassifyConfigError(err))
	}
}

func TestListPageTreeCountsNonCurrentDescendantsSkipped(t *testing.T) {
	t.Parallel()

	site := newFakeSite(t)
	site.addPage(samplePage("1", "root"))
	archived := samplePage("2", "archived")
	archived.ParentID = "1"
	archived.Status = "archived"
	site.addPage(archived)
	draft := samplePage("3", "draft")
	draft.ParentID = "1"
	draft.Status = "draft"
	site.addPage(draft)
	current := samplePage("4", "current")
	current.ParentID = "1"
	site.addPage(current)

	client := newTestClient(t, site, Credentials{BearerToken: canaryToken})
	ids, skipped, truncated, err := client.ListPageTree(t.Context(), "1", 10, 100)
	if err != nil || truncated {
		t.Fatalf("ListPageTree err=%v truncated=%v", err, truncated)
	}
	if len(ids) != 2 || ids[0] != "1" || ids[1] != "4" {
		t.Errorf("ids = %v, want [1 4]", ids)
	}
	if skipped != 2 {
		t.Errorf("skipped = %d, want 2 (archived + draft counted, not silently dropped)", skipped)
	}

	cfg := testConfig(site)
	cfg.SpaceID, cfg.RootPageID = "", "1"
	outcome := collectOnce(t, site, cfg, testClaim())
	assertHostAccepts(t, outcome)
	meta := outcome.Facts[0].Payload["source_metadata"].(map[string]any)
	if meta["failure_count"] != "2" || outcome.State != sdk.ResultPartial {
		t.Errorf("failure_count = %v state %q, want 2/partial", meta["failure_count"], outcome.State)
	}
}

func TestMaxCursorPagesConfigurable(t *testing.T) {
	t.Parallel()

	site := newFakeSite(t)
	site.addPage(samplePage("1", "root"))
	var mu sync.Mutex
	counter := 0
	site.mu.Lock()
	site.override["/wiki/api/v2/spaces/12345/pages"] = func(w http.ResponseWriter, r *http.Request) bool {
		mu.Lock()
		counter++
		next := counter
		mu.Unlock()
		writeJSON(w, map[string]any{
			"results": []Page{},
			"_links":  map[string]string{"next": fmt.Sprintf("/wiki/api/v2/spaces/12345/pages?cursor=%d", next)},
		})
		return true
	}
	site.mu.Unlock()

	client, err := NewHTTPClient(HTTPClientConfig{
		BaseURL: site.baseURL(), Credentials: Credentials{BearerToken: canaryToken}, MaxCursorPages: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, truncated, err := client.ListSpacePages(t.Context(), "12345", 10, 1000)
	if err != nil || !truncated {
		t.Fatalf("ListSpacePages truncated=%v err=%v, want truncated at the configured backstop", truncated, err)
	}
	if got := len(site.recorded()); got != 2 {
		t.Errorf("requests = %d, want exactly the configured MaxCursorPages=2", got)
	}
}

func TestRedactionCanariesNeverLeakIntoFacts(t *testing.T) {
	t.Parallel()

	const credentialCanary = "CANARY-CREDENTIAL-9f27"
	const personalEmail = "jane.doe@example.invalid"
	site := newFakeSite(t)
	page := samplePage("1001", "Leak Probe")
	page.Body.Storage.Value = `<p><a href="https://user:hunter2@docs.example.invalid/x?token=` + credentialCanary +
		`&amp;ok=1">` + personalEmail + `</a> and ` +
		`<ac:structured-macro ac:name="jira"><ac:parameter ac:name="key">ZZ-9</ac:parameter></ac:structured-macro></p>`
	page.Version.AuthorID = "712020:00000000-0000-0000-0000-000000000009"
	page.AuthorID = personalEmail
	page.OwnerID = personalEmail
	site.addPage(page)

	cfg := testConfig(site)
	outcome := collectOnce(t, site, cfg, testClaim())
	assertHostAccepts(t, outcome)
	raw, _ := json.Marshal(outcome)
	for _, leak := range []string{credentialCanary, "hunter2", personalEmail, canaryToken, "user:hunter2@"} {
		if strings.Contains(string(raw), leak) {
			t.Errorf("canary %q leaked into emitted facts", leak)
		}
	}
	for _, fact := range outcome.Facts {
		if err := sdk.ValidateShareSafeKeys(fact.Payload); err != nil {
			t.Errorf("%s payload fails ValidateShareSafeKeys: %v", fact.Kind, err)
		}
	}
	links := factsOfKind(outcome, FactKindLink)
	var sawSanitized bool
	for _, link := range links {
		if link.Payload["target_uri"] == "https://docs.example.invalid/x?ok=1" {
			sawSanitized = true
			if link.Payload["anchor_text"] != nil {
				t.Errorf("email anchor emitted in plaintext: %v", link.Payload["anchor_text"])
			}
			if link.Payload["anchor_text_hash"] == nil {
				t.Error("email anchor hash missing; hash-only emission expected")
			}
		}
	}
	if !sawSanitized {
		t.Errorf("sanitized link missing; links = %v", links)
	}
	docs := documentsByID(t, outcome)
	if docs["1001"]["version_author_id"] != "712020:00000000-0000-0000-0000-000000000009" {
		t.Errorf("version_author_id = %v, want the opaque account id", docs["1001"]["version_author_id"])
	}
}

func TestDiscoverSpacesConfigBackCompat(t *testing.T) {
	t.Parallel()

	// Existing single-space config still parses unchanged.
	raw := validRaw()
	cfg, err := ParseConfig(raw, envFrom(basicEnv))
	if err != nil || cfg.DiscoverSpaces || cfg.SpaceID == "" {
		t.Fatalf("legacy space config: %+v err=%v", cfg, err)
	}
	// Discovery without a space id is valid; with list filters.
	raw = validRaw()
	source := raw["source"].(map[string]any)
	delete(source, "space_id")
	source["discover_spaces"] = true
	source["space_allowlist"] = []any{"ENG", "OPS"}
	source["space_denylist"] = "ARCHIVED"
	cfg, err = ParseConfig(raw, envFrom(basicEnv))
	if err != nil {
		t.Fatalf("discovery config err=%v", err)
	}
	if !cfg.DiscoverSpaces || len(cfg.SpaceAllowlist) != 2 || len(cfg.SpaceDenylist) != 1 {
		t.Errorf("discovery cfg = %+v", cfg)
	}
	// Discovery cannot combine with a root page.
	source["root_page_id"] = "42"
	if _, err := ParseConfig(raw, envFrom(basicEnv)); err == nil {
		t.Error("discover_spaces + root_page_id accepted, want a config error")
	}
	// max_cursor_pages under limits.
	raw = validRaw()
	raw["limits"] = map[string]any{"max_cursor_pages": 7}
	cfg, err = ParseConfig(raw, envFrom(basicEnv))
	if err != nil || cfg.MaxCursorPages != 7 {
		t.Errorf("max_cursor_pages = %d err=%v, want 7", cfg.MaxCursorPages, err)
	}
}

func TestMacroLinksRemainingBranches(t *testing.T) {
	t.Parallel()

	body := `<ac:structured-macro ac:name="include"><ac:link><ri:page ri:content-id="55"/></ac:link></ac:structured-macro>` +
		`<ac:structured-macro ac:name="jira"><a href="https://jira.example.invalid/browse/ZZ-1">ZZ-1</a></ac:structured-macro>` +
		`<ac:structured-macro><ac:parameter ac:name="url">https://docs.example.invalid/no-name</ac:parameter></ac:structured-macro>` +
		`<ac:structured-macro ac:name="link"><ac:parameter ac:name="href">https://docs.example.invalid/param</ac:parameter></ac:structured-macro>`
	links := extractLinks(body)
	byHref := map[string]extractedLink{}
	for _, link := range links {
		byHref[link.href] = link
	}
	if link := byHref["confluence:page:55"]; link.macroType != "include" {
		t.Errorf("include macro link = %+v, want macro_type include", link)
	}
	if link := byHref["https://jira.example.invalid/browse/ZZ-1"]; link.macroType != "jira" {
		t.Errorf("jira fallback link = %+v, want macro_type jira from inner anchor", link)
	}
	if _, ok := byHref["https://docs.example.invalid/no-name"]; !ok {
		t.Errorf("unnamed macro url-param link missing from %v", links)
	}
	if link := byHref["https://docs.example.invalid/param"]; link.macroType != "link" {
		t.Errorf("link macro param = %+v, want macro_type link", link)
	}
	if got := sanitizeTargetURI("confluence:page:1?token=sekrit&ok=1"); got != "confluence:page:1?ok=1" {
		t.Errorf("opaque sanitize = %q, want credential stripped", got)
	}
	if got := sanitizeTargetURI("https://docs.example.invalid/x?sessionid=abc&ok=1"); got != "https://docs.example.invalid/x?ok=1" {
		t.Errorf("session sanitize = %q", got)
	}
	if got := sanitizeTargetURI("not a uri at all"); got != "not a uri at all" {
		t.Errorf("no-scheme sanitize = %q, want unchanged", got)
	}
}

func TestListSpacesClientAndTruncation(t *testing.T) {
	t.Parallel()

	site := multiSpaceSite(t)
	client := newTestClient(t, site, Credentials{BearerToken: canaryToken})
	spaces, truncated, err := client.ListSpaces(t.Context(), 10, 100)
	if err != nil || truncated || len(spaces) != 2 {
		t.Fatalf("ListSpaces = %v truncated=%v err=%v, want both spaces", spaces, truncated, err)
	}
	_, truncated, err = client.ListSpaces(t.Context(), 10, 1)
	if err != nil || !truncated {
		t.Errorf("ListSpaces cap1 truncated=%v err=%v, want truncated", truncated, err)
	}
}

func TestConfigDiscoverBranches(t *testing.T) {
	t.Parallel()

	raw := validRaw()
	raw["source"].(map[string]any)["discover_spaces"] = "yes"
	if _, err := ParseConfig(raw, envFrom(basicEnv)); err == nil {
		t.Error("discover_spaces non-bool accepted, want error")
	}
	raw = validRaw()
	raw["source"].(map[string]any)["space_allowlist"] = []any{42}
	if _, err := ParseConfig(raw, envFrom(basicEnv)); err == nil {
		t.Error("space_allowlist numeric entry accepted, want error")
	}
	raw = validRaw()
	raw["source"].(map[string]any)["space_denylist"] = 42
	if _, err := ParseConfig(raw, envFrom(basicEnv)); err == nil {
		t.Error("space_denylist scalar accepted, want error")
	}
	if got := (&configError{class: "some-class"}).FailureClass(); got != "some-class" {
		t.Errorf("FailureClass = %q", got)
	}
	for _, bad := range []string{"0s", "-1h", "abc", "d", "1.5d"} {
		if _, err := parseLookback(bad); err == nil {
			t.Errorf("parseLookback(%q) accepted, want error", bad)
		}
	}
	if got, err := parseLookback("48h"); err != nil || got != 48*time.Hour {
		t.Errorf("parseLookback(48h) = %v, %v", got, err)
	}
}
