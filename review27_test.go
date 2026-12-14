// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package confluence

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	sdk "github.com/eshu-hq/eshu-sdk/collector"
)

// TestArbiterOlderPagesRemainInCompleteSnapshot is the arbiter regression
// for the removed updated_since window: every claim is a full snapshot, so
// older pages still present in the space are emitted alongside fresh ones
// as a complete result with no trusted-deletion stamp.
func TestArbiterOlderPagesRemainInCompleteSnapshot(t *testing.T) {
	t.Parallel()

	site := newFakeSite(t)
	old := samplePage("1001", "Old")
	old.Version.CreatedAt = "2026-08-01T00:00:00.000Z"
	site.addPage(old)
	fresh := samplePage("1002", "Fresh")
	fresh.Version.CreatedAt = "2026-09-20T00:00:00.000Z"
	site.addPage(fresh)

	outcome := collectOnce(t, site, testConfig(site), testClaim())
	assertHostAccepts(t, outcome)
	if outcome.State != sdk.ResultComplete {
		t.Fatalf("State = %q, want complete", outcome.State)
	}
	if outcome.Generation.TrustedDeletion {
		t.Error("TrustedDeletion = true, want false without attestation")
	}
	if got := kindCounts(outcome)[FactKindDocument]; got != 2 {
		t.Errorf("documents = %d, want both pages (no window filtering)", got)
	}
	meta := factsOfKind(outcome, FactKindSource)[0].Payload["source_metadata"].(map[string]any)
	if meta["failure_count"] != "0" {
		t.Errorf("failure_count = %v, want 0", meta["failure_count"])
	}
}

// TestTrustedDeletionOnlyStampedOnComplete proves the attestation stamps
// trusted_deletion only on a complete result: partial (permission-skipped)
// and truncated (capped) reads never stamp it, even with the attestation on.
func TestTrustedDeletionOnlyStampedOnComplete(t *testing.T) {
	t.Parallel()

	twoPages := func(t *testing.T) *fakeSite {
		t.Helper()
		site := newFakeSite(t)
		site.addPage(samplePage("1001", "One"))
		site.addPage(samplePage("1002", "Two"))
		return site
	}

	completeSite := twoPages(t)
	cfg := testConfig(completeSite)
	cfg.AllowEmptySuccessor = true
	complete := collectOnce(t, completeSite, cfg, testClaim())
	if complete.State != sdk.ResultComplete || !complete.Generation.TrustedDeletion {
		t.Errorf("complete+attested: state=%q trusted=%v, want complete/true", complete.State, complete.Generation.TrustedDeletion)
	}

	partialSite := twoPages(t)
	partialSite.mu.Lock()
	partialSite.denied["1002"] = http.StatusForbidden
	partialSite.mu.Unlock()
	cfg = testConfig(partialSite)
	cfg.AllowEmptySuccessor = true
	partial := collectOnce(t, partialSite, cfg, testClaim())
	assertHostAccepts(t, partial)
	if partial.State != sdk.ResultPartial {
		t.Fatalf("denied page: State = %q, want partial", partial.State)
	}
	if partial.Generation.TrustedDeletion {
		t.Error("partial result stamped TrustedDeletion, want never")
	}

	truncatedSite := twoPages(t)
	cfg = testConfig(truncatedSite)
	cfg.AllowEmptySuccessor = true
	cfg.MaxTotalPages = 1
	truncated := collectOnce(t, truncatedSite, cfg, testClaim())
	assertHostAccepts(t, truncated)
	if truncated.State != sdk.ResultPartial {
		t.Fatalf("capped walk: State = %q, want partial", truncated.State)
	}
	if truncated.Generation.TrustedDeletion {
		t.Error("truncated result stamped TrustedDeletion, want never")
	}
}

// TestArbiterMultiSpaceUnionAndStableSourceID proves discovery emits the
// complete union of allowlisted spaces in one generation under a stable
// site-derived source identity that does not move as spaces come and go.
func TestArbiterMultiSpaceUnionAndStableSourceID(t *testing.T) {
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
	if all.State != sdk.ResultComplete {
		t.Fatalf("State = %q, want complete union sweep", all.State)
	}
	if all.Generation.TrustedDeletion {
		t.Error("TrustedDeletion = true, want false without attestation")
	}
	if got := kindCounts(all)[FactKindDocument]; got != 2 {
		t.Fatalf("documents = %d, want the union of both spaces", got)
	}
	source := factsOfKind(all, FactKindSource)[0]
	externalID, _ := source.Payload["external_id"].(string)
	if !strings.HasPrefix(externalID, "site:") {
		t.Errorf("external_id = %q, want site:<host> in discovery mode", externalID)
	}
	if source.SourceRef.RecordID != externalID {
		t.Errorf("source_ref.record_id = %q, want %q", source.SourceRef.RecordID, externalID)
	}

	engOnly := discover(func(cfg *Config) { cfg.SpaceAllowlist = []string{"ENG"} })
	assertHostAccepts(t, engOnly)
	if got := factsOfKind(engOnly, FactKindSource)[0].Payload["external_id"]; got != externalID {
		t.Errorf("external_id moved when a space was deselected: %v, want %q", got, externalID)
	}
}

// TestDiscoverSpacesZeroSelectedStillValidates proves a discovery sweep
// matching no spaces still emits a validator-clean source fact with a
// non-empty identity (previously the external id came from selected[0]).
func TestDiscoverSpacesZeroSelectedStillValidates(t *testing.T) {
	t.Parallel()

	site := multiSpaceSite(t)
	cfg := testConfig(site)
	cfg.SpaceID = ""
	cfg.DiscoverSpaces = true
	cfg.SpaceAllowlist = []string{"NOPE"}
	outcome := collectOnce(t, site, cfg, testClaim())
	assertHostAccepts(t, outcome)
	if len(outcome.Facts) != 1 || outcome.Facts[0].Kind != FactKindSource {
		t.Fatalf("facts = %d, want only the source fact", len(outcome.Facts))
	}
	externalID, _ := outcome.Facts[0].Payload["external_id"].(string)
	if !strings.HasPrefix(externalID, "site:") {
		t.Errorf("external_id = %q, want a non-empty site:<host> identity", externalID)
	}
	if outcome.Facts[0].SourceRef.RecordID == "" {
		t.Error("source_ref.record_id is empty, want the stable external id")
	}
}

// TestDiscoverSpacesDeniedSpaceContinuesPartial proves one space answering
// 403 does not abort the discovery sweep: the readable spaces still sync
// and the result is partial (and never trusted-deletion).
func TestDiscoverSpacesDeniedSpaceContinuesPartial(t *testing.T) {
	t.Parallel()

	site := multiSpaceSite(t)
	site.mu.Lock()
	site.override["/wiki/api/v2/spaces/999/pages"] = func(w http.ResponseWriter, _ *http.Request) bool {
		w.WriteHeader(http.StatusForbidden)
		return true
	}
	site.mu.Unlock()

	cfg := testConfig(site)
	cfg.SpaceID = ""
	cfg.DiscoverSpaces = true
	cfg.AllowEmptySuccessor = true
	outcome := collectOnce(t, site, cfg, testClaim())
	assertHostAccepts(t, outcome)
	if outcome.State != sdk.ResultPartial {
		t.Fatalf("State = %q, want partial when one space is denied", outcome.State)
	}
	if outcome.Generation.TrustedDeletion {
		t.Error("partial discovery result stamped TrustedDeletion, want never")
	}
	docs := documentsByID(t, outcome)
	if docs["1001"] == nil || docs["2001"] != nil {
		t.Errorf("documents = %v, want only the readable ENG page", docs)
	}
}

// TestListSpacePagesQueryShapeAndSingleDetailFetch proves the listing asks
// the v2 bulk endpoint only for parameters it accepts (status, limit: no
// body-format, include-labels, or include-version) and each page body is
// then fetched exactly once via GetPage.
func TestListSpacePagesQueryShapeAndSingleDetailFetch(t *testing.T) {
	t.Parallel()

	site := newFakeSite(t)
	site.addPage(samplePage("1001", "One"))
	site.addPage(samplePage("1002", "Two"))
	outcome := collectOnce(t, site, testConfig(site), testClaim())
	assertHostAccepts(t, outcome)

	listRequests, detailFetches := 0, map[string]int{}
	for _, req := range site.recorded() {
		switch {
		case strings.HasSuffix(req.path, "/spaces/12345/pages"):
			listRequests++
			if req.query != "limit=100&status=current" {
				t.Errorf("listing query = %q, want limit+status only", req.query)
			}
			for _, banned := range []string{"body-format", "include-labels", "include-version"} {
				if strings.Contains(req.query, banned) {
					t.Errorf("listing query carries %q the v2 bulk endpoint rejects: %q", banned, req.query)
				}
			}
		case strings.Contains(req.path, "/pages/"):
			detailFetches[req.path]++
		}
	}
	if listRequests != 1 {
		t.Errorf("listing requests = %d, want 1", listRequests)
	}
	for _, id := range []string{"1001", "1002"} {
		if got := detailFetches["/wiki/api/v2/pages/"+id]; got != 1 {
			t.Errorf("GetPage fetches for %s = %d, want exactly 1", id, got)
		}
	}
}

// TestSanitizeTargetURICanaries27 pins every sanitizeTargetURI bypass
// vector directly: malformed escapes fail closed, fragments and
// semicolon-carried credentials are stripped, nested credentialed URLs
// drop their parameter, and mailto targets never emit.
func TestSanitizeTargetURICanaries27(t *testing.T) {
	t.Parallel()

	cases := map[string]string{
		"https://user:pw@docs.example.invalid/x%ZZ?token=sekrit":                        "",
		"https://docs.example.invalid/x?ok=1#access_token=sekrit":                       "https://docs.example.invalid/x?ok=1",
		"https://docs.example.invalid/x?ok=1;token=sekrit":                              "https://docs.example.invalid/x?ok=1",
		"https://docs.example.invalid/x;token=sekrit":                                   "https://docs.example.invalid/x",
		"https://docs.example.invalid/x?redirect=https://user:pw@evil.example.invalid/": "https://docs.example.invalid/x",
		"mailto:jane.doe@example.invalid":                                               "",
		"MAILTO:Jane.Doe@Example.Invalid":                                               "",
		"https://docs.example.invalid/x?ok=1":                                           "https://docs.example.invalid/x?ok=1",
		"confluence:page-title:ENG/Design Notes":                                        "confluence:page-title:ENG/Design Notes",
	}
	for raw, want := range cases {
		if got := sanitizeTargetURI(raw); got != want {
			t.Errorf("sanitizeTargetURI(%q) = %q, want %q", raw, got, want)
		}
	}
}

// TestRedactionCanariesInTitleHeadingAndJQL proves credentials and personal
// emails planted in the page title, an h2 heading, a Jira jqlQuery, and
// hostile hrefs never reach any emitted fact, while the heading's own
// link still emits with its section.
func TestRedactionCanariesInTitleHeadingAndJQL(t *testing.T) {
	t.Parallel()

	site := newFakeSite(t)
	page := samplePage("1001", "Runbook jane.doe@example.invalid https://user:hunter2@docs.example.invalid/t?token=CANARYTITLE9&ok=1")
	page.Body.Storage.Value = `<h1>Ops <a href="https://docs.example.invalid/heading-link">heading link</a></h1>` +
		`<h2>Contact jane.doe@example.invalid https://user:hunter2@docs.example.invalid/h?token=CANARYHEADING9&amp;ok=1#access_token=CANARYFRAG9</h2><p>body</p>` +
		`<p><ac:structured-macro ac:name="jira"><ac:parameter ac:name="jqlQuery">project = XY AND text ~ "jane.doe@example.invalid" AND url ~ "https://user:hunter2@docs.example.invalid/j?token=CANARYJQL9"</ac:parameter></ac:structured-macro></p>` +
		`<p><a href="https://user:hunter2@docs.example.invalid/bad%ZZ?token=CANARYBAD9">bad</a> ` +
		`<a href="https://docs.example.invalid/semi?ok=1;token=CANARYSEMI9">semi</a> ` +
		`<a href="mailto:jane.doe@example.invalid">mail</a> ` +
		`<a href="https://docs.example.invalid/frag?ok=1#access_token=CANARYFRAG9">frag</a></p>`
	site.addPage(page)

	outcome := collectOnce(t, site, testConfig(site), testClaim())
	assertHostAccepts(t, outcome)
	raw, _ := json.Marshal(outcome)
	for _, leak := range []string{
		"jane.doe@example.invalid", "hunter2", "CANARYTITLE9", "CANARYHEADING9",
		"CANARYJQL9", "CANARYBAD9", "CANARYSEMI9", "CANARYFRAG9", "mailto:",
	} {
		if strings.Contains(string(raw), leak) {
			t.Errorf("canary %q leaked into emitted facts", leak)
		}
	}

	targets := map[string]bool{}
	for _, link := range factsOfKind(outcome, FactKindLink) {
		target, _ := link.Payload["target_uri"].(string)
		targets[target] = true
		if target == "https://docs.example.invalid/heading-link" && link.Payload["section_id"] != "s1" {
			t.Errorf("heading link section_id = %v, want s1 (its heading's section)", link.Payload["section_id"])
		}
	}
	for _, want := range []string{
		"https://docs.example.invalid/heading-link",
		"https://docs.example.invalid/semi?ok=1",
		"https://docs.example.invalid/frag?ok=1",
	} {
		if !targets[want] {
			t.Errorf("sanitized link %q missing; targets = %v", want, targets)
		}
	}
}

// TestCDATAExtraction27 proves <![CDATA[...]]> payloads inside ac:code
// plain-text bodies and ac:link plain-text-link-bodies are extracted as
// real text on storage XHTML, and section plain text carries them.
func TestCDATAExtraction27(t *testing.T) {
	t.Parallel()

	body := `<ac:structured-macro ac:name="code"><ac:plain-text-body><![CDATA[curl https://example.invalid/run?token=sekrit&mode=fast now]]></ac:plain-text-body></ac:structured-macro>` +
		`<ac:link><ri:page ri:content-id="2002"/><ac:plain-text-link-body><![CDATA[On-call Guide]]></ac:plain-text-link-body></ac:link>`
	links := extractLinks(body)
	var codeLink, pageLink *extractedLink
	for i := range links {
		switch links[i].macroType {
		case "code":
			codeLink = &links[i]
		case "":
			pageLink = &links[i]
		}
	}
	if codeLink == nil || codeLink.href != "https://example.invalid/run?mode=fast" {
		t.Errorf("code CDATA link = %+v, want sanitized URL from the CDATA body", codeLink)
	}
	if pageLink == nil || pageLink.href != "confluence:page:2002" || pageLink.text != "On-call Guide" {
		t.Errorf("ac:link CDATA anchor = %+v, want text %q from CDATA", pageLink, "On-call Guide")
	}

	sections := splitSections(`<h1>Code</h1><ac:structured-macro ac:name="code"><ac:plain-text-body><![CDATA[echo https://example.invalid/plain?token=sekrit done]]></ac:plain-text-body></ac:structured-macro>`, "T")
	if len(sections) != 1 || !strings.Contains(sections[0].Plain, "echo https://example.invalid/plain done") {
		t.Errorf("section Plain = %q, want the CDATA code text with credentials stripped", sections[0].Plain)
	}
}

// TestUpdatedSinceKeyRejected27 proves the removed window key is now an
// unknown config key, so a stale config fails loudly instead of silently
// filtering a full-snapshot successor.
func TestUpdatedSinceKeyRejected27(t *testing.T) {
	t.Parallel()

	raw := validRaw()
	raw["source"].(map[string]any)["updated_since"] = "2026-09-01T00:00:00Z"
	if _, err := ParseConfig(raw, envFrom(basicEnv)); err == nil {
		t.Error("source.updated_since accepted, want unsupported-key config error")
	} else if ClassifyConfigError(err) != FailureInvalidConfig {
		t.Errorf("class = %q, want invalid-config", ClassifyConfigError(err))
	}
}

func TestAdversarialCDATAGreaterThanAndRelativeNestedRedaction27(t *testing.T) {
	t.Parallel()

	body := `<h1>Code</h1>` +
		`<ac:structured-macro ac:name="code"><ac:plain-text-body><![CDATA[curl https://example.invalid/deploy?token=sekrit&env=prod > /tmp/out.log]]></ac:plain-text-body></ac:structured-macro>` +
		`<p><ac:link><ri:page ri:content-id="2002"/><ac:plain-text-link-body><![CDATA[A -> B Guide]]></ac:plain-text-link-body></ac:link></p>` +
		`<p><a href="/wiki/display/ENG/Home;jsessionid=CANARYREL1;token=CANARYREL2">rel</a></p>` +
		`<p><a href="https://docs.example.invalid/x?redirect=https://evil.example.invalid/cb?token=CANARYNEST1">nest</a></p>`

	sections := splitSections(body, "Code Page")
	if len(sections) == 0 {
		t.Fatal("splitSections returned 0 sections")
	}
	if strings.Contains(sections[0].Plain, "]]>") {
		t.Fatalf("section plain leaked CDATA close marker: %q", sections[0].Plain)
	}
	if !strings.Contains(sections[0].Plain, "A -> B Guide") {
		t.Fatalf("section plain missing CDATA arrow text: %q", sections[0].Plain)
	}

	links := extractLinks(body)
	var sawCode, sawPage, sawRel, sawNest bool
	for _, l := range links {
		if strings.Contains(l.href, "sekrit") || strings.Contains(l.href, "CANARYREL1") ||
			strings.Contains(l.href, "CANARYREL2") || strings.Contains(l.href, "CANARYNEST1") {
			t.Fatalf("credential canary leaked in link href: %+v", l)
		}
		switch {
		case l.macroType == "code" && l.href == "https://example.invalid/deploy?env=prod":
			sawCode = true
		case l.href == "confluence:page:2002" && l.text == "A -> B Guide":
			sawPage = true
		case l.href == "/wiki/display/ENG/Home":
			sawRel = true
		case l.href == "https://docs.example.invalid/x":
			sawNest = true
		}
	}
	if !sawCode || !sawPage || !sawRel || !sawNest {
		t.Fatalf("missing expected links (code=%v page=%v rel=%v nest=%v) in %+v", sawCode, sawPage, sawRel, sawNest, links)
	}
}
