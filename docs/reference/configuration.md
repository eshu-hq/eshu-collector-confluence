# Configuration reference: Confluence collector

Start from [config.example.yaml](../../config.example.yaml) for host activation
or [request.example.json](../../request.example.json) for a standalone
`collector --sdk-stdio` request. Component identity lives in
[manifest.yaml](../../manifest.yaml), and OpenTelemetry metrics, spans, and
canonical `stderr` logging are documented in [telemetry](telemetry.md).

Enable one activation per scope:

```bash
eshu component enable dev.eshu.collector.confluence --instance confluence-eng --claims --config config.example.yaml
```

An activation file has three top-level blocks: `host` (the claim identity Eshu
schedules), `process` (how the worker launches the binary), and `config` (this
collector's settings). `ParseConfig` rejects unknown keys so a typo cannot
silently drop a bound or attestation. Never commit a real hostname, email, or
token; the checked-in examples use the reserved `.invalid` TLD.

## Settings

| `config` key | Description |
| --- | --- |
| `source.base_url` | Confluence Cloud REST v2 base URL without credentials, for example `https://confluence.example.invalid/wiki` or `https://api.atlassian.com/ex/confluence/<cloud-id>/wiki` |
| `source.space_id` or `source.root_page_id` | Sync one space or one page tree rooted at `root_page_id`. Exactly one is required unless `source.discover_spaces` is `true` |
| `source.discover_spaces` | Optional (`false` by default). `true` lists visible spaces via `GET /api/v2/spaces` and syncs the filtered set. May combine with `space_id`, never with `root_page_id` |
| `source.space_allowlist` / `source.space_denylist` | Optional discovery filters matching space ID or key (keys match case-insensitively). An empty allowlist selects every discovered space |
| `source.space_key` | Optional space-key label used in page-tree mode |
| `source.page_limit` | Per-request page size (`1..250`, default `100`) |
| `source.max_total_pages` | Maximum pages assembled per cursor walk (default `5000`); hitting the cap yields a `partial` snapshot |
| `credentials.email_env`, `credentials.api_token_env`, `credentials.bearer_token_env` | Worker environment variable names holding read-only Confluence credentials (defaults: `ESHU_CONFLUENCE_EMAIL`, `ESHU_CONFLUENCE_API_TOKEN`, `ESHU_CONFLUENCE_BEARER_TOKEN`) |
| `attestation.allow_empty_successor` | Optional (`false` by default). `true` stamps `generation.trusted_deletion` on `complete` snapshots only; `partial` and truncated results never stamp it |
| `limits.claim_timeout_seconds` | Per-claim wall-time cap in seconds (`1..86400`, default `300`) |
| `limits.fetch_concurrency` | Concurrent page-detail GETs (`1..16`, default `4`) |
| `limits.max_page_bytes` | Maximum storage-format body size per page (default `1048576`); larger pages are skipped as `partial` |
| `limits.max_result_bytes` | Maximum encoded fact bytes per result (default `3900000`); keep below `process.stdout_limit_bytes` |
| `limits.max_response_bytes` | Maximum bytes read from a single HTTP response (default `16777216`) |
| `limits.max_cursor_pages` | Maximum paginated requests in one cursor walk before reporting truncation (default `200`) |

Set `host.scope.id` to `doc-source:confluence:<lower-case host>:<space id>`
so document identity stays stable across claims (in page-tree mode, use the
space ID of the root page). In `discover_spaces` mode,
`documentation_source` uses external ID `site:<lower-case host>` so adding or
archiving spaces does not re-key the source; unreadable discovered spaces are
skipped and reported `partial`.

## Full-snapshot generations

There is no `updated_since` setting. Each claim emits the complete current page
set as a successor snapshot generation, and Eshu core skips no-op commits when
`freshness_hint` matches the active generation.

## Host scope cursor

The extension host can store a small cursor per scope and inject it into each
claim as `host_scope_cursor`. The collector strips that key before it decodes
the activation config, so it is not an operator setting. A malformed or
oversized injected value is treated as a cursor miss and the claim runs a full
read; it never ends terminal.

What the collector stores in the cursor (no URL, key, id, or secret):

| Field | Value |
|---|---|
| `cursor_value` | the `freshness_hint` content digest of the last complete read, or `confluence-unconfirmed` after a partial or degraded commit |
| `watermark_at` | claim start minus 5 minutes, rounded down to the minute (omitted on an unconfirmed sentinel) |
| `metadata.config_fingerprint` | SHA-256 of the non-secret space, filter, cap, and attestation settings, the scope ID, and the extractor and schema versions |
| `metadata.digest_version` | `confluence-cursor-v1` |
| `metadata.full_at` | when the last full read ran |

In single-space mode, a claim whose cursor matches both guards and whose
`full_at` is under 6 hours old first asks Confluence for the most recently
modified current page of the space (one record, `sort=-modified-date`). If that
page was last modified before `watermark_at`, the claim returns `unchanged`
with zero facts and keeps `full_at`. Otherwise, and whenever the probe fails,
returns nothing usable, or the client cannot probe, the collector reads the
whole space. If that read's digest equals the stored one the claim still ends
`unchanged`; if not, it emits the full snapshot and advances the cursor.
Discovery and page-tree modes skip the probe but still end `unchanged` when the
full read's digest matches.

The probe cannot see a trashed or archived page, a page moved out of the space,
or a permission change, because none of them modifies a remaining page. The
6-hour age cap bounds that blind spot: once `full_at` is 6 hours old (or its
timestamp is missing, unreadable, or in the future) the next claim reads the
whole space and any removed page leaves the snapshot.

A committed `partial` result (skipped pages, a truncated walk) or degraded
`complete` result advances the cursor to the explicit unconfirmed sentinel
`cursor: {"cursor_value": "confluence-unconfirmed"}` (`hold` false, with
`watermark_at`, `etag`, `serial`, and `metadata` omitted). Core clears the
stored watermark and metadata on that advance so the next claim skips the
modified-date probe, never returns `unchanged` against a pre-partial cursor,
and performs a full read to restore any skipped pages. A `retryable` or
`terminal` result never carries a cursor. Each completed, unchanged, or
partial claim writes a `scope_cursor` line to stderr with a closed
`cursor_decision` (`miss`, `unchanged`, `advanced`, or
`backstop_forced`); malformed `host_scope_cursor` inputs also write one
`ignored_invalid` line, while `retryable` and `terminal` claims with a valid
or absent cursor emit no `scope_cursor` line.

## Authentication and minimum permissions

Secrets never live in YAML or JSON config; `config.credentials` names worker
environment variables only. The HTTP client (`client.go`) calls Confluence Cloud
REST API v2 (`GET /api/v2/spaces`, `GET /api/v2/spaces/{id}`,
`GET /api/v2/spaces/{id}/pages`, `GET /api/v2/pages/{id}/descendants`, and
`GET /api/v2/pages/{id}?body-format=storage&include-labels=true&include-version=true`).
Confluence Data Center v1 (`/rest/api/*`) is not supported.

Two read-only authentication modes are implemented:

- **HTTP Basic auth** (`ESHU_CONFLUENCE_EMAIL` + `ESHU_CONFLUENCE_API_TOKEN`,
  overridable via `credentials.email_env` and `credentials.api_token_env`):
  Atlassian account email and Confluence Cloud API token. Use
  `https://<site>.atlassian.net/wiki` for classic API tokens, or
  `https://api.atlassian.com/ex/confluence/<cloud-id>/wiki` for scoped API
  tokens.
- **HTTP Bearer auth** (`ESHU_CONFLUENCE_BEARER_TOKEN`, overridable via
  `credentials.bearer_token_env`): OAuth 2.0 access token or scoped
  service-account bearer token against
  `https://api.atlassian.com/ex/confluence/<cloud-id>/wiki` (or a v2-compatible
  gateway). When both Bearer and Basic variables resolve, Bearer takes
  precedence.

Minimum read-only permissions:

- **Space / content permissions**: Space **View** permission on target spaces
  and pages. No write, create, comment, delete, or admin permissions are used.
- **Scoped API token / OAuth 2.0 scopes**: `read:space:confluence` and
  `read:page:confluence`, plus `read:hierarchical-content:confluence` when
  `source.root_page_id` page-tree mode is enabled.

Credentials never appear in facts, logs, or status rows, and `invalid-config` /
`missing-credentials` fail closed before any outbound HTTP call. Same-origin
redirect and pagination checks prevent `Authorization` headers from following a
link off the configured host.

## Deadlines and byte caps

One claim's effective wall-time limit is the smaller of
`limits.claim_timeout_seconds` and the host's initial claim lease
(`ESHU_COMPONENT_COLLECTOR_CLAIM_LEASE_TTL`, default `60s`; heartbeats do not
extend it). The collector stops starting work 5% (at most `2s`) before the
deadline and returns a `retryable` `claim-deadline-exceeded` result rather than
dying mid-write. Raise the worker lease to at least `5m` for spaces that take
over a minute to read.

The host caps `stdout` at `process.stdout_limit_bytes` (default `4 MiB`); raise
it for large spaces and keep `limits.max_result_bytes` below it. Oversized pages
are skipped whole, never truncated mid-body. `limits.max_result_bytes` is also
enforced after attaching `Result.Telemetry`; if telemetry pushes the encoded
result over budget, `Result.Telemetry` is dropped with a canonical `stderr`
warning so facts survive (see [telemetry](telemetry.md)).

## Module pins

Exact module versions from [`go.mod`](../../go.mod):

| Module | Version |
| --- | --- |
| Go | `1.26.12` |
| `github.com/eshu-hq/eshu-sdk/collector` | `v0.6.1-0.20261231031356-9fb3a9305f32` |
| `github.com/eshu-hq/eshu-sdk/factschema` | `v0.4.0` |
| `github.com/eshu-hq/eshu-sdk/otel` | `v0.1.0` |
| `github.com/eshu-hq/eshu-sdk/runtimecontract` | `v0.5.0` |
| `github.com/go-logr/logr` | `v1.4.4` |
| `go.opentelemetry.io/otel` | `v1.48.0` |
| `golang.org/x/net` | `v0.65.0` |
| `gopkg.in/yaml.v3` | `v3.0.1` |
