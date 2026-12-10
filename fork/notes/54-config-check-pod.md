# 54 - the new MinIO binary checks the new configuration before every server restarts

Date: 2026-12-10. Issue #31, part 5, in `.9`. Design agreed by Alexander
(2026-12-10), together with the server side in aursu/minio (note 131, PR #189,
session Hans).

## Why

For two classes of change the Operator restarts every server of a tenant at once
(note 25):
- **ServersImage**: a new MinIO image;
- **Servers**: the command, the arguments, `env`, the configuration.

Every server at once is the right way to apply such a change, because MinIO's
start-up rule will not let one new server join old ones. But it also means that a
value MinIO refuses is found by all the servers at the same moment. A typo in
`MINIO_DOMAIN`, a storage class with more parity than the sets can have, or an
unparsable `MINIO_API_REQUESTS_MAX` took the whole tenant down. The Operator's own
validation (the dry-run pod, note 22) checks what Kubernetes accepts, not what
MinIO accepts.

Some values are worse than refused. For many settings MinIO logs the error at start
and runs without the setting (`lookupConfigs` only logs), so the server comes up
quietly without what was asked for.

## What the server side gives

aursu/minio adds `minio server --check-config` (contract agreed between the two
sessions, measured on the real binary):
- the same arguments and environment as a real start;
- it reads the `*_FILE` secrets, `MINIO_CONFIG_ENV_FILE`, the early environment,
  the argument layout, `serverHandleEnvVars` and every subsystem's configuration;
- it starts no server, opens no drive, resolves no endpoint, and contacts nothing
  external (IdP, LDAP, KMS, etcd, webhooks). A test points every endpoint at a
  local listener and counts zero connections;
- it writes one JSON line on stdout, last, under 1.5 KB. The line names
  variables or flags only, never a value or an error text, and gives each
  finding an `effect`: `fatal` (a real start exits) or `ignored` (a real start
  runs without it);
- exit 0 means valid, 2 means invalid, 1 means the check did not run. An image
  without the flag also answers 1, with
  `flag provided but not defined: -check-config` (from minio/cli, stable in every
  released image).

## What the Operator does

```
pre-pull done (or not needed)
  └─ class ServersImage or Servers, templates not written yet:
       phase Validating               (the write removes the pre-pull pods, note 49)
       one check pod per pool         <pool StatefulSet>-config-check
       wait                           (requeue 2 s)
       ├─ every pod exit 0            -> write the templates, Applying
       ├─ an image without the flag   -> Warning RestartConfigurationNotChecked, write
       ├─ any pod exit 2 + JSON       -> Failed, RestartConfigurationInvalid
       └─ otherwise                   -> Failed, RestartConfigurationCheckFailed
```

**The pod** (`config_check.go`, `configCheckPod`) is the pool's new pod template,
changed so it does one thing:
- the init containers stay, so `config.env` is copied to where a server reads it;
- the `minio` container stays alone, with `--check-config` appended, no probes, no
  ports, and 100m CPU and 256Mi of memory;
- the drives are empty directories, because the mode only parses their paths;
- the certificate volumes stay, so TLS is checked as at a real start;
- `restartPolicy: Never` and `activeDeadlineSeconds: 120`;
- it runs on a node of the pool, where the pre-pull put the image; affinity, node
  selector and topology spread are dropped;
- no hostname, since nothing resolves endpoints, and no service account token;
- labels: `v1.min.io/config-check: <target>` and the pre-pull label, so the
  pre-pull pods' clean-up removes it too (note 49). It carries no tenant label, so
  no Service, health check or disruption budget counts it. It is owned by the
  Tenant.

**The result** comes from the pod's status, not its log: the Operator has no
`pods/log` RBAC and needs none. `terminationMessagePolicy: FallbackToLogsOnError`
makes the kubelet copy the end of the output into `state.terminated.message` when
the container fails. The Operator reads:
- exit 0: valid;
- exit 2: the last JSON line. Every name in it must match `^[-A-Za-z0-9_.]{1,128}$`,
  and anything else is dropped, so a value can never reach the status whatever an
  image prints. The status gets, for example, `api: MINIO_API_REQUESTS_MAX
  (ignored)`; a finding both pools report is named once;
- exit 1 with the old image's text: skipped;
- anything else (exit 1 of a failed check, a timeout, a pod that never started):
  "did not run", with the exit code or the pod's reason. The log tail is never
  copied, because a log line can quote a value.

**Retries.** A refusal is final for its target: the same template gives the same
answer, so the target stays `Failed` (no new pod, no new event) until the Tenant
changes. A check that did not run is retried with the usual `Failed` requeue of
one minute.

Both outcomes block. This is Alexander's decision (2026-12-10), as recommended by
both sessions:
- a check that did not run blocks, because the classes it guards restart every
  server;
- an `ignored` finding blocks like a `fatal` one, because a setting the servers
  silently run without is a change nobody asked for.

The opt-out (`v1.min.io/restarts: statefulset`) keeps its old path and runs no
check.

## Measured on the bench

r31 (kind, one node), tenant t1 with 2 pools × 4 servers × 2 drives, the Operator
from this branch. The image with the mode is Hans's dev image
`p-minio-check-config:2dbdf4ac0`, the image without it is `r31-minio:fix-a`.

| Change | What happened | From the change to `Done` / `Failed` |
|---|---|---|
| image -> one without the flag | pre-pull, `Validating`, both check pods exit 1, `RestartConfigurationNotChecked`, 8 pods patched in place | 16 s to `Done` |
| image -> one with the flag | pre-pull, `Validating`, both exit 0, 8 pods patched in place | 16 s to `Done` (the check: about 6 s) |
| `MINIO_API_REQUESTS_MAX=notanumber` | `Validating`, both exit 2, `Failed`, `RestartConfigurationInvalid`: `api: MINIO_API_REQUESTS_MAX (ignored)`; no server restarted, tenant green | 7 s to `Failed` |
| `MINIO_API_REQUESTS_MAX=1000` (from `Failed`) | `Validating`, both exit 0, every pod deleted at once | 18 s to `Done` |

Two things the bench showed along the way:
- **The bench's ClusterRole lacked `watch` on `controllerrevisions`.** It was
  installed by an older chart, which is exactly the case `upgrade.md` now warns
  about (#67). The Operator started and worked, but logged `Failed to watch …
  controllerrevisions … forbidden` every 30-60 s. The bench now has the chart's
  rule.
- **A `spec.env` variable that the configuration Secret also sets changes
  nothing.** The Secret's value wins in the rendered `config.env`
  (`buildTenantEnvs`, as upstream). The first try of the refusal used
  `MINIO_STORAGE_CLASS_STANDARD`, which the bench's Secret sets, so no restart
  started at all. That is not a defect of this change: master behaves the same.

## Tests

- `config_check_test.go`:
  - `TestConfigCheckOf`: every result, a value in a key dropped, the log of a
    failed check not passed on;
  - `TestConfigCheckPod`: the shape of the pod;
  - `TestConfigCheckPodOfAnotherTarget`;
  - `TestConfigCheckFindingNamedOnce`.
- `TestSyncModes`: three new scenarios (refused, an image without the check, a
  check that does not run, with a "secret" in its log that must reach no trace).
  Six golden files of the Operator mode change. Each image or configuration change
  now goes through `Validating` and writes the templates one sync later; the
  StatefulSet mode's files do not change.
- The restart benches play the kubelet for the check pod (`endConfigCheck`); two
  tests that expected the templates in the first sync now expect `Validating`
  first.
- Mutation check (`mutate-p5.sh`, KB): 16 of 16 caught. One mutation (a check pod
  of another target read) survived the first run, so a unit test was added.

The Kind job cannot run the check yet: CI uses the published default MinIO image,
which has no `--check-config` until aursu.13. Until then it exercises the skip.
With aursu.13 as the default (the release PR), the configuration job gets a
refused change.

## Why not the obvious alternatives

- **Read the result from the pod log.** That needs `pods/log` RBAC, a wider grant,
  for a few bytes the pod status already carries.
- **`exec` into a running server.** That runs the old binary, not the new one, and
  needs `pods/exec`.
- **Validate in the Operator.** It would copy MinIO's rules and drift from them.
  The binary that will run is the only judge.
- **Check in the servers' own init container.** Too late: for these classes every
  server is already restarting.
- **A Job.** It adds `batch` RBAC and a controller between the Operator and a pod
  it can manage itself, as it does for pre-pull.
- **One check pod per tenant.** The pools share the arguments and the rendered
  configuration, but not always the image during a change. One pod per pool costs
  little and is never wrong.

## Left for later (below the fix bar, `backlog.md`)

- `ConfigurationRendered … goes into the pod templates` is emitted when the
  configuration is rendered, also when the check then refuses it.
- A check that does not run repeats its event every minute (`Failed` ->
  `Validating` -> `Failed`).
