# Concepts: how the Confluence collector works

One claim reads one Confluence space, one root page tree, or a discovered set of
spaces as a single snapshot. Payloads are encoded with
`github.com/eshu-hq/eshu-sdk/factschema`, emitting the same four source-neutral
documentation kinds as Eshu's Git documentation path so downstream queries stay
source-agnostic.

Confluence page restrictions are not collected, so `acl_summary` is always
reported as `partial` (`credential_viewable`) and never upgraded to full access
truth. Fact stable keys match Eshu's built-in Confluence collector; envelope
`FactID` values are minted by the component host. Recorded fixtures in
`testdata/` verify parity and document intentional differences in
[testdata/README.md](../../testdata/README.md).

Errors, status rows, and stderr lines carry only bounded failure classes, HTTP
status classes, and request counts — never a token, URL, page ID, title, or
page body.

## Four documentation fact kinds

This table mirrors [manifest.yaml](../../manifest.yaml). All four carry
`observed` source confidence under component `dev.eshu.collector.confluence`
(`0.3.1`, collector kind `documentation`, compatible core `>=0.1.1 <0.2.0`,
protocol `collector-sdk/v1alpha1` over the `process` adapter).

| Fact kind | Schema | Confidence | One fact is |
| --- | --- | --- | --- |
| `documentation_source` | `1.0.0` | `observed` | the space or page tree (one per claim) |
| `documentation_document` | `1.0.0` | `observed` | one page |
| `documentation_section` | `1.1.0` | `observed` | one page body |
| `documentation_link` | `1.0.0` | `observed` | one link in a page body |

## Claim lifecycle

```mermaid
sequenceDiagram
  participant H as Eshu host
  participant C as eshu-collector-confluence
  participant S as Confluence Cloud REST v2
  H->>C: bounded claim + config on stdin
  C->>C: validate config and resolve env credentials
  C->>S: GET spaces, page listings, and page details
  S-->>C: space and page JSON
  C->>C: extract sections and links, count skipped pages
  C-->>H: single Result JSON on stdout
  H->>H: validate contract/grants and commit or record failure class
```

Each run ends in one of four SDK states: `complete`, `partial` (some pages or
spaces were skipped and counted in `warning_count`), `retryable`, or
`terminal`. A claim without a usable host cursor reads the full configured
scope and stamps a `freshness_hint` digest over all emitted facts; Eshu core
skips storing a duplicate snapshot when the hint matches the active generation.
With a host cursor the collector can also end a claim `unchanged` (zero facts);
see [host scope cursor](../reference/configuration.md#host-scope-cursor).
Failure classes are listed in [operate](../guides/operate.md).

## Auth and permissions

```mermaid
flowchart LR
  Env["EMAIL + API_TOKEN or BEARER_TOKEN"] -->|"Basic or Bearer (Bearer wins)"| Col["internal/collector"]
  Col -->|"GET only (REST v2)"| Conf["Confluence Cloud API"]
  Conf -->|"read:space/page:confluence"| Data["Spaces and page trees"]
  Conf -->|"401"| Auth["terminal auth-failed"]
  Conf -->|"403 / 404"| Perm["terminal permission-denied"]
```

Only `GET` requests leave this collector; `read:hierarchical-content:confluence`
is also required when `source.root_page_id` page-tree mode is used.

## Scope identity and producer grants

Set `host.scope.id` to `doc-source:confluence:<lower-case host>:<space id>` so
stored documentation keeps the same scope identity as the built-in collector
(in page-tree mode, use the space ID of the first page read). See the
[configuration reference](../reference/configuration.md) for discovery-mode
source IDs.

Because all four emitted kinds are core-owned (unnamespaced), Eshu core requires
an active producer grant per kind before installing or accepting facts from this
component. Grants bind to `collector_kind` (`documentation`) rather than a
single space, so one set of four grants covers every activation. See
[grant.example.json](../../grant.example.json) and record each grant with:

```bash
eshu component grant dev.eshu.collector.confluence --version 0.3.1 --kind <kind> --schema-version <v> --scope documentation --expires-in <duration>
```

## Operational limits and package boundaries

- **Empty-successor protection**: Setting `attestation.allow_empty_successor: true`
  stamps `generation.trusted_deletion` on `complete` snapshots only; `partial`
  and truncated reads never stamp it because missing pages reflect read skips
  rather than authoritative deletions.
- **Conformance checks**: `eshu component inspect` and `verify` accept this
  manifest once producer grants are recorded and core authorizes the declared
  `documentation_materialization` reducer phase. Without host-supplied
  `CoreFacts`, standalone `conformance.Run` rejects both unnamespaced core
  kinds (no grant store) and non-`source_evidence_only` reducer phases
  (`missing_reducer_consumer`); `TestFixturesPassTheHostChecks` and
  `TestProducerFixtureConformance` validate the manifest against a test-local
  core registry snapshot (`documentation_materialization`) and payload schemas.
- **Import and data boundaries**: The collector issues `GET` requests only,
  persists no local state, and imports only `github.com/eshu-hq/eshu-sdk/*`,
  the Go standard library, `golang.org/x/net/html`, and `gopkg.in/yaml.v3`
  (enforced by `boundary_test.go`).
