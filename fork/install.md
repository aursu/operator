# Installing the fork's Operator with Argo CD

How to install a release of this fork, `v7.1.1-aursu.<N>`, with Argo CD, what to
expect when it replaces an upstream MinIO Operator, and how tenants behave when their
servers restart. Written for `v7.1.1-aursu.7`. For a later release, change the tag;
the chart follows it.

## What gets installed

| Part | Source |
|---|---|
| Chart | `helm/operator` in this repository, at the release tag. Charts are not published to a Helm or OCI registry yet: install from git. |
| Operator image | `ghcr.io/aursu/minio/operator:v7.1.1-aursu.7` |
| Sidecar image (init container and sidecar of every tenant pod) | `ghcr.io/aursu/minio/operator-sidecar:v7.1.1-aursu.7`. The Operator picks it from its own release tag ([note 11](notes/11-default-images.md)); `operator.sidecarImage` is empty by default. |
| Default MinIO image for new tenants | `ghcr.io/aursu/minio:RELEASE.2026-12-06T05-43-55Z.aursu.9` |
| CRDs | `Tenant` and `PolicyBinding`, rendered by the chart (`operator.installCRDs: true`) |

The repository and all three images are public: Argo CD needs no repository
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
    targetRevision: v7.1.1-aursu.7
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
Sidecar image for tenant pods: ghcr.io/aursu/minio/operator-sidecar:v7.1.1-aursu.7 (from operator release v7.1.1-aursu.7)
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

Upgrading from an earlier release of this fork: the sidecar changes, so every
tenant pod restarts once. From `v7.1.1-aursu.4` and older to `.5` the
configuration changes as well (the signing key), with the same window; see the end
of [upgrade.md](upgrade.md).

**Before such an upgrade, check the tenants' `spec.readiness`.** A Tenant whose
readiness probe asks `/minio/health/cluster` stops a roll that changes the
configuration at its first pod, for good (see "No readiness probe" below):
`kubectl get tenant -A -o jsonpath='{range .items[*]}{.metadata.namespace}/{.metadata.name}: {.spec.readiness.httpGet.path}{"\n"}{end}'`.
Remove such a probe first, or restart that tenant's pods all at once when the roll
stops.

## Servers that restart

How a tenant behaves when its MinIO servers restart, as measured on a test cluster
(4 servers × 2 drives). It is MinIO's own behaviour; the Operator does not change it.

**Rule of MinIO.** A server starting up compares its binary and every `MINIO_*`
variable (except the root credentials and a few others) with the other servers of
the tenant, all pools together, and goes on only when at least half of them,
`(N-1)/2` of N servers, have the same. So a change of the MinIO image or of the
configuration does not roll smoothly: the restarted servers wait until that many
others have restarted with the same, and in between the tenant can lack write
quorum. With 4 servers that is the second one; with 8, the fourth; with 16, the
eighth — the window grows with the number of servers. The windows below were
measured with 4.

1. **Restarts with the same binary and configuration** (a node reboot, a pod moved,
   an Operator upgrade that changes only the sidecar): the StatefulSet replaces the
   pods one at a time. Each server needs some seconds to reconnect to its peers, so
   writes can fail for a few seconds around each replacement and up to 10–30 s after
   the last one.
2. **The MinIO image changes** (`spec.image`): the Operator first tries MinIO's
   in-place update, which needs a signed binary in the image; the fork's images do
   not carry one, so it falls back to a rolling update of the StatefulSet. Old and
   new versions run side by side while it lasts, and the restarted servers wait for
   each other as in the rule above: writes failed for 10–35 s on the test cluster.
   Deleting all pods at once after the StatefulSet has been updated shortens it to
   about 10 s ([upgrade.md](upgrade.md), 2.4).
3. **The configuration changes** (`spec.env`, the configuration Secret, a Secret a
   `valueFrom` refers to): the new values reach `config.env` of every pod within
   seconds, but a running server keeps the environment it started with. They take
   effect when the servers restart. Restart all of them at once:
   ```sh
   kubectl -n <tenant namespace> delete pod -l v1.min.io/tenant=<tenant>
   ```
   The tenant is unavailable for about 20 s (19 s on the test cluster). Restarting
   them one by one makes them wait as in the rule above. "All at once" holds for
   `spec.podManagementPolicy: Parallel`; with `OrderedReady` the StatefulSet brings
   the pods back one at a time and the window grows with the servers the erasure
   sets need ([note 20](notes/20-pool-statefulset-recreate.md)).

**Status.** During any of these the tenant's health is not green: yellow while a pod
is not running, red when the cluster check fails, `currentState` `Waiting for Tenant
to be healthy`; green again within seconds of the servers ([notes
12](notes/12-tenant-health-status.md), [13](notes/13-pod-informer-watchlist.md)).

**No readiness probe on `/minio/health/cluster`.** It would close the window of 1,
but a server that starts with a new image or configuration is not healthy until
half of the others have the same, so with that probe the StatefulSet waits for it
forever:
an image change (2), and an Operator upgrade that changes the configuration (above),
stop at the first pod. `spec.readiness` stays empty by default.

### The OpenID provider (Keycloak) and restarts

Running servers do not need the provider except for SSO logins: with it down they
keep serving the console, S3 and IAM users. A server that **starts** while the
provider is unreachable waits for it to initialize IAM: it serves S3 to the root user
only; IAM users, service accounts (applications) and the console are refused until
the provider is back, then it recovers within seconds.

So restart MinIO (node maintenance, upgrades) only while the provider is reachable,
and if it runs in the same cluster, bring it up first. To restart MinIO while the
provider is down:

1. set `MINIO_IDENTITY_OPENID_ENABLE=off` in the Tenant's `spec.env` (change the
   entry if it is there, add it if not; through Git with Argo CD) and restart all
   pods at once as in 3. The servers start without OpenID: root, the built-in IAM
   users and the console work (measured). Not checked: service accounts of
   built-in users (expected to work), and credentials that come from OpenID
   identities — STS credentials and service accounts created by SSO users —
   expect those to be refused while OpenID is off; SSO itself is off;
2. when the provider is back, restore the previous value (or remove the entry) and
   again restart all pods at once.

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
