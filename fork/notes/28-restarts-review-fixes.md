# 28 - fixes after a review of the restarts and the rendered configuration

Date: 2026-12-08. An independent review of the day's changes
([notes 25](25-operator-restarts-by-class.md),
[27](27-rendered-configuration-applied.md)) was checked against the code,
claim by claim. This note covers the findings that had to be fixed before
the release of parts 2 and 3 of issue #31. The rest follows in a second
change.

## What

### The pod cache is filled before the first sync

`leaderRun` started the workers and only then the pod informer, and did not
wait for it. A sync that sees no pods classifies the tenant as "no pod
needs a restart". With a change still pending at that moment (a restart
that waited for a precondition, an Operator that restarted before it wrote
the templates) it wrote the templates past the preconditions and the
pre-pull, recorded the phase `Applying`, and the next sync, now seeing the
pods, deleted them all: the preconditions are not checked again for a
restart that is `Applying`. The same empty view let the garbage collection
delete the rendered configuration the pods still mounted.

Now the pod informer starts before `WaitForCacheSync`, and its `HasSynced`
is waited for with the others.

### A new pool: one restart, by `syncRestarts`

Adding a pool changes `MINIO_ARGS`, which is in the rendered configuration
since note 27. The sync still called `restartInitializedPool`: an
in-process `ServiceRestart` of the existing servers, which before note 27
picked up the `config.env` the sidecar had rewritten. Now it restarted them
with the arguments they already had. The real restart (class Servers) came
later from `syncRestarts`, and waited there for the tenant to be green,
which it is not while the new pool's servers wait for the others.

With Operator-driven restarts, when a pool is added to an initialized
tenant:

- no in-process restart and no `WaitingOnReady`;
- the new pool stays `PoolCreated`, and `syncRestarts` is told that the
  tenant is expanding: `TenantNotHealthy` does not hold that restart back
  (`Preconditions.Expanding`); `KESNotReady` and `OrderedReadyWithProbe`
  still do;
- when every pod runs the target, the pools are marked `PoolInitialized`
  (event `PoolInitialized`).

The write of the pool templates is retried after a second on a conflict
(the cached StatefulSet of a pool just created is behind) instead of
failing the sync into the queue's backoff: that alone held an expansion
for 10 s.

With `v1.min.io/restarts: statefulset` the old path is unchanged.

### Validation and a namespace quota

`validateRestart` creates, as a dry run, one pod more than the tenant has.
A ResourceQuota with no room for it refused the pod, and every restart
ended in `RestartValidationFailed`, although a restart only replaces pods.
The quota plugin is the last admission step, so its refusal means that Pod
Security and the webhooks accepted the pod. The refusal is now ignored
when every outdated pod of that pool was created from a template with the
same resource requirements (containers, init containers, overhead, runtime
and priority class) as the new one. A template that asks for more is still
refused: the quota may really be too small for it.

A quota that refuses the pre-pull pods is reported: phase `Failed`, event
`RestartPrePullRefused`, retried every minute. Before, the sync failed
with an error and the status said nothing.

### Pre-pull

- The pods are found by node, not counted: `prePull` runs each sync while
  the phase is `PrePulling`, creates the pod of a node that has none, and
  is done when a pod has run on every node the outdated pods are on now.
  The pod name carries a hash of the node name.
- A pod its kubelet refused or evicted (`Failed` with no container that
  ran: `OutOfcpu`, `OutOfpods`, `Evicted`) is named in the status and
  replaced after a minute. Before, such a pod kept the restart in
  `PrePulling` for ever, with an empty message.
- A pod that has not started for five minutes is named in the status.
- A precondition that stops holding during the pre-pull holds the write of
  the templates as well. Before, the templates were written as soon as the
  pulls were done, and a pod that started for another reason took them.

### A Tenant that changes during a sync

`setConfigurationStatus` and `setRestartStatus` retried a conflict with the
latest Tenant and went on with it. If its spec had changed, the rest of the
sync built the pod templates from the new spec with the configuration
rendered from the old one. They now return `errTenantChanged` when the
generation differs, and the sync ends; the change has queued the tenant
again.

### A tenant without root credentials says why

The sync read the root credentials before it rendered the configuration,
and a tenant with nothing rendered yet and no root password in its
configuration Secret ended there with `MissingCreds`: `status.configuration`
stayed empty. Now such a sync goes on to `syncConfiguration`, which reports
what is missing (`status.configuration.message`, `ConfigurationInvalid`,
and `MissingCreds` with the tenant state as before). When the configuration
renders, the credentials are read again, from it. The decommission check is
skipped for a sync without credentials: it calls the tenant.

The rule itself is unchanged: the root user and password must be in the
configuration Secret's `config.env`. Root credentials given through
`spec.env` are not recognised, as before.

## Why not the obvious alternatives

- **A guard in `syncRestarts` instead of waiting for the cache.** The
  empty cache misleads the credentials and the garbage collection too. The
  wait fixes all of them at their source.
- **Mark the new pool initialized at once and remember the expansion
  elsewhere.** The pool status is the one place that already says "this
  pool is not part of the cluster yet", and it survives an Operator
  restart.
- **Drop `TenantNotHealthy` for every Servers restart.** It protects a
  degraded tenant from a voluntary restart. Only an expansion makes the
  tenant unhealthy by itself.
- **Ignore every quota refusal of the dry run.** A template with larger
  requests can really exceed the quota, and all pods are deleted at once.
- **Skip the pre-pull when the quota refuses its pods.** Then an image
  that cannot be pulled takes the tenant down. A visible failure is the
  smaller harm.
- **A JSON merge patch for the status.** It avoids the conflict, but the
  sync would still go on with a spec that is no longer the Tenant's.

## Limits

- With `v1.min.io/restarts: statefulset` a new pool still triggers the
  in-process restart, which no longer loads new arguments; the existing
  pool then rolls one pod at a time (the limit of note 27).
- The upstream status helpers (`updateTenantStatus`, `updatePoolStatus`)
  still continue with the latest Tenant after a conflict.
- A pre-pull pod that stays `Pending` on a node whose kubelet does not
  answer is named after five minutes; the restart waits for it.

## Verification

On media-gw, Go 1.27.4: gofumpt, `go build`, `go vet` and golangci-lint
v2.15.0 (0 issues); `go test -race ./pkg/...` passes. New tests:
`TestRestartPreconditionsExpanding`, `TestValidateRestartQuota`,
`TestPrePullProgress`, `TestPrePull`, `TestSetConfigurationStatusTenantChanged`;
`TestPrePullPod` for the name by node.

r31 bench (kind on media-gw, one node), a second pool of 4 servers × 2
drives added to a tenant of 4 × 2 under load (one write and one read
through the Service every 200 ms):

| Build | Requests failing | Writes failed | Reads failed | Existing servers restarted |
|---|---|---|---|---|
| master (`bb72057e`) | +5 s .. +109 s | 263 of 925 | 247 of 1018 | 70 s after the new pool's StatefulSet, twice (in process, then by deletion) |
| this change | +8 s .. +22 s | 47 of 884 | 47 of 1016 | 4 s after it, once |

The rest of the window is MinIO's own start with the new pool. No `error
syncing` in the Operator's log during the run.

A quota: with `pods` set to the number of pods in the namespace, a dry-run
create of one more pod is refused with `exceeded quota` (kind, Kubernetes
1.33.1), as the review said.

A tenant created with no root password in its configuration Secret:
`status.configuration.message` names the reason, events
`ConfigurationInvalid` and `MissingCreds`, no pod. Ten seconds after the
password was added to the Secret the configuration was rendered and the
tenant came up `Initialized` and green.

Not reproduced on a bench: the empty pod cache at start-up (a race of
milliseconds; the order of calls is what the fix changes), and a pre-pull
pod refused by its kubelet (unit tests only).
