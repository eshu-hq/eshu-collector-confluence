# Parity fixtures

`source/` holds recorded Confluence REST v2 exchanges. `golden/` holds what the
in-tree Eshu Confluence collector produced for each of them. `parity_test.go`
replays every fixture through this collector and compares the result with the
golden. All content is synthetic: the host is the reserved `.invalid` TLD, and
no real tenant data, hostname, user, or token appears.

## Fixture format (`source/<scenario>.json`)

```json
{
  "description": "what the scenario covers",
  "mode": "space | page_tree",
  "config": {"base_url": "...", "space_id": "...", "page_limit": 2, "max_total_pages": 5000},
  "exchanges": [
    {"method": "GET", "path": "/wiki/api/v2/spaces/12345", "query": "", "status": 200,
     "headers": {"Retry-After": "17"}, "body": {}}
  ]
}
```

An exchange matches on method, path, and the exact raw query string. A request
with no matching exchange gets HTTP 599 and fails the test, so the fixtures also
prove both collectors send the same requests. The golden records the set of
requests the in-tree collector made, and the test compares it with this
collector's set.

## Golden format (`golden/<scenario>.json`)

`outcome` is `collected`, `retry_scheduled`, or `error`. A collected golden
lists scope (`id`, `source_system`, `scope_kind`, `collector_kind`), generation
(`freshness_hint`, `trusted_deletion`, `trigger_kind`, `id`), and every fact as
`kind`, `schema_version`, `stable_key`, `source_confidence`, `payload`, and
`source_ref`, sorted by kind and stable key. FactID and observed_at are left
out: the host builds the FactID, and the observation time is a clock reading.

Goldens were produced from `eshu-hq/eshu` commit `ce050339cf` (`origin/main` on
2026-10-23). The in-tree Confluence code at that commit is identical to the
code at `c697b07618`.

## Reproduce the goldens

The generator is a throwaway test inside the in-tree package. It is not
committed anywhere; its source is the block below.

```bash
git clone https://github.com/eshu-hq/eshu eshu-golden && cd eshu-golden
git checkout ce050339cf
# Save the block below as go/internal/collector/confluence/zz_golden_confluence_test.go
cd go
GOLDEN_FIXTURES=/abs/path/to/eshu-collector-confluence/testdata/source \
GOLDEN_OUT=/abs/path/to/eshu-collector-confluence/testdata/golden \
  go test ./internal/collector/confluence -run TestZZGoldenConfluence -count=1
git -C /abs/path/to/eshu-collector-confluence diff --stat testdata/golden   # expect no change
rm internal/collector/confluence/zz_golden_confluence_test.go
```

The fixtures themselves come from a throwaway script that writes the JSON; edit
the JSON by hand to add a scenario, then regenerate the goldens and rerun
`go test ./...` here.

## Intentional differences

The parity test asserts everything below as an explicit mapping, so a change in
any of it fails the test.

| Area | In-tree collector | This collector | Why |
| --- | --- | --- | --- |
| `FactID` | `ConfluenceDocumentationFact` stable id | host-built envelope id | The host builds the envelope; parity is judged on kind, stable key, payload, scope, generation. |
| Generation id | content-addressed from page versions | the host claim's generation id | The host mints one generation per claim and rejects any other id. |
| Freshness hint | latest page `createdAt` | digest of every emitted kind, stable key, and payload, plus the extractor version | The core store skips a snapshot whose hint equals the active generation's, so the hint must change with any emitted change; the latest timestamp misses deletions, label edits, and extractor changes. |
| Empty-successor attestation | `ESHU_CONFLUENCE_ALLOW_EMPTY_SUCCESSOR` sets `trusted_deletion` on the generation | `attestation.allow_empty_successor: true` stamps `generation.trusted_deletion` (collector SDK v0.2.0-rc.4 carries it) | Same attestation, now representable. The `space-empty-attested` golden records `trusted_deletion: true` and parity asserts it. |
| HTTP 500, 502, 504 | fatal error (process exits and restarts) | retryable result | A restart is a retry in effect. The host retries with backoff and dead-letters the work item at its attempt budget (10 in `collector-component-extension`), keeping the class. 429 and 503 behave as before. |
| Retry timing | in-process backoff state | backoff computed from the claim attempt | Each claim is a fresh process. The jitter key is the claim scope, so a delay can differ by up to one second. |
| Consecutive transport failures | fatal after 20 in a row | retryable `transport-error` at every attempt | The extension host owns the attempt budget: it ends a retrying claim at attempt 10 and keeps the class of the last failure, so a limit of 20 here could never fire. `claim.Attempt` also counts non-transport attempts, so it is not a count of transport failures. |
| Page URL (`canonical_uri`, and the `source_ref` URI of every page fact) | `_links.webui` resolved against `_links.base` with RFC 3986 rules, which drops the base path (`https://site/spaces/ENG/pages/1`) | `_links.base` and a root-relative `_links.webui` joined (`https://site/wiki/spaces/ENG/pages/1`); a path that already starts with the base path is not doubled; a `webui` that is scheme-relative, absolute with an upper-case scheme, or relative but unparseable (a bad escape, a control character, a colon in the first segment) is replaced by the REST URI | See "Page URL source". This changes `canonical_uri` and the freshness hint of every Cloud page, so the first claim after cutover stores a fresh generation. The `source_ref` URI is a label; no request is made to it. |
| Pagination links | an absolute `_links.next` is followed to any host | followed only on the configured origin | The collector sends credentials with every request. |
| Provider text | stored as received | NUL removed, invalid UTF-8 replaced | A NUL byte makes the Postgres commit fail forever. |
| Hostile page links | a credential in a link fails the commit | replaced by the REST URI | The SDK validator rejects the whole result otherwise. |
| Bounds | none on response, page, or result size | `max_response_bytes`, `max_page_bytes`, `max_result_bytes` | The host reads at most 4 MiB of stdout by default. A page over a bound is skipped whole and the snapshot is `partial`; a response over its bound fails the claim as terminal. |
| Page detail fetches | sequential | up to `fetch_concurrency` in flight | Throughput inside one claim lease; the output order does not depend on timing. |
| Multi-space mode | `ESHU_CONFLUENCE_SPACE_IDS` | `source.discover_spaces` with `space_allowlist`/`space_denylist`; an explicit `space_id` is also synced | Discovery replaces the env list; single-space configs are unchanged. |
| Section extraction | one `documentation_section` per page: raw storage HTML content, `text_hash` over the HTML, section id `body` | heading-structured sections on h1/h2/h3 (root section when none): plain-text content, `text_hash` over normalized plain text, `heading_level`, normalized `section_anchor`, hierarchical `ordinal_path`; links carry plaintext `anchor_text` plus `macro_type` for macro links (jira/code/ri:page included, credential query params stripped) | Documents also gained the additive `document_class`, `ancestors`, `space_key`, and `version_author_id` (opaque account id, never an email) fields. The collected goldens were regenerated under this extraction; error/retry goldens are unchanged. |
| Page listing requests | listing without labels/version, then a detail GET per page | listing asks for lightweight v2 metadata only (`status`/`limit`; the bulk endpoint accepts no `include-labels`/`include-version` and never returns labels), then exactly one detail GET per page for body, labels, and version | The v2 bulk listing cannot supply labels, and asking it for a body the old shape re-fetched would transfer the largest payload twice. |
| Skipped counting | non-current (archived/draft/trashed) descendants and non-current pages dropped silently | counted in `skipped`/`failure_count` | A partial snapshot must say how much it dropped. |
| Truth extraction | optional doctruth extractor | not ported | The in-tree command never wires it. |

## Page URL source

Atlassian documents `_links.base` as the site base URL including the context
path and `_links.webui` as a path that starts with a slash:

- [Confluence Cloud REST API examples](https://developer.atlassian.com/cloud/confluence/rest-api-examples/):
  responses show `"base": "https://your-domain.atlassian.net/wiki"` with
  `"webui": "/display/TST/Test+Page"`.
- [Confluence Cloud REST API v2 OpenAPI spec](https://dac-static.atlassian.com/cloud/confluence/openapi-v2.v3.json):
  `MultiEntityLinks.base` is "Base url of the Confluence site."; `AbstractPageLinks.webui`
  is "Web UI link of the content."
- A [v2 response in the Atlassian developer community](https://community.developer.atlassian.com/t/confluence-v2-smart-links-url-through-api/82805)
  shows `"webui": "/spaces/SL/embed/475463688"` with a `base` ending in `/wiki`.
  This is a community post, not normative.

Atlassian does not spell out the join rule. With `base` holding `/wiki` and
`webui` a root-relative path, only the joined form names the page; RFC
resolution yields a URL without the context path. `weburi_test.go` pins the
rule with a table and with `testdata/cloud/page-by-id.json`, a Cloud-shaped
page response with synthetic values; no live tenant was read, so this rule
rests on the documented response shape above.

`parity_test.go` keeps the goldens as the in-tree collector recorded them. For
each page whose recorded `webui` is root-relative under a base with a path, it
asserts the golden holds the in-tree form, then expects the joined form from
this collector. `TestParityExercisesTheWebUIDifference` fails if the exception
stops applying.

## The generator

The throwaway generator lives in [`golden/golden_dump_test.go.txt`](golden/golden_dump_test.go.txt).
Never commit it to Eshu core.
