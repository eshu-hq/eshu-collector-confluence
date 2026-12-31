# eshu-collector-confluence

In [Eshu](https://github.com/eshu-hq/eshu)'s context graph, this collector turns
Confluence Cloud spaces and page trees into source-neutral documentation facts
so Eshu can link repositories, services, incidents, and supply-chain changes to
cited runbooks and architecture docs.

It is a read-only documentation collector for Confluence Cloud REST API v2
(`/api/v2/spaces`, `/api/v2/pages`). One invocation reads a Confluence space,
root page tree, or discovered space set over `collector-sdk/v1alpha1`
(`collector --sdk-stdio`) and emits `documentation_source`,
`documentation_document`, `documentation_section`, and `documentation_link`
facts. It issues `GET` requests only, holds no database, graph, queue, or lease
handle, and does not collect page-level restrictions (access summaries remain
`partial` by design).

```mermaid
flowchart LR
  A["Confluence Cloud REST v2"] --> B["eshu-collector-confluence"] --> C["Eshu component host"] --> D["Eshu core"]
```

## Required permissions and least-privilege token scopes

The client issues read-only `GET` requests to Confluence Cloud REST API v2
(`GET /api/v2/spaces`, `GET /api/v2/spaces/{id}`,
`GET /api/v2/spaces/{id}/pages`, `GET /api/v2/pages/{id}/descendants`, and
`GET /api/v2/pages/{id}`). Confluence Data Center v1 (`/rest/api/*`) is not
supported. Credentials resolve from worker environment variables named under
`config.credentials` (Bearer takes precedence when both are set; never place
secrets in YAML or JSON config):

- **Basic auth** (`ESHU_CONFLUENCE_EMAIL` + `ESHU_CONFLUENCE_API_TOKEN`):
  Atlassian account email and Confluence Cloud API token against
  `https://<site>.atlassian.net/wiki` (or
  `https://api.atlassian.com/ex/confluence/<cloud-id>/wiki` for scoped tokens).
- **Bearer token** (`ESHU_CONFLUENCE_BEARER_TOKEN`): OAuth 2.0 or scoped
  service-account bearer token against
  `https://api.atlassian.com/ex/confluence/<cloud-id>/wiki` (or a
  v2-compatible gateway).
- **Least-privilege permissions**: Space **View** permission on target spaces
  and pages (no write, edit, comment, delete, or admin permissions).
- **Scoped API token / OAuth 2.0 scopes**: `read:space:confluence` and
  `read:page:confluence`, plus `read:hierarchical-content:confluence` when
  `source.root_page_id` page-tree mode is configured.

## Local quickstart

Eshu's component host runs `collector --sdk-stdio` for one bounded JSON request
on `stdin` and reads one JSON result from `stdout`. Every claim emits a full
snapshot generation; core skips no-op commits when `freshness_hint` matches.

Verify the stdio contract locally with [`request.example.json`](request.example.json)
(without credentials set, it exits 0 and emits a `terminal`
`missing-credentials` result before making any network call; edit
`config.source.base_url` and `config.source.space_id` and export credentials to
read a live space):

```bash
go run ./cmd/collector --sdk-stdio < request.example.json
```

Stage the binary and stamped manifest into a shared extension directory (container seed mode; falls back to `COLLECTOR_IMAGE_REF` when `--image-ref` is omitted):

```bash
go run ./cmd/collector seed --dest /tmp/collector-seed --image-ref ghcr.io/eshu-hq/eshu-collector-confluence@sha256:0000000000000000000000000000000000000000000000000000000000000000
```

## Runtime environment variables

| Variable | Default | Purpose |
| --- | --- | --- |
| `ESHU_CONFLUENCE_EMAIL` | unset | Atlassian account email for Basic auth (override name via `config.credentials.email_env`). |
| `ESHU_CONFLUENCE_API_TOKEN` | unset | Confluence Cloud API token for Basic auth (override name via `config.credentials.api_token_env`). |
| `ESHU_CONFLUENCE_BEARER_TOKEN` | unset | OAuth 2.0 or scoped service-account Bearer token; takes precedence over Basic auth (override name via `config.credentials.bearer_token_env`). |
| `COLLECTOR_IMAGE_REF` | unset | Optional digest-pinned `name@sha256:<64 hex>` stamped by `collector seed` when `--image-ref` is omitted. |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | unset | Optional OTLP collector endpoint for bounded trace export. |
| `OTEL_EXPORTER_OTLP_PROTOCOL` | `grpc` | OTLP transport protocol (`grpc` or `http/protobuf`). |
| `OTEL_EXPORTER_OTLP_INSECURE` | `false` | Set `true` to disable TLS for bare `host:port` OTLP endpoints. |
| `TRACEPARENT` | unset | Fallback W3C `traceparent` header when `request.trace_context` is omitted. |
| `TRACESTATE` | unset | Optional fallback W3C `tracestate` header paired with `TRACEPARENT`. |

## Documentation

| Page | Summary |
| --- | --- |
| [Getting started](docs/getting-started/README.md) | Enabling an activation and running a first claim |
| [Concepts](docs/concepts/README.md) | Snapshot model, fact kinds, claim lifecycle, auth flow, scope identity, and producer grants |
| [Configuration](docs/reference/configuration.md) | Settings, credentials, limits, scope IDs, and module pins |
| [Telemetry](docs/reference/telemetry.md) | OpenTelemetry bootstrap, `Result.Telemetry` metrics, spans, canonical `stderr` logs, and privacy bounds |
| [Seed and enable](docs/guides/seed-and-enable.md) | Seeding the image, recording grants, and enabling an activation |
| [Operate](docs/guides/operate.md) | Host result signals, failure classes, and troubleshooting |
| [Release](docs/guides/release.md) | Building, testing, tagging, and verifying a published image |
| [Example config](config.example.yaml) | Host activation template for one Confluence scope |
| [Example request](request.example.json) | Sanitized `collector-sdk/v1alpha1` stdio request fixture |
| [Manifest](manifest.yaml) | Component identity, fact declarations, and compatible core range |
| [Grant requests](grant.example.json) | Producer grant requests for the four core documentation fact kinds |
| [Parity fixtures](testdata/README.md) | Recorded v2 exchanges, golden outputs, and documented behavior notes |

## SDK pins and related repositories

Built with Go `1.26.12` against `github.com/eshu-hq/eshu-sdk/collector`
`v0.6.1-0.20261231031356-9fb3a9305f32`, `github.com/eshu-hq/eshu-sdk/otel` `v0.1.0`,
`github.com/eshu-hq/eshu-sdk/runtimecontract` `v0.5.0`, and
`github.com/eshu-hq/eshu-sdk/factschema` `v0.4.0` (see
[`go.mod`](go.mod) and [`docs/reference/configuration.md`](docs/reference/configuration.md)).

- [Central Eshu documentation](https://docs.geteshu.com/) ([source in `eshu-hq/eshu`](https://github.com/eshu-hq/eshu/tree/main/docs/public)) covers the Eshu context graph, component host, and operator guides.
- [`eshu-hq/eshu`](https://github.com/eshu-hq/eshu) (`>=0.1.1 <0.2.0`) hosts and validates this collector.
- [`eshu-hq/eshu-sdk`](https://github.com/eshu-hq/eshu-sdk) publishes the standalone collector and fact-schema SDK modules above.
- [`eshu-hq/eshu-deploy`](https://github.com/eshu-hq/eshu-deploy) provides deployment examples.

## Development, security, and license

Run `make ci` for the full local gate (vet, `golangci-lint`, formatting,
`go mod tidy`, `actionlint`, 500-line file cap, tests, and `-race` with a 90%
coverage floor), or run the producer-fixture conformance check directly with
`go test -v -count=1 -run TestProducerFixtureConformance ./...`; see [CONTRIBUTING.md](CONTRIBUTING.md). Report vulnerabilities
or credential/content leak vectors privately via
[GitHub Private Vulnerability Reporting](https://github.com/eshu-hq/eshu/security/advisories/new)
per the [Eshu security policy](https://github.com/eshu-hq/.github/blob/main/SECURITY.md),
never in a public issue. MIT licensed; see [LICENSE](LICENSE).
