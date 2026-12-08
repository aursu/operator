# 27 - the servers run the rendered configuration; Secret changes on confirmation

Date: 2026-12-08. Part 3 of the delivery of [note 22](22-operator-driven-restarts.md)
(issue #31), second half (PR C2). It puts the building blocks of
[note 26](26-rendered-configuration-building-blocks.md) to work. Parts 2
([note 25](25-operator-restarts-by-class.md)) and 3 go into one release.

## What

- **The sync renders the configuration** (`syncConfiguration`,
  `pkg/controller/configuration.go`) after the Tenant is validated and
  before the pools:
  1. reads the sources from the tenant's Secrets as they are, and the
     sources of the applied configuration from its rendered Secret
     (`status.configuration.applied`);
  2. `Decide`, with the hash in `v1.min.io/apply-configuration`;
  3. creates the immutable Secret `<tenant>-config-<hash>`, owned by the
     Tenant (an existing one is the same content: the name is its hash);
  4. writes `status.configuration`: `applied`; `pending` and
     `pendingSince` while a change of a Secret waits; `message` when the
     Secrets give no configuration.

  Events: `ConfigurationRendered` (another configuration goes into the
  templates), `ConfigurationPending` (once per pending hash, with the
  annotation to set), `ConfigurationInvalid`, `ConfigurationLost` (the
  applied Secret is gone: rendered again from the Secrets as they are).
  When not even the applied configuration renders, the sync stops there
  and writes nothing; a change of the Tenant or of its Secrets syncs it
  again.
- **The pod template** (`statefulsets.NewPool`): the volume
  `configuration` projects only `config.env` of the rendered Secret, for
  every tenant (before: the whole configuration Secret, only when the
  tenant had one). `sources.json` stays out of the pod. `SkipEnvVars` is
  the configuration Secret's `config.env` as decided, not as it is now.
  So a configuration change is a change of the volume, class **Servers**
  (note 24): every server restarts at once.
- **The init container** (`validate`) copies `/tmp/minio-config/config.env`
  to `/tmp/minio/config.env`, in one step (note 08). It reads neither the
  Tenant nor any Secret. The **sidecar** no longer watches the Tenant and
  the Secrets and no longer rewrites `config.env`; `--config-name` is
  accepted and ignored. A pod that starts for any reason gets the
  configuration of its revision.
- **Admin credentials** (`getTenantCredentials`): the rendered
  configuration most of the tenant's pods mount (the applied one on a
  tie), else the applied one, else the tenant's Secrets as before (pods of
  an earlier Operator). A rotation the servers have not loaded does not
  lock the Operator out.
- **Secret watch**: a metadata-only informer on all Secrets
  (`metadatainformer`). A change of a Secret a tenant renders from (its
  configuration Secret, or one `spec.env` refers to) syncs that tenant
  after 10 s. The Operator's own rendered Secrets are skipped; so is the
  initial list.
- **Garbage collection** (`gcRenderedConfigurations`), after the restart
  step of each sync: a rendered Secret of the tenant is deleted unless it
  is the applied one, a pod of the tenant mounts it, or a pool
  StatefulSet's template or update revision refers to it. The current
  revision counts only under `RollingUpdate`: under `OnDelete` the
  StatefulSet creates every pod from the update revision and never moves
  the current revision on, so counting it would keep the first Secret for
  good.

## Why

Alexander, 2026-12-07 (note 22): configuration becomes part of the
StatefulSet revision; a change of a referenced Secret is applied only on
confirmation. 2026-12-08: the rendered configuration keeps a snapshot of
its sources (note 26), and an Operator upgrade restarts every server of a
tenant once, at once, as a configuration change does (option 1 of two).

## Why not the obvious alternatives

- **Keep rendering in the init container and only hold the sidecar.** A
  pod re-created for any reason (node drain, eviction) would start with
  whatever the Secrets hold at that moment: an unconfirmed rotation on one
  server, the old one on the others. On r31 a pod deleted while a new root
  password was pending came back with the applied one.
- **Mount the whole rendered Secret.** `sources.json` holds the values the
  configuration was rendered from, including Secret keys the servers get
  anyway, and the configuration Secret verbatim. It has no use in the pod.
- **Credentials from the configuration in the templates (`applied`).**
  During a restart, and while pods of an older revision run, the servers
  have the credentials of the pods, not of the templates.
- **A watch of full Secrets.** It would cache every Secret of the cluster
  in the Operator. The metadata is enough: the sync reads the few Secrets
  a tenant renders from.
- **Old rendered Secrets left to the owner reference.** They would pile up
  until the Tenant is deleted: one per configuration change.
- **An Operator upgrade rolled one pod at a time** (option 2). It is safe
  only if the rendered file equals what the servers started with, which
  the Operator cannot check. After a rotation the servers have not loaded,
  the first pod would not join and the tenant would wait with one server
  down.

## Limits

- **`v1.min.io/restarts: statefulset`.** The rendered Secret is in the
  template there too, so a configuration change is a template change and
  the StatefulSet rolls it one pod at a time, with the window of
  [install.md](../install.md), "Servers that restart". Before, a
  configuration change reached `config.env` and waited for a restart.
  A change of a Secret still waits for confirmation.
- **The tenant's service account** still has the Role that let the init
  container and the sidecar read the Tenant and its Secrets. Narrowing it
  is a change of its own.
- **Events.** client-go's event spam filter (a burst of 25 per object,
  then one per 5 minutes) dropped `Restart*` events on r31 after a series
  of changes within minutes; `status.restart` and
  `status.configuration` are complete.
- A change of the Tenant that does not render (a new reference to a
  missing Secret or key) stops the tenant's sync at the configuration:
  nothing else of the tenant is reconciled until it is fixed
  (`ConfigurationInvalid`, `status.configuration.message`). Before, the
  sync went on and every pod that started stopped in `Init:Error`.

## Verification

On media-gw, Go 1.27.4: gofumpt, `go build`, `go vet` and golangci-lint
v2.15.0 (0 issues) for both modules; `go test -race ./pkg/...` and the
sidecar module pass. New tests: `TestSyncConfiguration` (first render, a
rotation held, a Tenant change with the rotation still held, a
confirmation of another hash, the confirmation, a Secret that loses the
root password), `TestSyncConfigurationNotRendered`,
`TestSyncConfigurationLost`, `TestGetTenantCredentials`,
`TestGCRenderedConfigurations` (both strategies), `TestHandleTenantSecret`,
`TestNewPoolRenderedConfiguration`, `TestCopyRenderedConfig`.

Kind: `testing/operator-configuration.sh` (CI job
`test-operator-configuration`): a new root password waits; a Template
change meanwhile rolls pod by pod with the running credentials; a Tenant
change meanwhile restarts every server with the old password held; the
confirmation applies the new one; unused rendered Secrets are deleted.

r31 bench (kind on media-gw, one node, 8 servers × 2 drives, EC:2,
`Parallel`), window under load (one write and one read through the
Service every 200 ms, each pod read directly):

| Run | Change | Restart | Writes / reads failed | No server with write quorum |
|---|---|---|---|---|
| Operator upgrade | from the #36 build (configuration Secret mounted, sidecar rewrite) to this one, `status.configuration` cleared | Servers, 13 s after `helm upgrade` (the Operator pod's start), deleted 4 s later, Done 3 s after | 1 / 1 | ~3 s |
| confirmation 1 | `MINIO_API_REQUESTS_DEADLINE` in the configuration Secret, confirmed | Servers, deleted 2 s after the annotation, Done 4 s later | 1 / 1 | ~3 s |
| confirmation 2 | the same | Servers | 1 / 1 | ~3 s |
| confirmation 3 | the same | Servers | 4 / 4 | ~3-4 s |

A first upgrade run lost its watcher when containerd in the kind node
crashed during the mass deletion (a known fault of that node image); the
tenant came back the same way. The table has the repeated run.

The Secret change reached `status.configuration.pending` 10 s after it was
written; no pod changed until the confirmation. A root password rotation:
while pending, a deleted pod came back with the applied (old) password and
the tenant stayed green; after the confirmation every server restarted
with the new one and the Operator used it. For about 15 s of that restart
the health check was refused (`signature does not match`): the pod
re-created during the pending period, still with the old password, took
that long to terminate.
