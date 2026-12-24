# eshu-collector-confluence documentation

This collector reads Confluence Cloud documentation over REST API v2 and emits
checked `collector-sdk/v1alpha1` facts for Eshu.

| Page | Summary |
| --- | --- |
| [Getting started](getting-started/README.md) | Local quickstart, credentials, producer grants, and enabling an activation |
| [Concepts](concepts/README.md) | Snapshot model, claim lifecycle, scope identity, grants, and boundaries |
| [Guides](guides/README.md) | Seed and enable, day-to-day operations, troubleshooting, and release |
| [Reference](reference/README.md) | Configuration settings, authentication details, module pins, and emitted facts |
| [Contributing](../CONTRIBUTING.md) | Local `make ci` gate, coverage floor, and CI lane selection |

Templates and contracts: [config.example.yaml](../config.example.yaml),
[request.example.json](../request.example.json),
[manifest.yaml](../manifest.yaml), and
[grant.example.json](../grant.example.json). Back to the
[project README](../README.md).
