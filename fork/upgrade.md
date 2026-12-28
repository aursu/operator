# Upgrading a cluster from the upstream Operator

How to replace a running upstream MinIO Operator (`v6.0.x`, `v7.0.x`, `v7.1.x`)
with this fork's `v7.1.1-aursu.22` on a cluster that already has tenants, and how to
move the tenants to the fork's MinIO image in the same step. Upgrading from an
earlier release of this fork is at the end. A new installation, the Argo CD
Application, and how a tenant behaves when its servers restart are in
[install.md](install.md).

The procedure was run on a test cluster (kind, one node; a tenant of 4 servers × 2
drives with OIDC through Keycloak and its client secret through
`spec.env[].valueFrom`): upstream Operator `v6.0.3` and upstream MinIO
`RELEASE.2025-04-22T22-12-26Z` → the fork's Operator and MinIO
`RELEASE.2026-12-03T07-45-06Z.aursu.8`, with the fork's `v7.1.1-aursu.5`. Earlier,
Operator upgrades from upstream `v6.0.3` and `v7.0.0` with the MinIO image unchanged.
Numbers below are from that cluster; a larger tenant has a longer window (see "What
changes for a tenant"). `v7.1.1-aursu.6` differs from `.5` in its default MinIO image
(`RELEASE.2026-12-06T05-43-55Z.aursu.9`, used when a tenant sets no `spec.image`) and
the base image of the Operator's own images, not in what the Operator does.
`v7.1.1-aursu.7` keeps that default image and adds: pod disruption budgets for the
pools, off by default ([note 19](notes/19-pool-disruption-budgets.md)); a pool's
StatefulSet re-created when `podManagementPolicy` changes, its pods kept ([note
20](notes/20-pool-statefulset-recreate.md)); the sidecar's readiness probe without
an initial delay ([note 21](notes/21-sidecar-readiness-no-delay.md)).
`v7.1.1-aursu.8` changes how a tenant's servers restart and get their
configuration: the Operator restarts them itself, by what changed, and renders
their configuration into a Secret of its own, applying a change in a referenced
Secret only on confirmation ([notes 25](notes/25-operator-restarts-by-class.md),
[27](notes/27-rendered-configuration-applied.md),
[28](notes/28-restarts-review-fixes.md)–[30](notes/30-review-02-fixes.md)). Its
default MinIO image is `RELEASE.2026-12-09T01-05-51Z.aursu.11`.
`v7.1.1-aursu.9` patches new images into the running pods instead of re-creating
them ([notes 31](notes/31-in-place-patch-building-blocks.md),
[32](notes/32-in-place-image-patch.md)): an Operator upgrade restarts no MinIO
server, and a new MinIO image restarts only the `minio` containers. Before an image
or configuration change restarts the servers, the new MinIO binary checks the new
configuration ([note 54](notes/54-config-check-pod.md)). Its default MinIO image is
`RELEASE.2026-12-11T23-52-10Z.aursu.14`, a security release: read "MinIO aursu.14"
at the end before a tenant moves to it.
`v7.1.1-aursu.10` is the code of `.9` with a new default MinIO image,
`RELEASE.2026-12-12T17-34-29Z.aursu.15`, a security release whose configuration
check refuses more configurations that a start refuses: read "MinIO aursu.15" at
the end.
`v7.1.1-aursu.11` is the code of `.10` with a new default MinIO image,
`RELEASE.2026-12-14T23-54-00Z.aursu.16`, a security and data-loss release: read
"MinIO aursu.16" at the end.
`v7.1.1-aursu.12` keeps that default image and fixes one restart path: a Tenant
edit that changes `podManagementPolicy` together with the image or the
configuration (step 2.2 below) now gets the pre-pull and the configuration check
before its servers restart.
`v7.1.1-aursu.13` keeps that default image. A StatefulSet re-created for a new
`podManagementPolicy` keeps the template its pods run until the new one is pulled
and checked, and an all-at-once restart deletes its pods concurrently.
`v7.1.1-aursu.14` is the code of `.13` with a new default MinIO image,
`RELEASE.2026-12-17T22-36-52Z.aursu.17`, a security release that refuses an
`x-amz-*` request header its signature does not cover: read "MinIO aursu.17" at
the end if a proxy in front of a tenant adds such headers.
`v7.1.1-aursu.15` is the code of `.14` with a new default MinIO image,
`RELEASE.2026-12-18T14-49-06Z.aursu.18`, a security release (any user could act as
root through a presigned Signature V2 URL), and the KES fork's image as the
default KES image: read "MinIO aursu.18" at the end.
`v7.1.1-aursu.16` is the code of `.15` with the same default images; its CRD
reference in `docs/` covers the status fields ([note
69](notes/69-crd-reference-status.md)).
`v7.1.1-aursu.17` is the code of `.16` with a new default MinIO image,
`RELEASE.2026-12-20T17-23-16Z.aursu.19`, a security release (a `Deny` on a policy
condition and Object Lock could be bypassed, and OpenID sessions keep the policy
they were issued with): read "MinIO aursu.19" at the end.
`v7.1.1-aursu.18` keeps the default images of `.17`. It refuses a Tenant that turns
on SFTP without TLS, and it no longer has the `v1.min.io/restarts: statefulset`
mode: the Operator restarts the pods of every Tenant itself.
`v7.1.1-aursu.19` keeps the default MinIO image of `.18` and has the KES fork's
`2025-03-12T09-35-18Z.aursu.2` as its default KES image: read "KES aursu.2" at the
end if a tenant has KES.
`v7.1.1-aursu.20` has a new default MinIO image,
`RELEASE.2026-12-24T09-32-06Z.aursu.20`, a security release (one request could
exhaust a server's memory, a captured request could be replayed with another body,
batch expire deleted locked versions): read "MinIO aursu.20" at the end. It also
fixes Tenants that stopped the Operator or a neighbouring Tenant, and its Tenant
CRD lists the Pod fields of `k8s.io/api` v0.35.
`v7.1.1-aursu.21` is the code of `.20` with two changes: the sidecar exits 0 on
SIGTERM, so a deleted MinIO pod no longer ends in phase `Failed`, and the
`--hosts-template` flag, which no release could run with, is removed. Its default
MinIO and KES images are those of `.20`.
`v7.1.1-aursu.22` is the code of `.21` with a new default MinIO image,
`RELEASE.2026-12-27T10-15-53Z.aursu.21`, a data and availability release (FTP and
SFTP uploads never replicated, buckets disappeared after a pool expansion, a tier
on the deployment itself stopped every upload, one full drive refused writes):
read "MinIO aursu.21" at the end. Upgrading from `.7` … `.21` is at the end.

## What changes for a tenant

| Change | Why | Effect |
|---|---|---|
| Sidecar and init container image | the Operator puts its own sidecar into every tenant pod ([note 11](notes/11-default-images.md)) | every pod is replaced once |
| `config.env`: `spec.env[].valueFrom` values | the upstream sidecar wrote them empty; the fork's writes the value, or stops the pod when it cannot ([note 01](notes/01-sidecar-env-valuefrom.md)) | e.g. the OIDC client secret gets its value: SSO logins work again |
| `config.env`: `MINIO_UPDATE_MINISIGN_PUBKEY` | upstream added its own signing key to every tenant; the fork does not ([note 14](notes/14-no-upstream-minisign-key.md)) | the variable leaves `config.env` |
| `spec.image`, when moved to the fork's MinIO | upstream images are no longer all served (see the audit) | another binary |
| Pool StatefulSets on `OnDelete`; `config.env` from a Secret the Operator renders | the Operator restarts the servers itself ([notes 25](notes/25-operator-restarts-by-class.md), [27](notes/27-rendered-configuration-applied.md)) | the configuration volume changes: every server restarts once, all at once |

At start-up a MinIO server compares its binary and all its `MINIO_*` variables
(except the root credentials and a few others) with the other servers of the
tenant and goes on only when `(N-1)/2` of the N servers, all pools together, have
the same. The changes above change both. However the pods are replaced, **the
tenant does not accept writes for a while**: the restarted servers wait for each
other, the old ones lose their peers. With a rolling restart that lasts until
about half of the servers have restarted, so it grows with N; restarting all pods
at once makes it the start-up time of one server - **with `spec.podManagementPolicy:
Parallel`** (the default for a tenant the Operator creates). With `OrderedReady` the
StatefulSet brings the deleted pods back one at a time, each after the previous one
is Ready, and the window is the start-up of as many servers, one after another, as
the erasure sets need: on a 7-worker test cluster a 7 x 2 tenant was 46.7 s with
`OrderedReady` and 22.6 s with `Parallel` ([note 20](notes/20-pool-statefulset-recreate.md)).
Plan a maintenance window per tenant.

## 1. Audit before the upgrade

The commands need `kubectl` with access to all namespaces, and `jq`. None of them
prints a secret value. The Operator's namespace is `minio-operator` here, the
default of both the chart and the manifests; change it if yours differs.

### 1.1 `spec.env`: values the fork does not render

The upstream sidecar wrote an empty value for every `valueFrom`. The fork's
Operator resolves `valueFrom.secretKeyRef` when it renders `config.env`
([note 27](notes/27-rendered-configuration-applied.md)) and **renders nothing**
when the Secret or the key does not exist (unless the reference is `optional:
true`: then the variable is left out), for any other `valueFrom`
(`configMapKeyRef`, `fieldRef`, `resourceFieldRef`), and for a value with a line
break, which `config.env` cannot carry ([note
01](notes/01-sidecar-env-valuefrom.md)). A tenant taken over in that state is left
as it is: its pods keep running with the upstream sidecar, the Operator reports
the reason (`status.configuration.message`, event `ConfigurationInvalid`) and does
nothing else for it until the entry is fixed. (Up to `v7.1.1-aursu.7` the pods
were replaced and stopped in `Init:Error`.)

Sources other than `secretKeyRef`, and plain values with a line break:

```sh
kubectl get tenants -A -o json | jq -r '
  .items[] | "\(.metadata.namespace)/\(.metadata.name)" as $t | (.spec.env // [])[] |
  if .valueFrom == null then
    select((.value // "") | test("[\r\n]")) | "\($t): \(.name): the value has a line break"
  elif .valueFrom.secretKeyRef == null then
    "\($t): \(.name): valueFrom.\(.valueFrom | keys[0]) is not supported"
  else empty end'
```

Every `secretKeyRef`: the Secret and the key exist, the value has no line break:

```sh
kubectl get tenants -A -o json | jq -r '
  .items[] | .metadata.namespace as $ns | (.spec.env // [])[] | select(.valueFrom.secretKeyRef) |
  [$ns, .name, .valueFrom.secretKeyRef.name, .valueFrom.secretKeyRef.key,
   (.valueFrom.secretKeyRef.optional // false)] | @tsv' |
while IFS=$'\t' read -r ns var secret key optional; do
  value=$(kubectl -n "$ns" get secret "$secret" -o json 2>/dev/null |
    jq -r --arg k "$key" 'if .data | has($k) then .data[$k] else "-" end')
  if [ -z "$value" ] || [ "$value" = - ]; then
    [ "$optional" = true ] || echo "$ns: $var: no Secret $secret or no key $key"
  elif [ "$(printf '%s' "$value" | base64 -d | tr -dc '\r\n' | wc -c)" -ne 0 ]; then
    echo "$ns: $var: Secret $secret key $key: the value has a line break"
  fi
done
```

No output: nothing to fix. Fix what is listed before the upgrade (step 2.2).

### 1.2 Upstream's signing key

Upstream wrote `MINIO_UPDATE_MINISIGN_PUBKEY` with upstream MinIO's key into
every tenant's `config.env`. The fork's Operator no longer does, but the variable
stays if the tenant sets it itself: in `spec.env`, or in the configuration Secret,
for instance when its `config.env` was once copied from a running pod. There it
overrides the key built into the fork's MinIO, and an update of the server binary
(`mc admin update`) fails its signature check.

```sh
kubectl get tenants -A -o json | jq -r '.items[] |
  select(any(.spec.env[]?; .name == "MINIO_UPDATE_MINISIGN_PUBKEY")) |
  "\(.metadata.namespace)/\(.metadata.name): spec.env"'
kubectl get tenants -A -o jsonpath='{range .items[*]}{.metadata.namespace}{" "}{.spec.configuration.name}{"\n"}{end}' |
while read -r ns secret; do
  kubectl -n "$ns" get secret "$secret" -o jsonpath='{.data.config\.env}' | base64 -d |
    grep -q MINIO_UPDATE_MINISIGN_PUBKEY && echo "$ns/$secret: config.env"
done
```

The variable takes part in MinIO's start-up comparison. Remove it in the same
change as the rest (step 2.2), not before or after: each separate change of the
configuration is another window.

### 1.3 Probes and the number of servers

```sh
kubectl get tenants -A -o json | jq -r '.items[] |
  "\(.metadata.namespace)/\(.metadata.name) servers=\([.spec.pools[].servers] | add)" +
  " readiness=\(.spec.readiness.httpGet.path // "-") liveness=\(.spec.liveness.httpGet.path // "-")" +
  " startup=\(.spec.startup.httpGet.path // "-")" +
  " podManagementPolicy=\(.spec.podManagementPolicy // "-")"'
kubectl get tenants -A -o jsonpath='{range .items[*]}{.metadata.namespace}{"\n"}{end}' | sort -u |
  while read -r ns; do
    kubectl -n "$ns" get statefulsets -o jsonpath='{range .items[*]}{.metadata.namespace}/{.metadata.name} {.spec.podManagementPolicy} zone={.spec.template.metadata.labels.v1\.min\.io/zone}{"\n"}{end}'
  done
```

- **A probe on `/minio/health/cluster`** (readiness or startup): a server that
  starts with the new binary and configuration is not healthy until `(N-1)/2`
  others have the same, so the StatefulSet waits for its first pod forever. Remove
  such a probe in step 2.2. A liveness probe there would kill the waiting servers.
  Probes on `/minio/health/live` are fine: it answers while a server waits.
- **`servers`** is N. The window of a rolling restart grows with N; for a tenant
  of many servers restart all pods at once (the Operator does, 2.3).
- **`podManagementPolicy=OrderedReady`**: restarting all pods at once still brings
  them back one at a time (see "What changes for a tenant"). To have them start
  together, set `Parallel` (2.2, 2.5). The field cannot change in a StatefulSet:
  an Operator with [note 20](notes/20-pool-statefulset-recreate.md) re-creates the
  StatefulSet itself, keeping the pods; it refuses (event
  `StatefulSetNotRecreated`) for a StatefulSet whose pods carry the legacy
  `v1.min.io/zone` label (`zone=` in the second command), which a new StatefulSet
  would not - every pod would be replaced. `v7.1.1-aursu.6` ignores the change;
  there, delete the StatefulSet with `kubectl delete sts <name> --cascade=orphan`
  and the Operator creates it again (**without `--cascade=orphan` every pod of the
  pool is deleted**) - but on a tenant of several pools, for every pool after the
  first, `.6` treats that as an expansion and restarts all MinIO servers (2.6 s on
  the test cluster, and the Operator holds the tenant in `Restarting MinIO` for up
  to 5 minutes). Not this way on `.6` for a tenant **with KES** (the Operator then
  fails every sync before it re-creates the pool) or with the **`zone` label**
  (every pod replaced).
- **The Tenant's field and the StatefulSets' policy differ** (the second command,
  which lists the KES StatefulSet too): a Tenant without `podManagementPolicy`
  means `Parallel`. An Operator with note 20 re-creates such StatefulSets on its
  first sync, with no change in Git - the pods stay, but know it before you
  install it. Set the field in the Tenant to what you want.

### 1.4 Images

```sh
kubectl get tenants -A -o json | jq -r '.items[] | "\(.metadata.namespace)/\(.metadata.name)" +
  " image=\(.spec.image) pullPolicy=\(.spec.imagePullPolicy // "-") kes=\(.spec.kes.image // "-")"'
```

Upstream MinIO and `mc` images on `quay.io/minio` and Docker Hub answer `401` or
`denied` for some tags ([note 04](notes/04-test-images.md)). A tenant on such an
image keeps running from the nodes' image cache, but a pod that has to pull it
again (a new node, `imagePullPolicy: Always`, an evicted image) stays in
`ImagePullBackOff`. The Operator upgrade replaces every pod, and with
`imagePullPolicy: Always` each of them pulls. Move such tenants to the fork's MinIO,
`ghcr.io/aursu/minio:<release>`, in the same change (step 2.2). KES: the fork's
default is `ghcr.io/aursu/kes:2025-03-12T09-35-18Z.aursu.2`, upstream's last
release rebuilt by the KES fork with its fixes ([note 11](notes/11-default-images.md)); upstream's
`quay.io/minio/kes:2025-03-12T09-35-18Z` is still served, `docker.io/minio/kes`
is not.

### 1.5 The Operator's installation

```sh
helm list -A | grep -i operator
kubectl -n minio-operator get deployment minio-operator \
  -o jsonpath='{.metadata.labels}{"\n"}{.spec.selector.matchLabels}{"\n"}{.spec.replicas}{"\n"}'
kubectl get nodes
```

- **How it was installed.** Upgrade it the same way: Helm (or Argo CD with the
  Helm chart) when `helm list` shows it and the labels have
  `app.kubernetes.io/managed-by: Helm`; Kustomize when the selector is
  `name: minio-operator`. Changing the method on the way is not covered here.
- **The Helm release name** is in the Deployment's selector
  (`app.kubernetes.io/instance`), which cannot be changed: upgrade the same
  release; with Argo CD set `helm.releaseName` to it ([install.md](install.md)).
- **Nodes.** The chart's Operator pods have a required anti-affinity by node; a
  rolling update of the Operator needs one more schedulable node than replicas
  ([install.md](install.md), "Requirements").
- **CRDs.** The fork's CRDs are upstream `v7.1.1`'s with optional additions
  (`spec.pools[].terminationGracePeriodSeconds`, and in the Tenant status
  `restart` and `configuration`): apply them over the old ones, never delete them
  first. With an older Tenant CRD the API server drops the two status fields:
  the Operator then cannot tell an applied configuration from a new one, so a
  change in a Secret is applied without confirmation, and `status.restart` shows
  nothing. Deleting a CRD deletes every Tenant. With Argo CD, the
  Application must not carry `resources-finalizer.argocd.argoproj.io`
  ([install.md](install.md), "Deleting"):
  `kubectl -n argocd get application <name> -o jsonpath='{.metadata.finalizers}'`.
- **The OpenID provider** must be reachable during the upgrade: a server that
  starts without it serves only the root user until it is back ([install.md](install.md),
  "The OpenID provider (Keycloak) and restarts").

## 2. The upgrade

One change per tenant, so the pods are replaced once: the Operator is stopped,
the tenants are prepared, the fork's Operator applies everything together, and
all pods of the tenant are restarted at once. Upgrading the Operator first and
changing the image afterwards replaces every pod twice, with a window each time;
letting the StatefulSet replace the pods one at a time makes the window as long as
the restart of about half of them.

| Order (test cluster, 4 servers) | Pods replaced | Writes failing |
|---|---|---|
| Operator upgraded, then `spec.image` changed | twice | ~45 s, then ~35 s |
| Operator stopped, tenant changed, Operator upgraded, pods replaced one at a time | once | ~50 s |
| The same, all pods deleted at once (2.1–2.4) | once | ~10 s (the Service without endpoints for 9 s) |

### 2.1 Stop the upstream Operator

```sh
kubectl -n minio-operator scale deployment/minio-operator --replicas=0
kubectl -n minio-operator get pods      # none left
```

With Argo CD, turn off automated sync of the Operator's Application first, or it
scales the Deployment back. The tenants keep running; nothing restarts while the
Operator is stopped.

### 2.2 Prepare the tenants

For each tenant, in Git with Argo CD:

- fix what 1.1 found;
- remove `MINIO_UPDATE_MINISIGN_PUBKEY` from `spec.env` and from the configuration
  Secret (1.2);
- remove a readiness or startup probe on `/minio/health/cluster` (1.3);
- `spec.podManagementPolicy: Parallel` if it is `OrderedReady` and the Operator you
  install has [note 20](notes/20-pool-statefulset-recreate.md) (1.3): the Operator
  re-creates the StatefulSets with the new policy and keeps the pods (2.5);
- set `spec.image` to the fork's MinIO, e.g.
  `ghcr.io/aursu/minio:RELEASE.2026-12-27T10-15-53Z.aursu.21`, and `spec.kes.image`
  to `ghcr.io/aursu/kes:2025-03-12T09-35-18Z.aursu.2` if the tenant has KES.

The running servers do not see any of it: they keep the environment and the
binary they started with.

### 2.3 Install the fork's Operator

**Helm**, the same release name (1.5). The chart is in git, not in a chart
repository:

```sh
git clone --depth 1 --branch v7.1.1-aursu.14 https://github.com/aursu/operator
helm upgrade <release> operator/helm/operator -n minio-operator -f <your values>
```

Pass your own values, not `--reuse-values`, and check they set neither
`operator.image` nor `operator.sidecarImage` to an upstream image. `helm upgrade`
restores the replica count and updates the CRDs (the chart renders them).

**Argo CD** with the Helm chart: point the Application at this repository
([install.md](install.md), "The Application"): `repoURL:
https://github.com/aursu/operator`, `path: helm/operator`, `targetRevision:
v7.1.1-aursu.14`, `helm.releaseName` the existing release, then turn automated sync
back on (or sync).

**Kustomize:**

```sh
kubectl apply --server-side -k 'github.com/aursu/operator/resources?ref=v7.1.1-aursu.14'
```

The fork's `resources/` keeps upstream's names (namespace `minio-operator`,
Deployment `minio-operator`, selector `name: minio-operator`), and the Deployment
there has 2 replicas again. Not run on the test cluster; the fork's CI upgrade test
installs upstream this way and then changes only the images.

What follows:

1. The Operator starts and logs its sidecar (see 3).
2. For each tenant it renders the configuration into `<tenant>-config-<hash>`
   (event `ConfigurationRendered`, `status.configuration.applied`), puts the pool
   StatefulSets on `OnDelete` and writes their new pod template (`RestartStarted`,
   class `Servers`).
3. When `spec.image` changed, it pulls the new image on every node with a pod of
   the tenant first (phase `PrePulling`). Then it deletes every pod of the tenant
   at once (`RestartServers`), and the servers start together with the same
   binary and configuration (`RestartDone`). The status goes yellow, red
   (`Waiting for Tenant to be healthy`), and back to `Initialized / green` when all
   servers answer. A tenant that is not green, or a pool that is `OrderedReady`
   with a probe on the MinIO container, holds this step (`status.restart.phase`
   `Blocked`, see 1.3).

Up to `v7.1.1-aursu.17`, `v1.min.io/restarts: statefulset` on a Tenant kept
`RollingUpdate`. The annotation no longer has an effect: the Operator restarts the
pods itself and says so with a Warning event `RestartsAnnotationIgnored`, once
after each start of the Operator
([note 73](notes/73-remove-statefulset-restart-mode.md)).

### 2.4 Restart all pods at once

The Operator does this itself (2.3). This step was for a tenant with
`v1.min.io/restarts: statefulset` on `v7.1.1-aursu.17` or earlier, and for the
upgrades between early releases of this fork below that refer to it.

Once the Operator has updated the tenant's StatefulSets - every StatefulSet shows
the new `podManagementPolicy` (2.2) and its `updateRevision` is not the
`controller-revision-hash` of its pods (the StatefulSet may already have replaced
its first pod) - delete all pods of the tenant at once:

```sh
kubectl -n <ns> get sts -l v1.min.io/tenant=<tenant> \
  -o jsonpath='{range .items[*]}{.metadata.name} {.spec.podManagementPolicy} {.status.updateRevision}{"\n"}{end}'
kubectl -n <ns> get pods -l v1.min.io/tenant=<tenant> -L controller-revision-hash
kubectl -n <ns> delete pod -l v1.min.io/tenant=<tenant> --wait=false
```

Compare the pods' revision with `updateRevision`, not `currentRevision` with
`updateRevision`: a StatefulSet the Operator has just re-created for the policy
(note 20) may show both as the new revision while its pods still run the old one.
If a StatefulSet keeps the old policy, look for the Tenant's
`StatefulSetNotRecreated` event: it says why.

All servers then start together with the same binary and configuration and find
each other at once. On the test cluster the tenant answered again 10 s after the
delete, each pod replaced once (the first one twice, the StatefulSet had just
replaced it). Without this step the StatefulSet goes on one pod at a time and the
window lasts until about half of the servers have restarted (~50 s with 4
servers, longer with more). For a tenant of several pools, wait until every
pool's StatefulSet shows the new revision.

### 2.5 `podManagementPolicy` together with the image

A StatefulSet that the Operator re-creates for a new policy keeps the pod template
its pods run ([note 61](notes/61-recreated-statefulset-keeps-pod-template.md)).
The Tenant's new image and configuration reach it as any change of the template
does: after the pre-pull and the configuration check. A pod re-created meanwhile
(a drain, an eviction, a lost node) starts on the template the other pods run. So
the policy can change in the same edit as the image (2.2).

With an Operator before `.13` (`.11`, `.12`) the re-created StatefulSet took the
Tenant's template at once, before the check, and a pod re-created before
`RestartDone` started on it: on a refused configuration it could not start, and
the Operator did nothing until the Tenant changed
([note 60](notes/60-policy-edit-of-its-own.md)). On those, change the policy in an
edit of its own, while no other change of the pod template is pending: the policy
first, then the image or the configuration.

## 3. Checks after the upgrade

The Operator runs the fork and its own sidecar:

```sh
kubectl -n minio-operator logs deployment/minio-operator | grep 'Sidecar image'
kubectl -n minio-operator logs deployment/minio-operator | grep -c 'event bookmark expired'
```

The first line names `ghcr.io/aursu/minio/operator-sidecar:v7.1.1-aursu.14`; the
count is 0 ([note 13](notes/13-pod-informer-watchlist.md): a non-zero count means
the Operator gets no pod events).

Every pod of a tenant runs the new images:

```sh
kubectl -n <ns> get pods -l v1.min.io/tenant=<tenant> -o jsonpath='{range .items[*]}{.metadata.name}{" "}{.spec.initContainers[*].image}{" "}{.spec.containers[*].image}{"\n"}{end}'
```

`config.env` in a pod: no upstream key, and the `valueFrom` variables have values.
The MinIO image has no `grep`; read the file and look at it outside the pod, without
printing it:

```sh
kubectl -n <ns> exec <pod> -c minio -- cat /tmp/minio/config.env | grep -c MINIO_UPDATE_MINISIGN_PUBKEY
kubectl -n <ns> exec <pod> -c minio -- cat /tmp/minio/config.env |
  sed -n 's/^export MINIO_IDENTITY_OPENID_CLIENT_SECRET="\(.*\)"$/\1/p' | tr -d '\n' | wc -c
```

0 lines with the key; the client secret (and any other `valueFrom` variable) has a
non-zero length.

The tenants:

```sh
kubectl get tenants -A -o custom-columns='TENANT:.metadata.name,NS:.metadata.namespace,STATE:.status.currentState,HEALTH:.status.healthStatus'
```

`Initialized` and `green`. Then the applications: an S3 write and read, an SSO login
in the console.

A readiness probe on `/minio/health/cluster` removed in 2.2: put it back only with
its cost in mind ([install.md](install.md), "No readiness probe"): every later image
or configuration change stops at the first pod with it.

## 4. When it goes wrong

| Symptom | Cause | What to do |
|---|---|---|
| The tenant's pods are not replaced; `status.configuration.message` says `tenant env <NAME>: ...`, event `ConfigurationInvalid` | a `spec.env` reference 1.1 should have found | fix the Secret, the key or the entry; the Operator renders the configuration about 10 s after a Secret change, at once after a Tenant change |
| The StatefulSet stops at its first pod (`updatedReplicas` 1, the pod not Ready); its log: `Waiting for at least <n> remote servers with valid configuration` | a readiness or startup probe on `/minio/health/cluster` (1.3) | remove the probe from the Tenant, then delete the tenant's remaining old pods at once ([install.md](install.md), "Servers that restart") |
| `status.restart.phase` stays `Blocked` | `blockedBy`: `TenantNotHealthy`, `KESNotReady` or `OrderedReadyWithProbe` | `status.restart.message` names it; fix that (1.3 for the probe), the restart goes on by itself |
| `status.configuration.message` set, event `ConfigurationInvalid` | the Tenant or a Secret gives no configuration: a missing Secret or key, no root user or password | fix the Secret or the Tenant; a Secret change that waits is listed in `status.configuration.pending` |
| `ImagePullBackOff` on `quay.io/minio/...` or `minio/...` | an upstream image no longer served (1.4) | set `spec.image` (`spec.kes.image`) to a served image |
| S3 works for root only; IAM users, service accounts and the console are refused; log `Waiting for OpenID to be initialized` | the server started while the OpenID provider was unreachable | bring the provider back (the servers recover within seconds), or [install.md](install.md), "The OpenID provider (Keycloak) and restarts" |
| SSO login fails after the upgrade | the client secret is empty in `config.env` (3) | the Operator's log line `Sidecar image` must name the fork's sidecar; check the `valueFrom` reference (1.1) |

**Going back** to the upstream Operator (`helm rollback`, or the previous
Application revision) was not run on the test cluster. Expect: every pod replaced
again with the upstream sidecar, which writes `valueFrom` values empty again (SSO
logins fail, as before the upgrade) and puts upstream's key back; and a window as
in "What changes for a tenant". The tenants keep the fork's MinIO image unless
`spec.image` is set back too.

## Upgrading from an earlier release of this fork

From `v7.1.1-aursu.1` … `.4` to `.5` or later (to `.8`, also what "From `.7` to `.8`" below says):

- the sidecar changes, so every tenant pod is replaced once;
- `MINIO_UPDATE_MINISIGN_PUBKEY` leaves `config.env` ([note
  14](notes/14-no-upstream-minisign-key.md)): a change of the configuration, so
  the servers wait for `(N-1)/2` others as above, and the tenant does not accept
  writes for a while. Plan a window, as from upstream;
- a probe on `/minio/health/cluster` stops this upgrade at the first pod (1.3);
- if the configuration Secret carries the key itself (1.2), remove it in the same
  change;
- restarting all pods at once once the StatefulSet is updated (2.4) shortens the
  window here as well.

Changing `spec.image` as well: the same order as 2.1–2.4 (stop the Operator,
change the tenants, upgrade, restart all pods at once), so the pods are replaced
once.

From `.5` to `.6`: the sidecar image moves to the `.6` tag ([note
11](notes/11-default-images.md)), so every tenant pod is replaced once, with the
same binary and configuration: the servers start without waiting for each other,
but the rolling restart still leaves the tenant without write quorum for a while
(about 20–30 s for 4 servers on the test cluster). A tenant without `spec.image`
also moves to `.6`'s default MinIO image, aursu.9: set `spec.image` first if it
should not.

From `.6` to `.7`: the sidecar image moves to the `.7` tag and its readiness probe
loses its initial delay ([note 21](notes/21-sidecar-readiness-no-delay.md)), so
every tenant pod is replaced once, with the same binary and configuration, as from
`.5` to `.6`; restarting all pods at once (2.4) shortens the window. The default
MinIO image stays aursu.9. Pod disruption budgets stay off until they are turned
on ([install.md](install.md), "Pod disruption budgets"); a pool whose pods a
budget of another owner already covers gets none. A change of
`podManagementPolicy` no longer needs the manual StatefulSet deletion of 1.3: the
Operator re-creates the StatefulSet and keeps its pods ([note
20](notes/20-pool-statefulset-recreate.md)).

From `.7` to `.8` ([notes 25](notes/25-operator-restarts-by-class.md),
[27](notes/27-rendered-configuration-applied.md),
[28](notes/28-restarts-review-fixes.md)–[30](notes/30-review-02-fixes.md)):

- the pool StatefulSets move to `OnDelete`, and the configuration volume to the
  Secret the Operator renders: **every server of every tenant restarts once, all
  at once**, by the Operator, as in 2.3.
  On the test cluster (kind, 8 servers × 2 drives, under load) the Operator
  restarted the servers 13 s after `helm upgrade` (its own pod's start) and
  the tenant was without write quorum for about 3 s: 1 write and 1 read of 5 per
  second each failed;
- update the CRD with the Operator: `helm upgrade` does; with Kustomize apply
  `resources/` as in 2.3. The Tenant status gets `configuration`, which an older
  CRD drops;
- from now on a change of the configuration Secret or of a Secret behind
  `valueFrom` waits for confirmation ([install.md](install.md), "Changing the
  configuration"). Before, it reached `config.env` within seconds and took effect
  at the next restart. A rotation that should reach the servers needs
  `v1.min.io/apply-configuration`;
- a change of the Tenant's configuration (`spec.env`, the pools) restarts every
  server at once, without a manual step;
- a probe on `/minio/health/cluster` with `OrderedReady` holds the restart
  (`Blocked`, `OrderedReadyWithProbe`): 1.3 first;
- a tenant without `spec.image` also moves to `.8`'s default MinIO image,
  aursu.11, in the same restart: set `spec.image` first if it should not;
- removing a pool after its decommission needs no manual step: the remaining
  servers restart without it, then its StatefulSet is deleted ([install.md](install.md),
  "Removing a pool").

From `.8` to `.9` ([notes 32](notes/32-in-place-image-patch.md),
[33](notes/33-remove-inplace-update.md), [45](notes/45-api-savings-b.md)):

- the sidecar image moves to the `.9` tag. `.9` patches it into the running pods
  itself, one pod at a time: **no MinIO server restarts**. Each pod is out of the
  Service while its sidecar restarts (its readiness is the sidecar's). The init
  container's image is patched too and does not run again.
  On the test cluster (kind, 2 pools × 4 servers × 2 drives, under load) the
  8 sidecars were patched 2 s apart, MinIO was not restarted, and no request
  failed ([note 32](notes/32-in-place-image-patch.md));
- a tenant without `spec.image` moves to `.9`'s default MinIO image, aursu.14:
  pulled first, checked (below), then patched into every pod at once, only the
  `minio` containers restarting (1.4–2.7 s of failed requests on the test
  cluster). Set `spec.image` first if it should not, and read "MinIO aursu.14"
  below first: a tenant that signs in through OpenID may need a setting in the
  same step;
- the new sidecar image is pulled first on every node with a pod of the tenant
  (one short-lived pod per node, as for a MinIO image);
- a later change of `spec.image` patches the `minio` container of every pod at
  once instead of deleting the pods;
- a tenant whose pod images a mutating webhook rewrites, or whose pod updates a
  policy refuses, gets its pods deleted instead, as in `.8` (event
  `RestartPatchFallback`);
- an image or configuration change is checked by the new MinIO binary before any
  server restarts (phase `Validating`, [note 54](notes/54-config-check-pod.md)):
  a configuration it refuses restarts nothing (`Failed`,
  `RestartConfigurationInvalid`). Images before the MinIO release with
  `--check-config` skip the check, with a Warning event
  `RestartConfigurationNotChecked` ([install.md](install.md), "The configuration
  check");
- the opt-out (`v1.min.io/restarts: statefulset`) no longer gets MinIO's
  in-place update before the StatefulSet rolls a new image: the admin call
  `mc admin update` makes, sent by the Operator with artifacts it served on port
  4221. The fork's images never carried those artifacts, so for them nothing
  changes. A signed upstream image under the opt-out now rolls one pod at a time
  like any other image: the window of the rule above;
- the Operator no longer listens on port 4221, and the Service `operator` that
  led to it is gone from the chart and from `resources/`. `helm upgrade` deletes
  it; with Kustomize, delete it by hand:
  `kubectl -n minio-operator delete service operator`.
- the Operator's ClusterRole gets `watch` on `controllerrevisions`: `.9` keeps the
  pools' ControllerRevisions in a cache instead of reading them in every sync
  ([note 45](notes/45-api-savings-b.md)). `helm upgrade` and the Kustomize
  `resources/` update the ClusterRole with the Operator. Where the Operator's RBAC
  is managed apart from them (a ClusterRole of your own, rendered once into a
  GitOps repository), add `watch` to the `apps` `controllerrevisions` rule before
  the upgrade.

From `.9` to `.10` ([note 56](notes/56-default-minio-aursu15.md)): the Operator's
code is that of `.9`; the CRDs and the ClusterRole do not change.

- the sidecar image moves to the `.10` tag, patched into the running pods one pod
  at a time as from `.8` to `.9`: no MinIO server restarts;
- a tenant without `spec.image` moves to `.10`'s default MinIO image, aursu.15:
  pulled first, checked, then patched into every pod at once, only the `minio`
  containers restarting. Set `spec.image` first if it should not, and read "MinIO
  aursu.15" below first.

From `.8` or earlier straight to `.10`: what the steps above say up to `.9`, with
aursu.15 as the default MinIO image where they say aursu.14.

From `.10` to `.11` ([note 57](notes/57-default-minio-aursu16.md)): the Operator's
code is that of `.10`; the CRDs and the ClusterRole do not change.

- the sidecar image moves to the `.11` tag, patched into the running pods one pod
  at a time: no MinIO server restarts;
- a tenant without `spec.image` moves to `.11`'s default MinIO image, aursu.16:
  pulled first, checked, then patched into every pod at once, only the `minio`
  containers restarting. Set `spec.image` first if it should not, and read "MinIO
  aursu.16" below first.

From `.9` or earlier straight to `.11`: what the steps above say up to `.10`, with
aursu.16 as the default MinIO image where they say aursu.15 or aursu.14.

From `.11` to `.12` ([note 58](notes/58-recreated-statefulset-adoption.md),
[note 59](notes/59-release-12.md)): the CRDs, the ClusterRole and the default MinIO
image do not change.

- the sidecar image moves to the `.12` tag, patched into the running pods one pod
  at a time: no MinIO server restarts;
- a StatefulSet re-created for a new `podManagementPolicy` in the same edit as a
  change of the image or the configuration: the Operator now waits until the new
  StatefulSet has adopted the pods, then pre-pulls and checks as for any such
  change. With `.11` that edit restarted every server without the pre-pull and
  the check (issue #74). The new template is on the StatefulSet before the
  check, though: change the policy in an edit of its own (2.5).

From `.10` or earlier straight to `.12`: what the steps above say up to `.11`.

From `.12` to `.13` ([note 61](notes/61-recreated-statefulset-keeps-pod-template.md),
[note 62](notes/62-restart-pods-deleted-concurrently.md),
[note 63](notes/63-release-13.md)): the CRDs, the ClusterRole and the default MinIO
image do not change.

- the sidecar image moves to the `.13` tag, patched into the running pods one pod
  at a time: no MinIO server restarts;
- a StatefulSet re-created for a new `podManagementPolicy` keeps the template its
  pods run; the Tenant's image or configuration follows after the pre-pull and
  the check. The policy no longer needs an edit of its own (2.5);
- a restart that replaces every server at once deletes the pods concurrently:
  the servers deleted first wait less for the last one (up to the 1-6 s the
  deletes took one after another).

From `.11` or earlier straight to `.13`: what the steps above say up to `.12`.

From `.13` to `.14` ([note 65](notes/65-default-minio-aursu17.md)): the
Operator's code is that of `.13`; the CRDs and the ClusterRole do not change.

- the sidecar image moves to the `.14` tag, patched into the running pods one pod
  at a time: no MinIO server restarts;
- a tenant without `spec.image` moves to `.14`'s default MinIO image, aursu.17:
  pulled first, checked, then patched into every pod at once, only the `minio`
  containers restarting. Set `spec.image` first if it should not, and read "MinIO
  aursu.17" below first.

From `.12` or earlier straight to `.14`: what the steps above say up to `.13`,
with aursu.17 as the default MinIO image where they say aursu.16, aursu.15 or
aursu.14.

From `.14` to `.15` ([note 66](notes/66-default-minio-aursu18-kes-fork.md)): the
Operator's code is that of `.14`; the CRDs and the ClusterRole do not change.

- the sidecar image moves to the `.15` tag, patched into the running pods one pod
  at a time: no MinIO server restarts;
- a tenant without `spec.image` moves to `.15`'s default MinIO image, aursu.18:
  pulled first, checked, then patched into every pod at once, only the `minio`
  containers restarting. Set `spec.image` first if it should not, and read "MinIO
  aursu.18" below first;
- a tenant with `spec.kes` and without `spec.kes.image` moves to the KES fork's
  image, `ghcr.io/aursu/kes:2025-03-12T09-35-18Z.aursu.1`: the KES StatefulSet
  replaces its pods one at a time, the MinIO servers do not restart. With
  `spec.kes.replicas: 1` no KES pod runs while that one is replaced; set
  `spec.kes.image` first to choose the moment.

From `.13` or earlier straight to `.15`: what the steps above say up to `.14`,
with aursu.18 as the default MinIO image where they say aursu.17, aursu.16,
aursu.15 or aursu.14.

From `.15` to `.16` ([note 69](notes/69-crd-reference-status.md)): the
Operator's code is that of `.15`; the CRDs, the ClusterRole and the default
MinIO and KES images do not change.

- the sidecar image moves to the `.16` tag, patched into the running pods one pod
  at a time: no MinIO server restarts.

From `.14` or earlier straight to `.16`: what the steps above say up to `.15`.

From `.16` to `.17` ([note 70](notes/70-default-minio-aursu19.md)): the
Operator's code is that of `.16`; the CRDs, the ClusterRole and the default KES
image do not change.

- the sidecar image moves to the `.17` tag, patched into the running pods one pod
  at a time: no MinIO server restarts;
- a tenant without `spec.image` moves to `.17`'s default MinIO image, aursu.19:
  pulled first, checked, then patched into every pod at once, only the `minio`
  containers restarting. Set `spec.image` first if it should not, and read "MinIO
  aursu.19" below first.

From `.15` or earlier straight to `.17`: what the steps above say up to `.16`,
with aursu.19 as the default MinIO image where they say aursu.18 or earlier.

From `.17` to `.18` ([notes 72](notes/72-sftp-needs-tls.md),
[73](notes/73-remove-statefulset-restart-mode.md)): the CRDs, the ClusterRole and
the default MinIO and KES images do not change.

- the sidecar image moves to the `.18` tag, patched into the running pods one pod
  at a time: no MinIO server restarts;
- a Tenant with `spec.features.enableSFTP: true` and no TLS (`requestAutoCert:
  false` and no `externalCertSecret`) is refused: the Operator writes `features.enableSFTP
  needs TLS: …` into `status.currentState` and creates or changes none of its
  StatefulSets. Such a Tenant did not run before either: its MinIO exited at start
  on the missing SFTP host key, which is the TLS private key. The exception is a
  Tenant that mounts the host key itself at `/tmp/certs` through
  `additionalVolumes`: it ran, `.18` and `.19` refuse it, and from `.20` it is
  accepted again (note 80). Turn on TLS or turn off SFTP. To list these Tenants
  before the upgrade:

  ```sh
  kubectl get tenants -A -o json | jq -r '.items[]
    | select(.spec.features.enableSFTP == true
        and .spec.requestAutoCert == false
        and ((.spec.externalCertSecret // []) | length) == 0)
    | "\(.metadata.namespace)/\(.metadata.name)"'
  ```

- a Tenant with `v1.min.io/restarts: statefulset` loses that mode (see 2.3): the
  Operator emits a Warning event `RestartsAnnotationIgnored` (once after each
  start of the Operator), sets its pool StatefulSets to `updateStrategy: OnDelete`
  without restarting a pod, and from then on restarts the pods itself, as for every
  other Tenant. Remove the annotation.
  To list these Tenants:

  ```sh
  kubectl get tenants -A -o json | jq -r '.items[]
    | select(.metadata.annotations["v1.min.io/restarts"] == "statefulset")
    | "\(.metadata.namespace)/\(.metadata.name)"'
  ```

  What happens to such a Tenant, step by step ([note 81](notes/81-upgrade-from-statefulset-mode.md)):
  - a rolling update the older Operator started is finished first, by the
    StatefulSet controller, while the StatefulSets are still on `RollingUpdate`;
    the new Operator waits for it and for the Tenant's health to be green. On a
    test cluster (kind, 8 servers, a roll caught on 2 of them) that took 67 s;
  - the Operator then writes each pool StatefulSet once: the new template and
    `OnDelete` together;
  - the sidecar of the new release is patched into the pods one at a time (the
    `sidecar` container restarts, MinIO keeps running), as for every Tenant on an
    Operator upgrade. No pod is deleted and no MinIO server restarts.

  A decommission the older Operator started and did not finish can leave a pool's
  StatefulSet that is neither in `spec.pools` nor in `status.pools`: the older
  Operator removed the pool from the status before it deleted the StatefulSet.
  No release picks such a StatefulSet up. Before the upgrade, compare the two
  lists for each of these Tenants; a StatefulSet without a pool is one the older
  Operator meant to delete, and it can be deleted by hand (its volume claims
  stay):

  ```sh
  kubectl -n <namespace> get statefulsets -l v1.min.io/tenant=<tenant> -o name
  kubectl -n <namespace> get tenant <tenant> -o jsonpath='{range .spec.pools[*]}{.name}{"\n"}{end}'
  ```

From `.16` or earlier straight to `.18`: what the steps above say up to `.17`.

From `.18` to `.19` ([notes 74](notes/74-chart-and-comment-cleanup.md),
[75](notes/75-default-kes-aursu2.md)): the CRDs, the ClusterRole and the default
MinIO image do not change.

- the sidecar image moves to the `.19` tag, patched into the running pods one pod
  at a time: no MinIO server restarts;
- a tenant with `spec.kes` and without `spec.kes.image` moves to the new default
  KES image, `ghcr.io/aursu/kes:2025-03-12T09-35-18Z.aursu.2`. The KES
  StatefulSet replaces its pods one at a time, the highest ordinal first, each
  once the one before is ready; the MinIO servers do not restart, and SSE-KMS
  keeps working through the KES pods that run. Set `spec.kes.image` first to
  choose the moment. With `spec.kes.replicas: 1` no KES pod runs while that one
  is replaced;
- **check the tenant's own KES configuration first** (the Secret that
  `spec.kes.kesSecret` names, key `server-config.yaml`). KES aursu.2 does not
  start with `tls.proxy.identities` that lists an identity, with
  `keystore.kes`, or with a policy rule that has a `*` before its end (read
  "KES aursu.2" below). With one of them the first replaced KES pod fails with
  the error (`kesconf: …`) and restarts with a back-off, the rolling update waits
  for it, and the other KES pods keep running the old image and serving. Remove
  or rewrite the entry in the Secret: at its next restart the pod reads the
  Secret again, starts, and the update goes on. On a test cluster (kind, a
  tenant of 4 servers and 2 KES pods, Vault): the pod started 41 s after the
  Secret was fixed and the second pod was replaced 3 s later; the MinIO pods kept
  their UIDs and restart counts throughout;
- the tenant chart renders `spec.sideCars` once: with a non-empty
  `tenant.sideCars`, `.18` rendered the key twice with the same value. The
  rendered Tenant does not change. The Kustomize install no longer sets
  `MINIO_CONSOLE_TLS_ENABLE` on the Operator, which no code read.

From `.17` or earlier straight to `.19`: what the steps above say up to `.18`.

From `.19` to `.20` ([notes 76](notes/76-crd-doc-quote.md)–[85](notes/85-default-minio-aursu20.md)):
the ClusterRole and the default KES image do not change.

- the sidecar image moves to the `.20` tag, patched into the running pods one pod
  at a time: no MinIO server restarts;
- a tenant without `spec.image` moves to `.20`'s default MinIO image, aursu.20:
  pulled first, checked, then patched into every pod at once, only the `minio`
  containers restarting. Set `spec.image` first if it should not, and read "MinIO
  aursu.20" below first. With notification targets, each server answers 503 to
  object requests until it has loaded its bucket rules;
- **the Tenant CRD changes**: it now lists the Pod fields of `k8s.io/api` v0.35
  that it lacked (env `fileKeyRef`, the projected volume source `podCertificate`, the
  container's `stopSignal` and `restartPolicyRules`). Up to `.19` the API server
  dropped them from a Tenant without an error. The chart applies the CRD with
  `operator.installCRDs: true`, as the Kustomize install does. A Tenant whose
  manifest sets one of these fields keeps it once it is applied again after the
  upgrade (Argo CD does so at its next sync): its pod template changes, and the
  pods are replaced one pod at a time ([note 82](notes/82-crd-manifests.md));
- a Tenant with `spec.pools: []`, or with KES and a client certificate of type
  `""` or `cert-manager.io/v1`, no longer puts the Operator into
  `CrashLoopBackOff`: the first is refused, the second gets the right keys of
  its Secret, and a panic in one sync is logged and retried instead of ending
  the process ([note 77](notes/77-tenant-panics.md));
- a second Tenant in a namespace is refused in its own status and no longer
  stops the syncs of the first one ([note 79](notes/79-second-tenant-in-namespace.md));
- a `status.waitingOnReady` left by an Operator up to `.17` is cleared and no
  longer turns off the certificate checks of every Tenant ([note
  78](notes/78-waiting-on-ready.md));
- a Tenant with SFTP and no TLS that mounts the host key at `/tmp/certs` through
  `additionalVolumes`, refused by `.18` and `.19`, is accepted again ([note
  80](notes/80-sftp-host-key-volume.md)).

From `.18` or earlier straight to `.20`: what the steps above say up to `.19`,
with aursu.20 as the default MinIO image where they say aursu.19 or earlier.

From `.20` to `.21` ([notes 86](notes/86-remove-hosts-template.md),
[87](notes/87-sidecar-sigterm-exit.md)): the ClusterRole, the CRDs and the default
MinIO and KES images do not change.

- the sidecar image moves to the `.21` tag, patched into the running pods one pod
  at a time: no MinIO server restarts;
- the new sidecar stops its servers on SIGTERM (at most 5 seconds) and exits 0:
  a deleted MinIO pod no longer ends in phase `Failed`. A sidecar server that
  stops on its own now makes the sidecar exit non-zero with that server's error,
  where `.20` panicked ([note 87](notes/87-sidecar-sigterm-exit.md));
- the Operator's `--hosts-template` flag is removed. No release could run with
  it: the Operator exited 1 with `flag provided but not defined`. A deployment
  that passes it cannot have been running ([note 86](notes/86-remove-hosts-template.md)).

From `.21` to `.22` ([note 88](notes/88-default-minio-aursu21.md)): the ClusterRole,
the CRDs and the default KES image do not change.

- the sidecar image moves to the `.22` tag, patched into the running pods one pod
  at a time: no MinIO server restarts;
- a tenant without `spec.image` moves to `.22`'s default MinIO image, aursu.21:
  pulled first, checked, then patched into every pod at once, only the `minio`
  containers restarting. Set `spec.image` first if it should not, and read "MinIO
  aursu.21" below first: `api odirect=off` now turns O_DIRECT off, a force or
  bucket delete without write quorum answers 503, and Console sessions signed in
  before the upgrade end when their credentials expire.

From `.20` or earlier straight to `.22`: what the steps above say up to `.21`,
with aursu.21 as the default MinIO image where they say aursu.20 or earlier.

From `.19` or earlier straight to `.21`: what the steps above say up to `.20`.

## MinIO aursu.14

`.9`'s default MinIO image, `RELEASE.2026-12-11T23-52-10Z.aursu.14`, is a security
release. It closes holes that are open in upstream MinIO and in aursu.13 and
earlier: request values that policy conditions compare, copies out of
`.minio.sys`, unauthenticated site replication test endpoints, S3, OpenID and
access key permission checks, and six vulnerabilities of the Go standard library
([release notes](https://github.com/aursu/minio/blob/master/fork/releases/aursu.14.md)).
Every tenant should run it. A tenant without `spec.image` moves to it with the
Operator upgrade; a tenant with `spec.image` moves only when you set it, on `.8`
as well.

Several requests that aursu.13 allowed are refused now, on purpose. What the
clients see is in the release notes, "Changes you may notice". What concerns the
tenant's configuration, and so this Operator:

- **OpenID behind another host name.** aursu.14 checks a token's `iss` against the
  provider's issuer. Where they differ (Keycloak reached through an internal
  Service name while users sign in through the public host; Entra ID v1.0 tokens
  with a v2.0 document), sign-ins through that provider are refused with 400 until
  `MINIO_IDENTITY_OPENID_ISSUER` (`MINIO_IDENTITY_OPENID_ISSUER_<NAME>` for a named
  provider) lists the issuer the tokens carry ([Token
  issuer](https://github.com/aursu/minio/blob/master/docs/sts/web-identity.md#token-issuer-issuer)).
  Set it in the same edit as the image, in `spec.env` or the configuration Secret:
  `.9` checks both with the new binary before any server restarts. For a tenant
  without `spec.image`, that means: set `spec.image` to the image it runs before
  the Operator upgrade, then, on `.9`, change the image and add the variable in one
  edit. Do not add the variable while the tenant runs aursu.13 or earlier: those
  releases do not know it and ignore the tenant's whole OpenID configuration, so
  OpenID sign-ins stop. With aursu.13, `.9` refuses such a change
  (`RestartConfigurationInvalid`); an older image has no check, and `.8` has none
  either: the change is applied.
- **Rolling back to aursu.13 or earlier.** Remove the variable in the same edit
  as the image. Left in place, it stops a rollback to aursu.13: `.9` restarts
  nothing, the check of the old binary reports `identity_openid: … (ignored)`. A
  rollback to an older image is not checked and stops OpenID sign-ins. An
  `issuer` set with `mc admin config set` is stored on the drives, which the
  check does not read ([note 54](notes/54-config-check-pod.md)): clear it with `issuer=` on every
  provider while aursu.14 still runs, or after the rollback every OpenID sign-in is
  answered with `503 STSIAMNotInitialized`. Under this Operator, prefer the
  variable.
- **Keycloak purge.** With `vendor=keycloak`, check
  `MINIO_IDENTITY_OPENID_KEYCLOAK_ADMIN_URL` (`/admin/` from Keycloak 17 on, not
  `/auth/admin/`) and `MINIO_IDENTITY_OPENID_KEYCLOAK_REALM`. Before aursu.14 a wrong
  one made every hourly purge remove the access keys of every OpenID user, without
  a log line; now it logs an error and removes nobody.
- **Site replication: every site in one window.** Tenants without `spec.image`
  move with their cluster's Operator upgrade, so upgrade the Operators of all
  sites in one window, or set `spec.image` and move the tenants of all sites
  together. While the sites run different releases, an access key update without a
  policy still removes the key's session policy on the older sites; avoid it, and
  check the keys with a session policy on every site afterwards (`mc admin
  accesskey info`).
- **Access keys.** A key whose session policy an earlier release removed (an
  edit, disable or enable without `--policy`) keeps its user's full rights:
  aursu.14 restores nothing. Check restricted keys that were changed before. Users
  who manage other users' keys need `admin:AttachUserOrGroupPolicy` as well ([whose
  access keys a caller may
  manage](https://github.com/aursu/minio/blob/master/docs/multi-user/admin/README.md#service-account-management-permissions)).

## MinIO aursu.15

`.10`'s default MinIO image, `RELEASE.2026-12-12T17-34-29Z.aursu.15`, is aursu.14
with more security fixes: policy wildcards matched in bounded time (a bucket policy
with many `*` cost seconds of CPU per anonymous request), and no credentials or
configuration values in `mc admin trace`, the server info of `mc admin info`,
`mc batch describe` or the index of an encrypted zip archive ([release
notes](https://github.com/aursu/minio/blob/master/fork/releases/aursu.15.md)).
Every tenant should run it. A tenant that moves to it from aursu.13 or earlier
needs everything "MinIO aursu.14" above says.

What concerns the tenant's configuration, and so this Operator:

- **The configuration check refuses more.** aursu.15's `--check-config` also
  refuses four kinds of configuration that aursu.14 called valid and a start
  refuses: a parity that does not fit every pool, port 0 or a mismatch of
  `https://` endpoints and certificates in a multi-server layout, KES and MinIO
  KMS settings that cannot be loaded, and `--ftp` or `--sftp` options a start
  refuses. With aursu.15 such a change restarts nothing (`Failed`,
  `RestartConfigurationInvalid`); with aursu.14 it was applied, and the servers
  did not start ([install.md](install.md), "The configuration check").
- **The check reads files.** It reads the files a start reads: the SFTP host key,
  the FTP certificate and key, the KES client certificate, key and CA. The check
  pod mounts what the pool's pod template mounts, except the drives, which are
  empty directories in it. A key or certificate kept on a drive is missing there,
  and a valid configuration is refused: keep it in a Secret, as `spec.kes`,
  `spec.features.enableSFTP` and the tenant's certificates do.
- **Rolling back to aursu.14** needs no step: aursu.15 changes no configuration,
  IAM or on-disk format.

## MinIO aursu.16

`.11`'s default MinIO image, `RELEASE.2026-12-14T23-54-00Z.aursu.16`, is aursu.15
with security fixes and fixes for data that was lost or returned wrong: the
internode token no longer written to audit records, force-delete checked against
the user's delete rights, an overwrite kept in the pool that holds the key, key
rotation that changes only the key, lifecycle and batch expiry that no longer
delete nested keys or a version written meanwhile, decommission and rebalance
that no longer lose versions, and `partNumber` reads that return the part asked for
([release
notes](https://github.com/aursu/minio/blob/master/fork/releases/aursu.16.md)).
Every tenant should run it. A tenant that moves to it from aursu.14 or earlier
needs what "MinIO aursu.15" and "MinIO aursu.14" above say.

What concerns the tenant's configuration, and so this Operator:

- **Root credentials after audit logging.** Audit records written by earlier
  releases may hold the internode token, signed with the root secret and accepted
  by every server's storage API. If the tenant sent audit logs (`audit_webhook`,
  `audit_kafka`) somewhere with wider access than its administrators, change
  `MINIO_ROOT_PASSWORD` in the configuration Secret after the move (on
  confirmation, [install.md](install.md), "Changing the configuration"), and delete
  or restrict the old records. Only a new root secret makes the token invalid.
- **Custom policies.** `mc rm --force --purge` now needs `s3:ForceDeleteObject`
  on the key and the keys under it. `readwrite`, `consoleAdmin` and root have it;
  a policy that lists its actions must add it.
- **Several pools.** An overwrite of an existing key stays in the pool that holds
  the key and fails with 507 when that pool is full, even if another pool has
  room. Watch the usage of each pool, and add a pool before one fills.
- **Draining a pool.** Every server must run aursu.16 before `mc admin
  decommission start` or a rebalance: the Operator patches the image into every pod
  at once, so wait until the tenant's pods all run it. After the decommission
  completes and the pool leaves `spec.pools`, the servers must restart without it
  before its servers go away; until then lifecycle "expire all versions" and batch
  expiry fail. With Operator-driven restarts (the default) the Operator deletes the
  pool's StatefulSet only once every remaining server runs without it ([note
  30](notes/30-review-02-fixes.md)). Up to `v7.1.1-aursu.17`, with
  `v1.min.io/restarts: statefulset`, it asked the servers to restart and deleted
  the StatefulSet at once: there, check that the remaining servers restarted before
  you rely on expiry.
- **The release image's credentials** change does not concern a tenant: the
  Operator refuses a tenant without a root user and password and gives them to
  the servers through `config.env`. A missing `/run/secrets/access_key` in the pod
  is not an error then.

## MinIO aursu.17

`.14`'s default MinIO image, `RELEASE.2026-12-17T22-36-52Z.aursu.17`, is aursu.16
with one security fix (CVE-2026-97731, CVE-2026-122267). The holder of a
presigned upload URL, or of a request signed in its `Authorization` header and
captured once, could add an `x-amz-copy-source` header that the signature did not
cover and have the server copy any object the signer can read into the upload key
([release
notes](https://github.com/aursu/minio/blob/master/fork/releases/aursu.17.md)).
Every tenant should run it, above all one that hands out presigned upload URLs. A
tenant that moves to it from aursu.15 or earlier needs what "MinIO aursu.16" and
the sections above it say.

What concerns the tenant and what stands in front of it:

- **Headers a proxy adds.** A request whose Signature V4 does not cover one of its
  `x-amz-*` headers is now refused with 400 `AccessDenied` ("There were headers
  present in the request which were not signed"): presigned URLs, header
  signatures and streaming uploads alike. `x-amz-content-sha256` is exempt.
  minio-go (`mc`, the console, this Operator) and botocore (boto3, aws-cli) sign
  every `x-amz-*` header they send. An ingress, proxy or CDN that adds an
  `x-amz-*` header after the client signed the request (CloudFront adds
  `X-Amz-Cf-Id`) makes every such request fail: remove the header there, before
  it reaches the tenant's Service.
- **Objects copied through the hole stay where they were copied.** If presigned
  upload URLs went to people who should not read other objects, look in the
  access or audit logs for `PUT` requests that carry `x-amz-copy-source` and were
  authorized by a presigned URL (`X-Amz-Signature` in the query) or by a
  signature whose `SignedHeaders` does not name `x-amz-copy-source`.
- **The Operator** talks to the tenant through minio-go and madmin-go, which sign
  every `x-amz-*` header; the Kind suite runs on aursu.17. Nothing to change in
  the Tenant.
- **The bundled `mc`** is aursu.9: `mc admin user svcacct add --policy` accepts a
  policy that names `s3:ForceDeleteObject`, the permission aursu.16 added.

## MinIO aursu.18

`.15`'s default MinIO image, `RELEASE.2026-12-18T14-49-06Z.aursu.18`, is aursu.17
with security fixes (CVE-2026-55801, CVE-2026-113466, CVE-2026-150417, and fixes
without a CVE record). Any user could act as root through a presigned Signature V2
URL. A fan-out upload wrote past a `Deny` on `s3:PutObject`. Console session
cookies and SSO state could be forged. Server self-update could install a binary
not meant for it. A token signed with the root secret opened internode RPC. Object
Lock could be bypassed. Request parts that a signature does not cover changed
what a request does ([release
notes](https://github.com/aursu/minio/blob/master/fork/releases/aursu.18.md)).
Every tenant should run it. A tenant that moves to it from aursu.16 or earlier
needs what "MinIO aursu.17" and the sections above it say.

What concerns the tenant, its clients and this Operator:

- **Console users sign in again.** Sessions and pending SSO logins issued before
  the move are refused. The Operator patches the image into every pod at once, so
  old and new servers overlap only while they restart: sign in once every pod runs
  aursu.18. Changing `MINIO_ROOT_PASSWORD` now also ends every Console session.
- **The Prometheus scrape configuration.** With `spec.prometheusOperator: true`
  the Operator writes a bearer token for the tenant into the Secret
  `minio-prom-additional-scrape-config` in the Prometheus namespace. The token is
  signed with the root secret and names the root access key. On aursu.17 and
  earlier it also opened internode RPC, which reads and writes any drive and takes
  any lock; aursu.18 accepts it for metrics only. If anyone besides the tenant's
  administrators could read that Secret or the Prometheus configuration it is
  loaded into, change `MINIO_ROOT_PASSWORD` in the configuration Secret after the
  move (on confirmation, [install.md](install.md), "Changing the
  configuration"). The Operator then writes a token signed with the new secret. The
  same holds for a token that `mc admin prometheus generate` wrote for a root
  alias.
- **Headers a proxy adds.** As for `x-amz-*` since aursu.17, a V4 request with an
  `x-minio-*` header its signature does not list is refused with 400
  `AccessDenied`. In a signed request, an `x-amz-*` or `x-minio-*` header sent
  twice is refused as well, except user metadata (`x-amz-meta-*`,
  `x-minio-meta-*`). An ingress, proxy or CDN that adds or repeats such a header
  after the client signed makes every such request fail: fix it there.
- **Clients and policies.** Refused now: presigned Signature V2 URLs with
  parameters V2 does not sign, POST uploads that name SSE-C together with SSE-S3
  or SSE-KMS, a fan-out upload whose policy grants `s3:PutObjectFanOut` without
  `s3:PutObject` on each entry's key, a rewrite of a locked folder marker (a key
  ending in `/`) other than an empty marker with an equal or longer retention, and
  a write that names a `versionId` under GOVERNANCE retention without
  `x-amz-bypass-governance-retention: true` and `s3:BypassGovernanceRetention`. The
  release notes, "Changes you may notice", have the details.
- **Updates go through the image.** An aursu.17 server cannot reach aursu.18 by
  `mc admin update`: aursu.18 refuses its verify and commit. Under this Operator
  change `spec.image`, or let a tenant without it take the default. A mirror for
  `mc admin update` must now be listed in `MINIO_UPDATE_MIRROR_URLS` as HTTPS
  prefixes.
- **What earlier releases let through stays.** Objects read through a forged V2
  URL, written past a `Deny` by a fan-out, or replaced under a lock are not
  undone. The release notes, "Upgrade notes", say what to look for in the access
  and audit logs.
- **The Operator** talks to the tenant through minio-go and madmin-go with
  Signature V4: it sets no `x-minio-*` header of its own and uses no Signature V2.
  The Kind suite runs on aursu.18, and its hotfix update moves a tenant from
  aursu.17 to aursu.18. Nothing to change in the Tenant.
- **The bundled `mc`** is unchanged: aursu.9.

## MinIO aursu.19

`.17`'s default MinIO image, `RELEASE.2026-12-20T17-23-16Z.aursu.19`, is aursu.18
with security fixes. A `Deny` on a policy condition was bypassed by another
spelling of the same value: an Object Lock mode, a legal hold, a version ID, an
encryption name. A write marked as a replica replaced, unlocked or deleted a
locked version. Replicated lock and tag changes stored SSE-KMS data in plain
text on the target. A revoked STS session kept working on the other nodes. Every
OpenID session of a user took the policy of the user's latest login. A version
could be dated in the future and hide every later write ([release
notes](https://github.com/aursu/minio/blob/master/fork/releases/aursu.19.md)).
Every tenant should run it. A tenant that moves to it from aursu.17 or earlier
needs what "MinIO aursu.18" and the sections above it say.

What concerns the tenant, its clients and this Operator:

- **OpenID sessions keep the policy they were issued with.** Once a server runs
  aursu.19, a live OpenID session is authorized by that policy. A session that
  had widened through a later login of the same user loses that. One that had
  narrowed gets back what it was issued with, until it expires. A policy changed
  in the identity provider reaches a running session only when it is renewed.
  Access keys created by a session still follow the user's latest login.
- **Replication between clusters.**
  - Upgrade the target tenants as well.
  - Their clocks must be within 15 minutes of the sources'.
  - A replication user needs `s3:ReplicateObject`, and `s3:ReplicateDelete`
    and `s3:ReplicateTags` for deletes and tags.
  - Requests that carry the replication source headers (`x-minio-source-*`)
    without such a right are refused with 403.
  - A version dated in the future no longer replicates to an upgraded target:
    on the source its status stays FAILED until it is deleted by version ID.
- **Policy conditions see the value the request acts on.** This includes:
  - the lock mode and legal hold in upper case;
  - the canonical version ID, also for each DeleteObjects entry;
  - `AES256` for SSE-S3;
  - the KMS key as both its ID and its ARN;
  - `s3:x-amz-content-sha256` for every Signature V4 request but POST uploads.

  A `ForAllValues` condition that names the KMS key only by ID or only by ARN
  no longer holds. An OpenID `username` claim no longer replaces
  `aws:username`: use `jwt:preferred_username` or another `jwt:*` key.
- **Replica writes and Object Lock.**
  - A replica write to a version under unexpired COMPLIANCE retention or a
    legal hold is refused with 400 `InvalidRequest`, unless it copies the
    version onto itself.
  - That copy changes the metadata only, and it is refused with an SSE-C key.
  - SSE-KMS data that replication stored in plain text on a target running
    aursu.18 or earlier stays so until the version is replicated again in
    full.
- **Revoking sessions.**
  - Revoking STS sessions (`mc admin accesskey sts-revoke`, and
    `mc idp ldap accesskey sts-revoke` for AD/LDAP users) now reaches every
    server of the tenant.
  - It reads the sessions on disk, so it also revokes sessions the receiving
    server had not used since it started. When IAM storage cannot be read, it
    fails instead of answering 204.
  - A user who may revoke only their own sessions gets 403 for any other user.
  - An access key expiry outside 15 minutes to 365 days is refused with 400,
    not 500.
- **Signature V2 in the `Authorization` header.** It is refused for the same
  request parts as presigned V2 since aursu.18:
  - client `x-minio-*` headers;
  - the subresources V2 does not sign;
  - `x-amz-*`, `x-minio-*` and `Content-Type` query parameters.

  `mc --api S3v2` fails for `mc retention` and `mc legalhold`. Use Signature V4.
- **What earlier releases let through stays.** None of the following is
  undone:
  - locks set past a `Deny`;
  - versions dated in the future;
  - versions replaced or deleted through replica writes;
  - sessions widened by another login.

  The release notes, "Upgrade notes", say how to find versions dated in the
  future.
- **The Operator** is not affected:
  - It talks to the tenant through minio-go and madmin-go with Signature V4.
  - It sends no replication headers and does not revoke sessions.
  - Its STS endpoint issues sessions with `AssumeRole` under the tenant's
    credentials. Those sessions carry their session policy, not an OpenID
    policy claim, so the change of aursu/minio #267 does not apply
    to them (`IsAllowedSTS` in its `cmd/iam.go`).

  The Kind suite runs on aursu.19, and its hotfix update moves a tenant from
  aursu.18 to aursu.19. Nothing to change in the Tenant.
- **The bundled `mc`** is unchanged: aursu.9.

## KES aursu.2

`.19`'s default KES image, `ghcr.io/aursu/kes:2025-03-12T09-35-18Z.aursu.2`, is
upstream's last KES release with the KES fork's fixes ([release
notes](https://github.com/aursu/minio-kes/releases/tag/2025-03-12T09-35-18Z.aursu.2)).
A tenant with `spec.kes` and without `spec.kes.image` moves to it with the
Operator upgrade; a tenant with `spec.kes.image` moves only when you set it.

What concerns the tenant's KES configuration (`spec.kes.kesSecret`):

- **Configurations that no longer start.** KES aursu.2 refuses:
  - a policy rule with a `*` before its end, e.g. `/v1/key/*/my-key`: such a
    rule matched nothing, so a `deny` written that way denied nothing;
  - `tls.proxy.identities` that lists an identity: the section has had no
    effect since upstream's 2023 releases. `tls.proxy` with `identities: []`,
    as in this repository's examples, still loads;
  - `keystore.kes`.
- **`keys:` creates the keys** it lists when KES starts and when its
  configuration is reloaded. With several KES pods on one key store, each
  creates a missing key with its own value, and on some key stores (Vault K/V
  version 1) the last write wins: create a new key once (`kes key create`), or
  let MinIO create it (`spec.kes.keyName`), before listing it there.
- **`cache.expiry`.** Without `unused`, unused keys are now evicted after 30
  seconds, and `any` keeps its value (5 minutes when not set).
- **The log API.** An identity whose policy allows `/v1/log/audit` or
  `/v1/log/error` now receives the events, at the levels of `log.audit` and
  `log.error`.

MinIO talks to KES as before: the generate and decrypt APIs and the key status
do not change. The Kind KES test runs aursu.2.

## MinIO aursu.20

`.20`'s default MinIO image, `RELEASE.2026-12-24T09-32-06Z.aursu.20`, is aursu.19
with security fixes. One streaming PUT could exhaust a node's memory, and so
could an anonymous DeleteObjects. A captured request could be replayed with
another body. Batch expire deleted versions under Object Lock. The certificate
sign-in mapped a certificate the client did not own. A restricted credential
could lift its restriction through access keys. A PUT or DELETE of a bucket
sub-resource could create or delete the bucket ([release
notes](https://github.com/aursu/minio/blob/master/fork/releases/aursu.20.md)).
Every tenant should run it. A tenant that moves to it from aursu.18 or earlier
needs what "MinIO aursu.19" and the sections above it say.

What concerns the tenant, its clients and this Operator:

- **Requests now refused.**
  - A request body over its handler's limit gets 400 `EntityTooLarge` instead
    of being cut: 4 MiB or the parser's own limit, about 20 MiB for
    CompleteMultipartUpload, 6.4 MB for DeleteObjects.
  - An anonymous GET or HEAD with a `response-*` parameter gets 400. Signed and
    presigned V4 requests keep the overrides.
  - A key holding `__XLDIR__` gets 400 in every S3 call. An object stored
    earlier with it in its name is still listed but can no longer be read,
    overwritten or deleted through S3.
  - A POST form with `x-amz-object-lock-*` fields gets 400. A POST never
    applied them: set retention and legal hold with `PutObjectRetention` and
    `PutObjectLegalHold`.
  - A PUT or DELETE of a bucket sub-resource the server does not implement
    gets 501 `NotImplemented`; it no longer creates or deletes the bucket.
- **Restricted credentials.** An access key with its own policy, or an STS
  session with a session policy, gets 403 for creating an access key or
  changing another one, or its own policy, status or expiry. The sessions of
  this Operator's STS endpoint carry a session policy (`AssumeRole` under the
  tenant's credentials), so a workload that holds one creates no access keys.
  Access keys created, or policies replaced, earlier through this path stay:
  review them with `mc admin user svcacct ls` and `mc admin user svcacct info`.
- **Rolling restarts with notification targets.** Until a restarted server has
  loaded every bucket's notification rules, it answers 503
  `XMinioServerNotInitialized` to object reads and writes, bucket creation and
  deletion and the notification calls; listings and `HeadBucket` are served.
  The pod is Ready during this scan (the readiness probe asks
  `/minio/health/live`), and the Operator moves to the next pod once every pod
  is Ready and every server sees every drive, without waiting for the scan. A
  rolling restart of a tenant with targets therefore shows a short 503 window
  on each pod, and two pods can be in it at once. S3 SDKs retry 503. A server
  without targets is not held.
- **Policies.** An internal user's IAM groups are now its `aws:groups`: a policy
  that names groups in conditions starts to apply to the users of `spec.users`
  and to other internal users. `admin:ForceUnlock` and `admin:InspectData` can
  be named in a policy.
- **Signature V2** can be switched off with `api signature_v2=off`; a later
  release makes `off` the default. If the tenant's clients do not use V2, set
  it now.
- **The console.** An OpenID session lives while the provider renews it, at
  most `MINIO_BROWSER_SESSION_DURATION` from sign-in (12 hours when it is not
  set). An SSO sign-in begun before the upgrade starts again.
- **What earlier releases let through stays.** Versions deleted by batch
  expire, empty buckets deleted by a sub-resource request and data written past
  a policy are not restored.
- **The Operator** is not affected:
  - It signs with Signature V4, and its requests to the tenant are far below the
    body limits.
  - It creates users and sets policies with the tenant's root credentials, not
    with a restricted credential.
  - It creates the buckets of `spec.buckets` with minio-go, which retries a 503
    up to ten times; a bucket still not created is tried again on the next
    sync.

  The Kind suite runs on aursu.20, and its hotfix update moves a tenant from
  aursu.19 to aursu.20. Nothing to change in the Tenant.
- **The bundled `mc`** moves from aursu.9 to aursu.11: `--expiry-duration` takes
  days, and `mc idp ldap accesskey sts-revoke` takes a login name.

## MinIO aursu.21

`.22`'s default MinIO image, `RELEASE.2026-12-27T10-15-53Z.aursu.21`, is aursu.20
with data, availability and security fixes. Uploads through FTP and SFTP to a
replicated bucket never reached the target. A node that got a new pool with more
drives than its older pools together lost every bucket made before the expansion.
A tier on the deployment itself stopped every upload until a restart. One full
drive refused every write to its set. A force delete without write quorum
answered success. Anonymous requests naming buckets that do not exist could fill a
node's memory ([release
notes](https://github.com/aursu/minio/blob/master/fork/releases/aursu.21.md)).
Every tenant should run it. A tenant that moves to it from aursu.19 or earlier
needs what "MinIO aursu.20" and the sections above it say.

What concerns the tenant, its clients and this Operator:

- **O_DIRECT.** `api odirect=off`, or `MINIO_API_ODIRECT=off` (also `false`,
  `0`, `disabled`) in `spec.env` or the configuration Secret, now turns O_DIRECT
  off; before, the setting was ignored. Check that this is what the tenant wants.
  Any other value keeps O_DIRECT on.
- **Answers that change.**
  - A force delete (`mc rm --force`) without write quorum in a set answers 503
    `SlowDownWrite` instead of 204. The sets that had quorum have deleted their
    part: repeat the delete when the drives are back.
  - A bucket delete on a node whose drives of one pool miss that pool's write
    quorum answers 503 `SlowDownWrite`; before, it answered 204 and left the
    bucket on the drives that could not write.
  - A DeleteObjects whose authentication fails, or an anonymous one on a bucket
    that allows no anonymous delete, gets one 403 before its body is read,
    instead of a 200 that lists every entry as `AccessDenied`.
  - A MinIO or S3 tier that is the tenant itself is refused with 400
    `XMinioAdminTierBackendIsSelf`. Adding a MinIO or S3 tier writes and removes
    one more probe object.
- **Full drives.** A write to a set with full drives succeeds while the write
  quorum holds; each full drive raises the object's parity by one, and heal
  writes its part when it has room again.
- **What earlier releases left behind.** Objects that failed to replicate (FTP and
  SFTP uploads, multipart uploads with a `FULL_OBJECT` CRC32 or CRC32C checksum,
  multipart objects written with a checksum before 2023-04) are sent again by the
  scanner within one cycle; `mc replicate resync start` sends a bucket at once.
  Buckets hidden after a pool expansion come back at the first start of aursu.21,
  whose heal creates them on the newer pool.
- **FTP with LDAP.** A session keeps its STS credentials; each command starts with
  at least half their lifetime left, 30 minutes by default. A single transfer
  longer than that can outlive them.
- **Settings without effect** are named in a warning after the start banner:
  `MINIO_REGION_NAME` (use `MINIO_SITE_REGION`), `MINIO_COMPRESS_EXTENSIONS` (use
  `MINIO_COMPRESSION_EXTENSIONS`), `MINIO_SCANNER_DELAY`, `MINIO_CRAWLER_DELAY`,
  `MINIO_SCANNER_MAX_WAIT`, `MINIO_CRAWLER_MAX_WAIT`, `MINIO_SCANNER_CYCLE` and
  the stored `scanner delay`, `max_wait` and `cycle` (use `scanner speed`).
  Replace those in `spec.env` and the configuration Secret.
- **The console.** A session signed in before the upgrade is not renewed and ends
  when its credentials expire; signing in again gives a renewable session. A
  provider that sends no `id_token` on refresh gets sessions that are not renewed.
- **Signature V2.** aursu.22 makes `api signature_v2=off` the default. If the
  tenant's clients still need V2, set `api signature_v2=on` before that upgrade;
  if they do not, set `off` now.
- **The Operator** is not affected: it deletes no objects or buckets in a tenant,
  adds no tiers and sets none of the settings above, and it signs with Signature
  V4. The Kind suite runs on aursu.21, and its hotfix update moves a tenant from
  aursu.20 to aursu.21. Nothing to change in the Tenant.
- **The bundled `mc`** is unchanged, aursu.11.
