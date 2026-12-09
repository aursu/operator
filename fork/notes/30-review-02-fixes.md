# 30 - fixes after a second review: pool removal, a broken pod, the sources snapshot, an empty root password

Date: 2026-12-09. A second external review of #38-#40 was verified claim by
claim at `506aa981` by an independent agent (13 reproduction tests). Four
findings had to be fixed before the release of parts 2 and 3 of issue
#31; the rest waits (handover in the Operator's working notes).

## What

### A pool removed: the remaining servers restart first, by syncRestarts

`checkForPoolDecommission` handled a pool removed from the spec the
upstream way: an in-process `ServiceRestart` of the remaining servers, the
pool's StatefulSet deleted at once, `WaitingOnReady`. Since note 27 the
servers' arguments are in the rendered configuration, so the in-process
restart kept the removed pool in them. The removal is a change of the
class Servers, but by the time `syncRestarts` got to it the pool's pods
were gone, the tenant was red, and `TenantNotHealthy` held the restart for
good. Reproduced on the kind bench: four minutes `Blocked`, the tenant red
and not serving.

With Operator-driven restarts it now only reports the removed pools.
`syncRestarts` restarts the remaining servers with the new arguments (the
tenant is still green: the decommissioned pool is still there), and when
every remaining pod runs the target, `removePools` deletes the removed
pools' StatefulSets and their status entries (event `PoolRemoved`). With
`v1.min.io/restarts: statefulset` the old path is unchanged.

### A red tenant takes an image or configuration change

`TenantNotHealthy` keeps a voluntary restart off a degraded tenant. For a
change of the class ServersImage or Servers it no longer holds when the
tenant is red: every server restarts at once, so nothing more can be lost,
and the change may be the fix (a configuration that broke the cluster, or
the state master left the pool removal in: the build with this change got
that tenant green within 15 s of starting). A yellow tenant still serves,
and a restart still waits for it.

### A pod that cannot start, with a change of the class Servers

Pods that cannot start on their revision are replaced even when a
precondition holds. With a change of the class Servers or ServersImage
only the broken pod was replaced: on the new binary or configuration it
cannot join servers that run the old one (MinIO compares them at start),
so the tenant never became healthy and the restart stayed `Blocked`. One
server out for good; the same after a node outage, once its pod has been
Pending for five minutes.

Now such a change replaces every outdated pod at once, the broken ones
with them, without waiting for health (`KESNotReady` and
`OrderedReadyWithProbe` still hold it). And a written restart with servers
already split between the old and the new revision (a pod re-created
while the restart was held) no longer waits for health either: they cannot
form one cluster until the others restart.

### The sources of the applied configuration, kept in a Secret of their own

A rendered Secret is named after its `config.env` and is immutable, so
`sources.json` in it is the snapshot of its first render. A change of the
sources that leaves `config.env` as it is did not reach the snapshot:

- an optional reference to a Secret that did not exist yet: when the
  Secret was created later, `Hold` saw a new reference and applied it
  without confirmation;
- `spec.configuration` pointed at another Secret with the same content:
  the next rotation in it was applied without confirmation.

The sources of every decision now go into `<tenant>-config-sources`
(labelled `v1.min.io/configuration-sources`, annotated with the hash they
belong to, owned by the Tenant, never mounted), written before the status
names the hash. `appliedSources` reads them when their hash is the
applied one, else the rendered Secret's snapshot, as before.

### An empty root user or password renders nothing

`GetFullTenantConfig` counted `MINIO_ROOT_PASSWORD=""` as a password. A new
tenant then got an applied configuration MinIO cannot start with, and its
real password, added later, waited for confirmation. On a running tenant
a confirmed empty password stopped every server, and the Operator could
not restart them again with the fix (it calls the servers with the
running configuration's credentials). An empty value now counts as
missing: such a configuration is reported, never pending, never applied.

## Why not the obvious alternatives

- **Pool removal: render the new arguments, then delete the pool, then
  restart.** The tenant goes red between the two steps, which is what held
  the restart.
- **Drop `TenantNotHealthy` for every Servers-class change.** A yellow
  tenant still serves; restarting all its servers takes that away.
- **A broken pod: replace it and then the others, as two steps.** The
  first step is what made the split.
- **The sources: hash them into the rendered Secret's name.** A comment in
  the configuration Secret would then restart every server (note 26).
- **The sources: make the rendered Secret mutable.** It is mounted into the
  pods; immutability is what makes a revision's configuration fixed.

## Verification

On media-gw, Go 1.27.4: gofumpt, `go build`, `go vet` and golangci-lint
v2.15.0 (0 issues); `go test -race ./pkg/...` passes. New tests:
`TestServersChangeWithBrokenPod`, `...BrokenPodOrderedReady`,
`TestServersChangeSplit`, `TestTemplateChangeWithBrokenPod` (a bench that
drives `syncRestarts` over fake clients), `TestCheckForPoolDecommissionByOperator`,
`TestRemovePools`, `TestSyncConfigurationSourcesKept`,
`TestSyncConfigurationSecretRenamed`, `TestSyncConfigurationEmptyRootPassword`,
`TestSourcesSecret`, and cases in `TestPreconditions` and `TestRender`.
Each new test fails with its fix taken out.

Kind: `operator-restarts.sh` decommissions pool-1 with `mc`, removes it
from the Tenant, and checks that every pool-0 server restarted, the
StatefulSet and the status entry are gone, and the tenant is healthy.

r31 bench (kind, two pools of 4 × 2):

| Build | Pool removal after its decommission |
|---|---|
| master (`506aa981`) | `PoolRemoved` at once, then health red, the restart `Blocked TenantNotHealthy` for the four minutes observed |
| this change, started on that stuck tenant | the Servers restart within 15 s, green |
| this change, removal from a healthy two-pool tenant | pool-0 restarted at once 2 s after the change, pool-1 deleted 2 s later, green throughout |
