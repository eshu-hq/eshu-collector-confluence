# Contributing

`make ci` is the whole local contract: it runs the `lint`, `test`, and `race`
commands that CI runs (vet, whole-repo `golangci-lint`, gofumpt format check,
`go mod tidy` check, actionlint, the 500-line `wc -l` file cap, build, tests,
and race with the coverage floor). The floor is 90% of statements
(`COVERAGE_FLOOR` in `ci.yml` and the `Makefile`); it may only rise.

Lane bodies live in the `eshu-hq/.github` v3 reusable workflow; `ci.yml`
is a thin caller that keeps path selection, the required context, the
SARIF upload, and scheduled issue filing. CI selects lanes by changed
paths (see `ci.yml`): docs-only PRs run `docs-check` only, fixture-only PRs run
`test` only, shell-only PRs run `shell` only, and Go PRs run `lint`,
`test`, `race`, `boundary`, and `image` (the Dockerfile builds the
binary from Go sources and `go.mod`/`go.sum`, so a go-class change must also
validate the image build). The `ci-complete` aggregator is the only required
check; it passes when needed lanes passed or were legitimately skipped.

A weekly schedule runs `govulncheck` and `gosec`; a lane failure there files
or updates a findings issue. `gosec` stays advisory on PRs and fails only a
scheduled run that has findings. The committed `manifest.yaml` carries an
artifact reference matching
`ghcr.io/eshu-hq/eshu-collector-confluence@sha256:<64 lowercase hex>` (which
may be the pre-release all-zero placeholder until a post-tag follow-up PR pins
the published release digest); the `image` lane rejects any other format, and
deployments stamp the running image digest with `collector seed --image-ref`.

Lint uses `golangci-lint` v2.13.0 with the org set (`govet`, `staticcheck`,
`ineffassign`, `unused`, `errcheck`; formatter `gofumpt`) in `.golangci.yml`.
Lint runs on the whole repo with no baselines; an exclusion needs a reason and
a linked open issue on the same lines.
