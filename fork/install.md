# Installing the fork's Operator with Argo CD

How to install a release of this fork, `v7.1.1-aursu.<N>`, with Argo CD, what to
expect when it replaces an upstream MinIO Operator, and how tenants behave when their
servers restart. Written for `v7.1.1-aursu.21`. For a later release, change the tag;
the chart follows it.

## What gets installed

| Part | Source |
|---|---|
| Chart | `helm/operator` in this repository, at the release tag. Charts are not published to a Helm or OCI registry yet: install from git. |
| Operator image | `ghcr.io/aursu/minio/operator:v7.1.1-aursu.21` |
| Sidecar image (init container and sidecar of every tenant pod) | `ghcr.io/aursu/minio/operator-sidecar:v7.1.1-aursu.21`. The Operator picks it from its own release tag ([note 11](notes/11-default-images.md)); `operator.sidecarImage` is empty by default. |
| Default MinIO image for new tenants | `ghcr.io/aursu/minio:RELEASE.2026-12-24T09-32-06Z.aursu.20` |
| Default KES image (`spec.kes` without `image`) | `ghcr.io/aursu/kes:2025-03-12T09-35-18Z.aursu.2`, from the KES fork, aursu/minio-kes |
| CRDs | `Tenant` and `PolicyBinding`, rendered by the chart (`operator.installCRDs: true`) |

The repository and all four images are public: Argo CD needs no repository
credentials and the nodes need no image pull secret. The images are built for
`linux/amd64` only. A release publishes both Operator images under its tag or
neither ([note 09](notes/09-release-publish-after-both.md)); their digests:
`docker buildx imagetools inspect ghcr.io/aursu/minio/operator:<tag>` (and
`.../operator-sidecar:<tag>`).

## Requirements

- Kubernetes 1.30 or later.
- Nodes for the Operator's rolling update. The chart runs 2 Operator pods
  (`operator.replicaCount`) with a required pod anti-affinity by hostname: no two
  Operator pods on one node. A rolling update starts a new pod before an old one
  stops, so it needs **one more schedulable node than replicas** (3 for the
  default). With fewer, the new pod stays `Pending` (`didn't match pod
  anti-affinity rules`) and the sync never finishes. On a small cluster set
  `operator.replicaCount: 1`, or relax `operator.affinity`.

## The Application

```yaml
apiVersion: argoproj.io/v1alpha1
kind: Application
metadata:
  name: minio-operator
  namespace: argocd
  # No resources-finalizer here: see "Deleting" below.
spec:
  project: default
  source:
    repoURL: https://github.com/aursu/operator
    path: helm/operator
    targetRevision: v7.1.1-aursu.21
    helm:
      # Must equal the release name of an existing installation; see below.
      releaseName: operator
      valuesObject: {}
  destination:
    server: https://kubernetes.default.svc
    namespace: minio-operator
  syncPolicy:
    syncOptions:
      - CreateNamespace=true
      - ServerSideApply=true
```

- **`targetRevision` is the tag**, not `master`. An upgrade is a change of this
  line.
- **`ServerSideApply=true`.** Recommended for the CRDs: the `Tenant` CRD is about
  245 KiB of YAML, and client-side apply keeps a copy of every object in the
  `last-applied-configuration` annotation (limit 256 KiB). Today the copy fits
  (about 95 KB of compact JSON; the fork's kind tests apply the CRDs client-side),
  server-side apply keeps no copy at all.
- **`releaseName`.** The chart puts the release name into the Operator
  Deployment's selector (`app.kubernetes.io/instance`), and a selector cannot be
  changed. When Argo CD takes over an Operator installed with Helm, set
  `releaseName` to that Helm release's name (`helm list -n minio-operator`), or
  the sync fails on the Deployment. On a new cluster any name works; `operator` is
  the name the upstream documentation uses.

### Pinning the images by digest

To pin the release's images by digest rather than by tag:

```yaml
      valuesObject:
        operator:
          image:
            repository: ghcr.io/aursu/minio/operator@sha256
            digest: <digest of the operator image, without "sha256:">
          sidecarImage:
            repository: ghcr.io/aursu/minio/operator-sidecar@sha256
            digest: <digest of the sidecar image of the same release, without "sha256:">
```

Set both, or neither: once `sidecarImage` is set, the Operator uses it as given
and no longer follows its own release.

## Checking the installation

```sh
kubectl -n minio-operator rollout status deployment/minio-operator
kubectl -n minio-operator logs deployment/minio-operator | grep 'Sidecar image'
```

The log line must read:

```
Sidecar image for tenant pods: ghcr.io/aursu/minio/operator-sidecar:v7.1.1-aursu.21 (from operator release v7.1.1-aursu.21)
```

Then, for each tenant, every pod runs the sidecar of the release:

```sh
kubectl -n <tenant namespace> get pods -l v1.min.io/tenant=<tenant> \
  -o jsonpath='{range .items[*]}{.metadata.name}{" "}{.spec.initContainers[*].image}{" "}{.spec.containers[*].image}{"\n"}{end}'
```

## Replacing an upstream Operator

**[upgrade.md](upgrade.md)**: the audit before, the order of the steps, the checks
after, and what to do when it goes wrong. In short: the fork's sidecar differs from
the upstream one, so **every tenant pod is restarted once** when the fork's
Operator takes over; data and the tenant's configuration are kept, and
`spec.env[].valueFrom` values reach `config.env` ([note
01](notes/01-sidecar-env-valuefrom.md)), which the upstream sidecar wrote empty.
The restart changes the configuration (the client secret goes from empty to its
value; upstream's signing key leaves `config.env`, [note
14](notes/14-no-upstream-minisign-key.md)), so the tenant does not accept writes
for a while: plan a maintenance window.

Upgrading from an earlier release of this fork: the sidecar changes. From `.8` to
`.9` and later the Operator patches the new sidecar image into the running pods,
one pod at a time, and no MinIO server restarts ([note
32](notes/32-in-place-image-patch.md)). From `.7` and older every tenant pod
restarts once. From `v7.1.1-aursu.4` and older to `.5` the
configuration changes as well (the signing key), with the same window; see the end
of [upgrade.md](upgrade.md).

**Before such an upgrade, check the tenants' `spec.readiness`.** A Tenant whose
readiness probe asks `/minio/health/cluster` stops a roll that changes the
configuration at its first pod, for good (see "No readiness probe" below):
`kubectl get tenant -A -o jsonpath='{range .items[*]}{.metadata.namespace}/{.metadata.name}: {.spec.readiness.httpGet.path}{"\n"}{end}'`.
Remove such a probe first, or restart that tenant's pods all at once when the roll
stops.

## Servers that restart

How a tenant behaves when its MinIO servers restart, and how the Operator
restarts them ([notes 22](notes/22-operator-driven-restarts.md),
[25](notes/25-operator-restarts-by-class.md),
[27](notes/27-rendered-configuration-applied.md),
[32](notes/32-in-place-image-patch.md)).

**Rule of MinIO.** A server starting up compares its binary and every `MINIO_*`
variable (except the root credentials and a few others) with the other servers of
the tenant, all pools together, and goes on only when at least half of them,
`(N-1)/2` of N servers, have the same. So a change of the MinIO image or of the
configuration cannot roll one server at a time: the restarted servers would wait
until that many others have restarted with the same, and in between the tenant
lacks write quorum for a time that grows with N.

**The Operator restarts the servers itself.** The pool StatefulSets are on
`updateStrategy: OnDelete`: the StatefulSet never replaces a pod, it only
re-creates a missing one from its latest pod template. The Operator compares each
pod with that template and restarts it by what differs:

| What changed | Examples | How |
|---|---|---|
| Pod labels or annotations | `poolsMetadata` | patched on the running pods, nothing restarts |
| The sidecar image only | an Operator upgrade | the image is pulled first on every node with a pod of the tenant; then patched into the running pods, one pod at a time: only the sidecar restarts, MinIO keeps running. The pod is not Ready while its sidecar restarts, so one pod at a time leaves the Service |
| The pod template, not the binary or the configuration | resources, probes, affinity, tolerations | one pod at a time; the next one only when every pod is Ready and every server sees all its drives |
| The MinIO image (`spec.image`), alone or with the sidecar image | | the image is pulled first on every node with a pod of the tenant; then patched into every running pod at once: only the `minio` container (and the sidecar) restarts, the pod and its volumes stay. A pod whose images a webhook rewrote when it was created, or whose update is refused, is deleted instead (event `RestartPatchFallback`); for a sidecar change the next pod then waits until every server sees every drive ([note 39](notes/39-restart-gates-review-03.md)) |
| The configuration | `spec.env`, a pool added or removed, a domain, KES, the configuration Secret or a Secret a `valueFrom` refers to (on confirmation, see "Changing the configuration") | every pod deleted at once; a removed pool's StatefulSet is deleted after that |

Before a restart, a pod from each new template is checked by a dry run (Pod
Security, quotas, webhooks). A restart waits (`Blocked`) while the tenant is not
green, while KES is not ready, and, for an image or configuration change, while a
pool is `OrderedReady` with a readiness or startup probe on the MinIO container
(see "No readiness probe" below). An image or configuration change does not wait
for health when the tenant is red (it serves nothing, and the change may be its
fix), when a pod cannot start (every outdated pod is replaced with it: alone on
the new revision it could not join the others), or when a pool is being added
(its servers wait for the others).

**The configuration check.** Before an image or configuration change restarts every
server, the new MinIO binary checks the new configuration ([note
54](notes/54-config-check-pod.md)). The Operator runs one short-lived pod per pool,
`<pool StatefulSet>-config-check`, from the new pod template, with
`minio server --check-config`: it reads `config.env`, the environment and the
arguments as a real start does, and starts no server. While it runs the phase is
`Validating` (a few seconds). Then:

- valid: the templates are written and the restart goes on;
- refused: nothing restarts, the phase is `Failed` (event
  `RestartConfigurationInvalid`) and the message names the settings by name, never
  a value, for example `api: MINIO_API_REQUESTS_MAX (ignored)`. A setting the
  servers would only log and run without (`ignored`) is refused like one they
  would not start with (`fatal`). Fix the Tenant or the configuration Secret: the
  next change is checked again;
- the check did not run (it failed, timed out after 120 s, or its pod did not
  start): nothing restarts, `Failed` (`RestartConfigurationCheckFailed`), tried
  again every minute;
- an image without the check (MinIO releases before `--check-config`): the
  change goes on unchecked, with a Warning event `RestartConfigurationNotChecked`.

What the check catches is the image's. aursu.15 and later also refuse a parity that
does not fit every pool, port 0 or a mismatch of `https://` endpoints and
certificates in a multi-server layout, KES and MinIO KMS settings that cannot be
loaded, and `--ftp` or `--sftp` options a start refuses; aursu.14 calls these valid
([aursu.15 release
notes](https://github.com/aursu/minio/blob/master/fork/releases/aursu.15.md)). A
refused KMS setting names every KMS variable that is set, with no subsystem, for
example `MINIO_KMS_KES_CERT_FILE, MINIO_KMS_KES_ENDPOINT, … (fatal)`. A KES server
that cannot be reached is not refused.

The check pod mounts what the pod template mounts (the configuration, Secrets,
certificates, the KES client certificate), but its drives are empty directories:
the check reads only their paths. A key or certificate kept on a drive is missing
there, and a valid configuration is refused.

The check pod carries no tenant label, so no Service, health check or disruption
budget counts it; it asks for 100m CPU and 256Mi of memory, and it is deleted when
the phase moves on.

**Removing a pool.** Decommission it first (`mc admin decommission start`),
wait until `mc admin decommission status` says it is complete, then remove it
from `spec.pools`. The remaining servers restart once, together, without it;
then the Operator deletes its StatefulSet (event `PoolRemoved`). Its volumes
stay, as for any StatefulSet.

A pool that was added and never initialized (its restart held, refused or not
started yet) can be taken out of `spec.pools` again without a decommission: it
holds no data. The Operator restarts the remaining servers without it if they
had already got its arguments, then deletes its StatefulSet ([note
38](notes/38-pool-removal-and-quota-review-03.md)).

**With a ResourceQuota in the tenant's namespace.** The dry run asks for one pod
more than the tenant has. A quota with no room for it does not stop a restart
that leaves the pods' requests and limits as they are or lowers them ([note
35](notes/35-restart-quota-lower-requests.md)). One that raises any of them, adds
one, removes one, changes the priority class or an init container's restart
policy needs the room (`Failed`, `RestartValidationFailed`). So does a pool that
does not have all its pods, a pool being added among them: its missing pods need
room, and an expansion the quota cannot take is refused before any server
restarts ([note 38](notes/38-pool-removal-and-quota-review-03.md)). An image change also needs room
for the pods that pull the image first (the MinIO image, the sidecar image, or
both), one per node, 100m CPU and 128Mi per image it pulls (so 200m and 256Mi
when an Operator upgrade and a new MinIO image come together), for as long as the
pull takes (`Failed`, `RestartPrePullRefused` otherwise). The pods that pull go when the restart
is held, refused or replaced, so a wrong tag does not keep its share of the quota
against the corrected image. Under a quota with no room for one per node, the ones
that fit stay between the retries (`Failed`, `RestartPrePullRefused`): that is how
the pull gets through such a quota in several rounds. They go when the Tenant
changes or the pull is done ([note 49](notes/49-prepull-sweep.md)). `status.restart` shows the target, the class,
the phase (`Blocked`, `PrePulling`, `Validating`, `Applying`, `Failed`, `Done`) and the pods
updated; a pod patched in place counts once its new containers run. The tenant's
state is `Restarting MinIO Pods` while servers restart and `Updating MinIO Pods`
for a sidecar or metadata change. Events `Restart*` say what happened:

```sh
kubectl -n <ns> get tenant <tenant> -o jsonpath='{.status.restart}'
```

Measured on a test cluster (kind, one node, 8 servers × 2 drives, `Parallel`):
deleting every pod at once left the tenant without write quorum for 3–4 s and
cost 1–4 failed writes and reads at 5 per second each; one pod at a time keeps the
quorum and costs 7–10 failed requests per pod (175–200 s for 8 pods). "All at once" holds for
`spec.podManagementPolicy: Parallel`; with `OrderedReady` the StatefulSet brings
the pods back one at a time and the window grows with the servers the erasure
sets need ([note 20](notes/20-pool-statefulset-recreate.md)).

The same with `.9`, 2 pools × 4 servers × 2 drives, about 4 requests per second per
watcher: an Operator upgrade (only the sidecar image changes) cost no failed
request; a new MinIO image, patched in place, 1.4-2.7 s of failed requests (7-12
reads of about 385, up to 8 writes of about 320); a configuration MinIO refuses,
none, as no server restarts; a configuration change, every pod at once, 3-4 s; a
pool added, 10 s without write quorum ([note 32](notes/32-in-place-image-patch.md),
[54](notes/54-config-check-pod.md)).

A pod that restarts for any other reason (a node reboot, an eviction, a pod moved)
comes back from its template: the same binary and the same configuration as the
others, so it rejoins in seconds.

A patch in place does not run the init container again: a pod keeps the
configuration its init container copied when the pod started, which is the
configuration of its revision either way.

**`v1.min.io/restarts: statefulset`** kept the StatefulSet's `RollingUpdate` up
to `v7.1.1-aursu.17`. The Operator now always restarts the pods itself: the
annotation has no effect, and the Operator says so once with a Warning event
`RestartsAnnotationIgnored`. Remove the annotation ([note
73](notes/73-remove-statefulset-restart-mode.md)).

**Status.** During a restart the tenant's health is not green: yellow while a pod
is not running, red when the cluster check fails, `currentState` `Waiting for Tenant
to be healthy`; green again within seconds of the servers ([notes
12](notes/12-tenant-health-status.md), [13](notes/13-pod-informer-watchlist.md)).

**No readiness probe on `/minio/health/cluster`.** A server that starts with a new
image or configuration is not healthy until half of the others have the same. With
`OrderedReady` the StatefulSet would wait for the first pod for ever, so the
Operator holds such a restart (`Blocked`, `OrderedReadyWithProbe`). Use
`Parallel`, and keep `spec.readiness` empty (the default).

**A restart held by `OrderedReadyWithProbe`.** What you see:

```sh
kubectl -n <ns> get tenant <tenant> -o jsonpath='{.status.restart.phase} {.status.restart.blockedBy}{"\n"}'
# Blocked ["OrderedReadyWithProbe"]
kubectl -n <ns> get events --field-selector reason=RestartBlocked
# ... StatefulSet <tenant>-pool-0 is OrderedReady and the MinIO container has a readiness or startup probe
```

It comes with a change of the MinIO image or of the configuration, on a tenant
whose pools are `OrderedReady` (`spec.podManagementPolicy`) and whose MinIO
container has a probe (`spec.readiness` or `spec.startup`). Such a change restarts
every server at once. An image is patched into the running pods, but a pod that
cannot be patched is deleted. With every pod deleted, `OrderedReady` creates
pod 1 only once pod 0 is Ready, and pod 0 is Ready only once half of its peers run.
Nothing would move, so the Operator does not start such a restart.

To let it go on, move the tenant to `Parallel`:

```sh
kubectl -n <ns> patch tenant <tenant> --type=merge -p '{"spec":{"podManagementPolicy":"Parallel"}}'
```

A StatefulSet cannot change its policy in place. The Operator deletes each pool's
StatefulSet with its pods orphaned and creates it again with `Parallel`. The new
StatefulSet takes over the running pods: nothing restarts by this (event
`StatefulSetRecreated`, [note 20](notes/20-pool-statefulset-recreate.md)). Then the
held restart goes on by itself. Check the policy:

```sh
kubectl -n <ns> get statefulsets -l v1.min.io/tenant=<tenant> \
  -o jsonpath='{range .items[*]}{.metadata.name} {.spec.podManagementPolicy}{"\n"}{end}'
```

Removing the probe instead also unblocks it, but that is a change of the pod
template too. Moving to `Parallel` is the simpler fix, and it keeps the next image
or configuration change free of the problem.

## Changing the configuration

The Operator renders each server's `config.env` itself, from the Tenant, the
configuration Secret (`spec.configuration`) and the Secrets `spec.env[].valueFrom`
refers to, into an immutable Secret `<tenant>-config-<hash>` of the tenant's
namespace ([note 27](notes/27-rendered-configuration-applied.md)). The pods mount
that Secret: every server of a revision runs exactly the same configuration, and a
pod that restarts gets it again, whatever the sources hold by then.

- **A change of the Tenant** (`spec.env`, pools, domains, KES, a new `valueFrom`
  reference, another configuration Secret) applies at once: every server
  restarts. So does an `optional` reference made required, with the value its
  key has by then ([note 36](notes/36-config-required-reference.md)).
- **A change in a Secret** (the configuration Secret, a Secret behind a
  `valueFrom`; for example a rotation by External Secrets) is not applied by
  itself. About 10 s after it, the Operator renders the new configuration and
  reports it as pending; nothing restarts:

  ```sh
  kubectl -n <ns> get tenant <tenant> -o jsonpath='{.status.configuration}'
  # {"applied":"71bc008e64811de8","pending":"5b04d8f1cfa4cba4","pendingSince":"..."}
  ```

  To apply it, put its hash on the Tenant (with `kubectl`, or in Git with Argo
  CD):

  ```sh
  kubectl -n <ns> annotate --overwrite tenant <tenant> v1.min.io/apply-configuration=5b04d8f1cfa4cba4
  ```

  Every server then restarts at once with it. A hash that is not the pending one
  applies nothing, so a newer change made after you looked is never applied by
  mistake. A Tenant change made while a Secret change waits applies at once, with
  the values already applied for the waiting change; the change keeps waiting
  under a new hash.
- **A Secret change that gives no configuration** (the root password removed, a
  referenced key deleted, the configuration Secret itself deleted) is reported in
  `status.configuration.message` and the event `ConfigurationInvalid`; the applied
  configuration stays, the servers keep running with it, and a pod that restarts
  gets it again. A **Tenant** change that gives none stops the tenant's sync until
  it is fixed.

The Operator talks to the servers with the root credentials they run, so a
rotated root password does not lock it out while the change waits.

Events: `ConfigurationRendered`, `ConfigurationPending`, `ConfigurationInvalid`.
The Operator deletes rendered Secrets that no pod and no pod template uses any
more.

### The OpenID provider (Keycloak) and restarts

Running servers need the provider only for SSO logins. With it down they keep
serving S3, IAM users, service accounts and the console; the console offers the
form login only, and its SSO button comes back by itself when the provider does.

**A server that starts while the provider is down** (MinIO `aursu.10` and later,
server notes [111](https://github.com/aursu/minio/blob/master/fork/notes/111-iam-without-openid-provider.md)
and [115](https://github.com/aursu/minio/blob/master/fork/notes/115-openid-roles-without-provider.md))
tries the provider once, then brings IAM up without it and retries OpenID in the
background. Until the provider answers:

- root, the built-in IAM users, their service accounts, policies and the console
  work; the console offers the form login only;
- SSO logins and `AssumeRoleWithWebIdentity` are refused with a retriable 503
  ("OpenID is being initialized");
- credentials issued earlier through OpenID keep working, and so do the service
  accounts created from them (`aursu.11` and later; in `aursu.10` those with a
  role policy got 403 `AccessDenied` from such a server).

When the provider answers, OpenID is initialized and SSO works again, without a
restart. So a provider outage no longer blocks restarts (node maintenance,
upgrades, a rotated configuration).

Measured 2026-12-22 with MinIO `aursu.19` and Operator `aursu.17`: the provider
was stopped and one server of a running tenant was deleted. The new pod logged
the failed OpenID try and loaded IAM 50 ms later, answered the health check, and
an IAM user listed all buckets through it; its console showed the form login.
After the provider was started again the pod initialized OpenID and its console
offered SSO, with no restart.

The first try waits as before: up to 5 s to connect and up to 1 min for the
response headers. A provider that accepts the connection but never answers delays
the start by that much; one that never finishes its response holds IAM (note 111).

**Older MinIO images** (upstream, `aursu.9` and earlier) wait for the provider:
a server that starts while it is down serves S3 to the root user only, and IAM
users, service accounts and the console are refused until it is back. With
those, restart MinIO only while the provider is reachable, and if it runs in the
same cluster, bring it up first. To restart such a server while the provider is
down:

1. set `MINIO_IDENTITY_OPENID_ENABLE=off` in the Tenant's `spec.env` (change the
   entry if it is there, add it if not; through Git with Argo CD): a change of the
   Tenant, so the Operator restarts every server at once. The servers start
   without OpenID: root, the built-in IAM
   users and the console work (measured). Not checked: service accounts of
   built-in users (expected to work), and credentials that come from OpenID
   identities — STS credentials and service accounts created by SSO users —
   expect those to be refused while OpenID is off; SSO itself is off;
2. when the provider is back, restore the previous value (or remove the entry):
   the servers restart at once again.

## Pod disruption budgets

**Off by default.** When on, the Operator keeps one PodDisruptionBudget per
pool, `<tenant>-<pool>`, sized from the erasure layout the tenant reports: one
server per pool may be evicted at a time (`kubectl drain`, node upgrades),
never more than the erasure sets can lose
([note 19](notes/19-pool-disruption-budgets.md)). Off, it creates, changes and
deletes no budget - the ones the upstream Operator v6 left stay as they are.

- For every tenant: the Operator's environment, in the chart values:

  ```yaml
  operator:
    env:
      - name: OPERATOR_STS_ENABLED
        value: "on"
      - name: OPERATOR_POOL_DISRUPTION_BUDGETS
        value: "on"
  ```

  (`operator.env` replaces the chart's list: your current list plus this
  entry.)
- For one tenant: the annotation `v1.min.io/pdb: enabled` on the Tenant; and
  `v1.min.io/pdb: disabled` turns them off for one tenant when they are on for
  all.
- **To stop them, set `v1.min.io/pdb: disabled`.** Removing the variable or the
  annotation leaves the budgets as they were last written - a budget of 0 stays
  0 - because off means the Operator touches no budget. `disabled` deletes every
  budget the tenant owns, the ones the upstream Operator v6 left included.

When on:

- **Drives already offline or healing** use up part of what a set can lose, and
  Kubernetes cannot see them: the budget shrinks by them, down to
  `maxUnavailable: 0` - no eviction from that pool until they are back. A drain
  then waits, **also the drain of the node with the failed drive**. The way
  out: `v1.min.io/pdb: disabled` for the time of the work; deleting that pod by
  hand once its node is cordoned (otherwise it comes back with the same failed
  drive); or `kubectl drain --disable-eviction`, which deletes the pods of that
  node without asking any budget - of this tenant or of anything else on it. The Operator notices a failed drive at its next health check
  (every 5 minutes while the tenant is green, every second while it is not).
- **Pods that are not Ready** follow Kubernetes' default: evicted only while the
  pool is within its budget.
- **Budgets left by the upstream Operator v6** (`minAvailable`, same names) are
  taken over: `minAvailable` is replaced by `maxUnavailable`.
- **Your own budget over the tenant's pods** (another name, e.g. a selector on
  `v1.min.io/tenant`, or an empty selector): the Operator keeps none for those
  pools, since two budgets over one pod make every eviction of it fail. Remove
  yours to use the Operator's.
- Tenant annotations: `v1.min.io/pdb-max-unavailable: "<n>"` allows more servers
  at once, capped by the layout - and in practice by about half of it: a server
  that is away counts twice, as a pod that is not Ready and by its offline
  drives, so 2 on a pool that can lose 2 servers lets the second eviction wait
  for the first server to come back; `v1.min.io/pdb: disabled` deletes the
  Operator's budgets of the tenant - also when the tenant does not answer, so it
  is the way out of a drain a budget blocks. Applied at the next health check.
- A pool whose layout cannot lose a single server gets no budget, with a warning
  in the Operator log.
- Objects written with the reduced-redundancy storage class, or before a higher
  standard parity was set, have less parity than the budget assumes and are not
  protected by it.

## Deleting

The chart renders the CRDs. If the Application carries the
`resources-finalizer.argocd.argoproj.io` finalizer, deleting the Application
deletes the CRDs, and Kubernetes then deletes **every Tenant** with them. Leave the
finalizer out (as above), and remove the CRDs by hand only when no tenant is left.
