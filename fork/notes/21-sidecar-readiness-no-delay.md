# 21 - the sidecar's readiness probe starts at once

Date: 2026-12-06.

## What

`pkg/resources/statefulsets/minio-statefulset.go`: the sidecar's readiness
probe (`GET :4444/ready`, every second, one failure = not ready) has
`initialDelaySeconds: 0` instead of `5`.

## Why

`/ready` asks the local MinIO (`HEAD localhost:9000/minio/health/live`) and
answers 200 as soon as the server accepts connections, 500 before. The probe
already runs every second, so the delay protected nothing; it only postponed
the first check by 5 s after the containers started.

Ready therefore means "the MinIO process listens", not "the server is
initialized": any HTTP answer passes, a 503 of a server still waiting for its
peers included (`sidecar/pkg/sidecar/probes_handlers.go`). The Service and an
`OrderedReady` StatefulSet treat such a pod as ready; so does a
PodDisruptionBudget, which is why the budgets of [note 19](19-pool-disruption-budgets.md)
follow the drive state the tenant reports, not the pods' readiness.

Those 5 s count twice when all pods of a tenant restart:

- with `podManagementPolicy: OrderedReady` the StatefulSet creates the next pod
  only when the previous one is Ready, so the delay is added once per pod
  until the erasure sets have enough servers;
- the tenant's Service sends traffic only to Ready pods, with any policy.

Measured on a 7-worker test cluster, upgrade from upstream 6.0.3 to
`v7.1.1-aursu.6`, all pods of a 7 x 2 tenant (one set of 14, EC:4) deleted at
once with `OrderedReady`: a pod every ~9 s - ~3 s to start the containers,
<1 s init container, ~5 s to Ready - and reads failing for 46.7 s (5 servers
for quorum, one after another). With `Parallel` 22.6 s, of which the last ~5 s
were the same delay. The upgrade guide's kind numbers ("the Service without
endpoints for 9 s") show it too.

Expected without the delay: about 25 s for that tenant with `OrderedReady`,
about 17 s with `Parallel` (see [note 20](20-pool-statefulset-recreate.md)).

## Effect on running tenants

The pod template changes, so the first Operator release with this note rolls
every tenant's pods, as any release does that changes the sidecar image. Do
it in the same window as the image change (`upgrade.md`, one change per
tenant).

## Tests

`TestSidecarReadinessProbe` (`pkg/resources/statefulsets`): `/ready` on 4444,
initial delay 0, period 1, failure threshold 1. Not yet measured on a cluster
with a build of this branch.
