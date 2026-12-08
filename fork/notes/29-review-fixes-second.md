# 29 - review fixes, second part: a deleted configuration Secret, the restart target in statefulset mode

Date: 2026-12-08. The rest of the review findings that go into the release
of parts 2 and 3 of issue #31 ([note 28](28-restarts-review-fixes.md) has
the first part).

## What

### A configuration Secret that is deleted is held like any other source

A Secret behind `spec.env[].valueFrom` that disappears is recorded as
absent: the applied configuration stays in the pod templates, and the
status says what is missing. The Secret of `spec.configuration` was not
treated that way: `CollectSources` returned the read error, the sync
stopped before the decision and was retried with the queue's backoff, and
nothing else of the tenant was reconciled, although the Operator has the
content the servers run in the rendered Secret's snapshot.

- `Sources.ConfigurationMissing` records that the Secret does not exist.
  `Render` refuses such sources with an error that names the Secret.
- `Hold` keeps the applied `config.env` for the same Secret name, so
  `Decide` returns the applied configuration with a `PendingError`:
  `status.configuration.message`, event `ConfigurationInvalid`, and the
  sync goes on (restarts, certificates, PVC expansion).
- A tenant with nothing applied yet renders nothing, as with any other
  missing value: the reason is in the status and the sync waits for the
  Secret (the Secret watch brings it back).
- The credentials read from the tenant's Secrets (a tenant with nothing
  rendered) no longer fails on the missing Secret; it has no credentials,
  and the configuration step reports why.

`sources.json` of the rendered Secrets written so far has no such field
and reads as "not missing".

### The restart target leaves a StatefulSet that goes back to RollingUpdate

`writePoolTemplates` puts `v1.min.io/restart-target` on the pool
StatefulSets. On a tenant that moved to `v1.min.io/restarts: statefulset`
the annotation stayed, `poolSSMatchesSpec` saw a difference in every sync,
and the RollingUpdate path sent an update that changed nothing, each time.
That path now removes the annotation with its update.

`poolSSMatchesSpec` deleted `kubectl.kubernetes.io/last-applied-configuration`
from the annotations of the StatefulSet it was given, which is the informer
cache's object. It works on a copy now.

### Documentation

`upgrade.md` still described the init container resolving `spec.env`
(section 1.1, the first row of "When it goes wrong") and the CRD as having
one added field. Since note 27 the Operator resolves the references when
it renders, and reports what it cannot resolve in the status; the Tenant
status has `restart` and `configuration`.

## Why not the obvious alternatives

- **`ConfigEnv *string`, nil for a missing Secret.** It would change the
  JSON of the snapshot for every tenant; the flag is absent from the
  snapshots written so far and absent when nothing is missing.
- **Stop the sync, as before, but write the status first.** The tenant
  would still not be reconciled for a missing source the servers do not
  need: they run the rendered copy.
- **Make `poolSSMatchesSpec` ignore the restart target.** The annotation
  would stay on the StatefulSet and say something that is no longer true.

## Verification

On media-gw, Go 1.27.4: gofumpt, `go build`, `go vet` and golangci-lint
v2.15.0 (0 issues); `go test -race ./pkg/...` passes. New and changed
tests: `TestSyncConfigurationSecretDeleted`, `TestSyncConfigurationNotRendered`
(a missing configuration Secret is reported, not returned),
`TestCollectSources`, `TestHold`, `TestDecide` (two cases with the Secret
deleted), `TestPoolSSMatchesSpecAnnotations`.

Kind: `operator-configuration.sh` deletes the configuration Secret of the
running tenant (the applied configuration is held, no pod changes, the
status names the Secret, cleared when it is back);
`operator-restarts.sh` checks that no StatefulSet carries the restart
target after the tenant moved to `statefulset`.

r31 bench (kind): the configuration Secret of the running two-pool tenant
deleted. After 11 s `status.configuration.message` named it, the applied
hash and every pod stayed, the Operator logged no `error syncing`; with the
Secret back the message was cleared.
