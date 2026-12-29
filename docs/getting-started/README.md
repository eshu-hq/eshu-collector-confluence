# Getting started

This collector does not run as a long-lived daemon. Eshu's component host starts
`collector --sdk-stdio` for one claim at a time, writes one bounded JSON request
to `stdin`, and reads one JSON result from `stdout`.

## 1. Local quickstart

Run the binary directly against the committed sanitized
[request.example.json](../../request.example.json):

```bash
go run ./cmd/collector --sdk-stdio < request.example.json
```

With no credentials exported, the command exits 0 and writes a `terminal`
`missing-credentials` result (including bounded `telemetry` metrics) to `stdout`
and canonical JSON `slog` records to `stderr` before making any network request.
To test against a real Confluence Cloud space, edit
`config.source.base_url` and `config.source.space_id` in a local copy of
`request.example.json` and export read-only credentials first.

## 2. Configure Confluence Cloud read-only credentials

The HTTP client targets Confluence Cloud REST API v2 (`/api/v2/spaces`,
`/api/v2/pages`, `/api/v2/pages/{id}/descendants`). Confluence Data Center v1
(`/rest/api/*`) is not supported. Configure one of the two supported auth modes
in the worker environment (if both resolve, Bearer takes precedence):

- **Basic auth** (`ESHU_CONFLUENCE_EMAIL` and `ESHU_CONFLUENCE_API_TOKEN`):
  Atlassian account email plus a Confluence Cloud API token against
  `https://<site>.atlassian.net/wiki` (or
  `https://api.atlassian.com/ex/confluence/<cloud-id>/wiki` for scoped API
  tokens).
- **Bearer token** (`ESHU_CONFLUENCE_BEARER_TOKEN`): OAuth 2.0 or scoped
  service-account bearer token against
  `https://api.atlassian.com/ex/confluence/<cloud-id>/wiki` (or a v2-compatible
  gateway).

Minimum read-only permissions:

- **Space / page access**: Space **View** permission on each target space and
  page. No write, edit, comment, delete, or admin permissions are needed.
- **Scoped API token / OAuth 2.0 scopes**: `read:space:confluence` and
  `read:page:confluence` (plus `read:hierarchical-content:confluence` when
  `source.root_page_id` page-tree mode is used).

## 3. Enable an activation in Eshu

1. Confirm your Eshu core version satisfies `compatibleCore` in
   [manifest.yaml](../../manifest.yaml) (`>=0.1.1 <0.2.0`).
2. Record the four producer grants in
   [grant.example.json](../../grant.example.json) and seed the collector binary
   and manifest (see [seed and enable](../guides/seed-and-enable.md)).
3. Copy [config.example.yaml](../../config.example.yaml), set
   `config.source.base_url` and `config.source.space_id` (or `root_page_id` /
   `discover_spaces`), and set `host.scope.id` to
   `doc-source:confluence:<lower-case host>:<space id>` when preserving scope
   continuity from the built-in collector:

   ```bash
   eshu component enable dev.eshu.collector.confluence --instance confluence-eng --claims --config config.example.yaml
   ```

4. Run a first claim. `complete` or `partial` (with `warning_count`) indicates a
   stored snapshot. For spaces that take longer than one minute to read, raise
   the worker claim lease (`ESHU_COMPONENT_COLLECTOR_CLAIM_LEASE_TTL`) to at
   least `5m`.

Next: [concepts](../concepts/README.md),
[configuration reference](../reference/configuration.md),
[telemetry reference](../reference/telemetry.md), and
[operate](../guides/operate.md#troubleshooting).
