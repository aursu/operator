# 37 - go.mod tidied

Date: 2026-12-09. Agreed with Alexander as its own change after note 33, in `.9`.

## What

`go mod tidy` in the repository and in `sidecar/`:

- **Freed by note 33** (`artifacts.go`, which pulled images to extract MinIO's
  update artifacts, is gone):
  - `github.com/docker/cli` and `github.com/google/go-containerregistry`;
  - their indirect modules: `containerd/stargz-snapshotter/estargz`,
    `docker/distribution`, `docker/docker-credential-helpers`,
    `mitchellh/go-homedir`, `opencontainers/go-digest`, `opencontainers/image-spec`,
    `sirupsen/logrus`, `vbatts/tar-split`.
- **Older drift**, already shown by `go mod tidy -diff` on `master` before note 33:
  - `sigs.k8s.io/structured-merge-diff/v4` was no longer used;
  - `structured-merge-diff/v6` is imported directly (the generated apply
    configurations), so it moves out of the `// indirect` block;
  - stale `go.sum` lines.
- **`sidecar/go.mod`:** `k8s.io/api` becomes indirect. The sidecar no longer imports
  it since it stopped rewriting `config.env` (note 27).

No version changes.

## Why

- Two modules that pulled images out of a registry are no longer in the module
  graph.
- `go mod tidy -diff` is clean again in both modules, so a later diff shows only
  what a change itself does.

## Verification

On media-gw, Go 1.27.4:

- `go mod tidy -diff` clean in both modules.
- `go build ./...` and `go vet` clean.
- `go test ./pkg/...` ok; the sidecar module builds and its tests pass.
- golangci-lint v2.15.0: 0 issues.
- The CI's govulncheck jobs of this pull request.
