# 04 - Kind tests run the fork's MinIO images

## Problem

With note 03 the Kind tests ran for the first time in this fork, and
every one that creates a Tenant failed the same way: the pool pods were
created and never became ready (`timed out waiting for the condition on
pods/myminio-pool-0-*`), in #3 and in the pull requests built on it.

The tests take the MinIO server and client from upstream, which no
longer publishes them (registry API, anonymous, 2026-12-03):

| what | source | answer |
|---|---|---|
| Tenant image (examples, Helm chart) | `quay.io/minio/minio:RELEASE.2025-04-08T15-41-24Z` | 401 |
| `mc` pods (`admin info`, sample-data Job) | `quay.io/minio/mc`, `minio/mc` | 401 / denied |
| `mc` on the runner | `dl.min.io/client/mc/release/...` | 410 |
| KES (KES test) | `docker.io/minio/kes:2025-03-12T09-35-18Z` | 401 |
| | `quay.io/minio/kes:2025-03-12T09-35-18Z` | 200 |
| Operator v7.1.1 (upgrade test) | `docker.io/minio/operator`, `operator-sidecar` | 200 |

The test scripts do not print pod states on a timeout, so the image pull
error itself is not in the logs; the 401 on the image every failing test
uses is the cause.

## Change

Tests only: the Operator's defaults (`DefaultMinIOImage`, the Helm
chart's `tenant.image`) and the examples are not changed. (2026-12-05: the
defaults moved to the fork's images in note 11; the base example's image in
note 17.)

- `testing/common.sh` names the images once: `TEST_MINIO_IMAGE`
  (`ghcr.io/aursu/minio:RELEASE.2026-12-01T11-12-05Z.aursu.7`) and
  `TEST_MC_IMAGE` (`ghcr.io/aursu/mc:RELEASE.2026-12-01T13-56-00Z.aursu.4`),
  each overridable from the environment. Both images have `bash` and
  `mc`, which the `mc` pods run.
- `apply_with_test_images <kustomization>` renders a kustomization,
  sets the Tenant's `spec.image` and every `minio/mc` container image,
  and applies it. It replaces `kubectl apply -k` for the tenants of the
  deploy, upgrade, cert-manager, policy-binding and KES tests, and the
  sts sample-data Job.
- Helm test: `--set tenant.image.repository/tag`.
- `mc` on the runner: the aursu/mc release binary, checked against its
  sha256 (pinned in `common.sh`; linux-amd64 only, other platforms set
  `OPERATOR_DEV_TEST` as before).
- KES test: `quay.io/minio/kes` with the same tag.
- Tenant hotfix test: image update from `aursu.6` to `aursu.7` of the
  server fork (the upstream `2024-07-10` and its hotfix image are gone).
  The test applies the Tenant with the second image, waits for it to be
  initialized and rolled out again, and reads back the data written
  before; it does not need hotfix release names.

Diagnostics (added after the first run of this pull request, where the
upgrade and hotfix tests still failed with only "timed out" in the log):

- `print_tenant_diagnostics`: the Tenant, its pods, `describe`, the
  namespace's events, every container's logs (init containers and the
  previous run included) and the Operator's log. `install_tenant` and
  `check_tenant_status` call it before they give up.
- The hotfix job's limit goes from 10 to 30 minutes, as the other Kind
  jobs have: the script waits up to 20 minutes for the Tenant, so the job
  was cancelled before the script could report anything.

Second run (diagnostics on): upgrade and hotfix passed; policy-binding
and KES failed. In policy-binding, three of four pool pods ran; on the
fourth node the sidecar's init container could not reach the API server
(`dial tcp 10.96.0.1:443: i/o timeout`, four attempts over four minutes)
and the upstream validator panics on that. KES: the Operator never set
the Tenant's status in ten minutes (no diagnostics there yet). Not the
images, not this fork's code: a node of the Kind cluster without a route
to the API service. The tests also started while the nodes were
`NotReady`. Hence:

- `setup_kind` waits for every node to be Ready and every `kube-system`
  pod to be Ready before it returns.
- The diagnostics add the nodes, the `kube-system` pods and kube-proxy's
  logs; `check_tenant_status` prints them when the Tenant gets no status
  either (`wait_resource_status` exits, so it runs in a subshell).

Not changed: `install_minio`, `install_mc`, `install-mc.sh`,
`setup_testbed` and the decommission scripts still download from
`dl.min.io`; no CI job uses them. `testing/tenant-logs` and
`testing/tenant-prometheus` do not exist (dead branches of
`install_tenant`, as upstream).

## Tests

- Every kustomization the tests apply, rendered with the override
  (kustomize v5.7.1, yq v4.47.1): every `image:` in the output is the
  fork image (Tenants) or the `mc` image (sts sample-data Job).
- shellcheck v0.10.0 with the CI's exclusions: 0 findings before and
  after.
- The Kind tests themselves run on this pull request.
