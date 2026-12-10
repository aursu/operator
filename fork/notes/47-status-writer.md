# 47 - one writer for the tenant status

Date: 2026-12-10. Leftover L6 of review 02 ("one status helper for every writer"),
the first half (L6a). Agreed by Alexander for `.9`: first for the fork's own status
writes, then for every status write of the Operator, after his remark that there is
no upstream to stay close to any more ("никакого апстрим уже нет - проект мертв").

## Background: who writes the tenant status

The `status` of a Tenant is written through the status subresource
(`UpdateStatus`) by two writers that run at the same time:

- **the main sync** (`syncHandler` and what it calls): the current state, the pool
  entries, the certificates, the users and buckets provisioned, the sync version,
  the restart status (note 22) and the configuration status (note 27);
- **the health check** (`recurrentTenantStatusMonitor`): the health status and
  message, the write quorum, the drive counts and the usage. It checks a tenant that
  is not green every second and writes when something changed (note 12).

`UpdateStatus` carries the `resourceVersion` the writer read. When the other writer
wrote in between, the API server refuses the write with a conflict ("the object has
been modified"). The writer then has to read the Tenant again and decide what to
write on the fresh copy. On 8 servers a tenant is not green for several seconds
after every restart, so conflicts are not rare: on the bench of note 41 the
Operator log showed one in every image change.

## What was there

Eleven hand-written ways to handle that conflict:

| Writer | On a conflict |
|---|---|
| 6 upstream writers in `status.go` (`updateTenantStatus`, `updatePoolStatus`, `updateCertificatesStatus`, `updateProvisionedUsersStatus`, `updateProvisionedBucketStatus`, `updateTenantSyncVersion`), each a pair `X` / `XWithRetry(retry bool)` | read again, call itself once more with `retry=false` |
| `updateCustomCertificatesStatus` (upstream) | none: the conflict is returned |
| `updateHealthStatus` (fork, note 12) | read again, put the health fields on it, write once more |
| `setRestartStatus` (fork, note 41) | up to 5 attempts, a fresh read each time, generation check |
| `clearRestartStatus` (fork, note 42) | up to 5 attempts |
| `setConfigurationStatus` (fork, note 27) | one more attempt, generation check |

Reading them side by side shows three defects, two of them in the upstream code.

### 1. `updatePoolStatus` lost the caller's change and reported success

The retry of `updatePoolStatusWithRetry` read the Tenant again and called itself
with the fresh copy. But the change it was asked to write lived in the caller's
copy (`tenant.Status.Pools` and whatever else the caller had set). The second
attempt wrote the fresh copy back as the API server had it, which succeeds, and
returned no error. The caller went on as if its change were written.

Its callers change more than the pool entries. The decommission sets the current
state and `WaitingOnReady` together with them (`decomission.go`). `poolsInitialized`
(note 28) marks the new pools initialized and then emits the event
`PoolInitialized`; after a lost write that event says the pools are initialized
while the status says they are not, and by the code the next sync does the step
again and emits the event a second time.

Note 12 had met the same defect from the other side: the health check wrote through
`updatePoolStatusWithRetry` too, and a conflict dropped the health it had just
computed. It got its own retry (`updateHealthStatus`, which puts the health fields
on the fresh read), and the other callers kept the defect.

Shown on master's code by the new test `TestUpdatePoolStatusKeepsTheChangeOnAConflict`:
after one conflict the stored status has no pool entries
(`pools []: the caller's pool entry is lost`).

### 2. One retry is not enough

The health check writes every second while a tenant is not green, and the main sync
writes several fields in a row in one pass. Two lost rounds in a row are ordinary.
The upstream writers then returned the conflict, and the sync waited for the queue's
backoff. `setConfigurationStatus` had the same limit (one more attempt), and
`updateCustomCertificatesStatus` had no retry at all.

### 3. On an error, an empty Tenant came back

The upstream writers returned what `UpdateStatus` returned, also on an error. The
client returns an empty `Tenant` with the error (no name, no spec, no status); some
writers also called `EnsureDefaults` on it before looking at the error. No caller
uses the result after an error today: they all return, and the custom certificates
step keeps its own copy on purpose ("otherwise tenant is being deleted"). It was a
trap for the next caller, not a live fault.

## What changed

`writeTenantStatus(ctx, tenant, checkGeneration, mutate)` in
`pkg/controller/status.go` is now the only place that calls `UpdateStatus` on a
Tenant:

1. It applies `mutate` to a copy of the tenant and writes it.
2. On a conflict it reads the Tenant again, applies `mutate` to the fresh copy and
   writes that, up to five attempts in all (`statusWriteAttempts`).
3. With `checkGeneration`, a fresh read whose `metadata.generation` differs from the
   caller's ends the write with `errTenantChanged`: the spec changed, and the caller
   decided what to write from the older one.
4. Any other error ends the write at once and returns the tenant as the caller had
   it.
5. On success the caller's tenant becomes the tenant as written.

`mutate` is the core of it: each writer says which fields it owns, and only those go
on the fresh read. Everything else comes from the API server, so the other writer's
fields are never written over with stale values.

| Writer | Fields put on a fresh read | Generation check |
|---|---|---|
| `updateTenantStatus` | current state, available replicas | no |
| `updatePoolStatus` | the caller's whole status, except the health fields | no |
| `updateCertificatesStatus` | `certificates.autoCertEnabled` | no |
| `updateCustomCertificatesStatus` | `certificates.customCertificates` | no |
| `updateProvisionedUsersStatus` | `provisionedUsers` | no |
| `updateProvisionedBucketStatus` | `provisionedBuckets` | no |
| `updateTenantSyncVersion` | `syncVersion` | no |
| `updateHealthStatus` | the health fields (`copyHealthFields`) | no |
| `setRestartStatus` | `restart` | yes |
| `clearRestartStatus` | `restart` (cleared) | no |
| `setConfigurationStatus` | `configuration` | yes |

Details worth knowing:

- **`updatePoolStatus` writes the whole status** of the caller, because its callers
  use it that way (defect 1). After a conflict it keeps the health fields of the
  fresh read: the health check is the only other writer, and it writes only those.
- **The generation check only where the write is a decision for a spec.** A restart
  phase or an applied configuration hash belongs to one version of the spec; written
  for an older one, it would mislead the next sync. The other fields record facts
  (a pool was created, users were provisioned, the health is yellow) that stay true
  whatever the spec says now.
- **The writers of `status.go` and `monitoring.go` leave the caller's object
  alone.** They hand the helper a copy and return the tenant written, as they did
  before: their callers were written for writers that do not change the object they
  pass. The fork's writers update the caller's tenant in place, as they did before
  (notes 41, 42).
- **The skip of a write that changes nothing stays** where upstream had it
  (`updateTenantStatus`, `updateTenantSyncVersion`), and the health check keeps its
  own skip (`healthWriter`, note 12).

Size: `status.go` goes from 248 to 131 lines. Its 13 functions, with seven writes
and six copies of the retry, become seven short writers on one helper. Without
tests, the change is +98 / -277 lines in four files.

## Why not the obvious alternatives

- **Leave the upstream writers as they are.** The first version of this change did,
  on the grounds that touching them would make later upstream merges harder. There
  is no upstream to merge from: minio/operator is archived, and the fork is where
  the Operator lives now. Left as they were, they keep defect 1.
- **`retry.RetryOnConflict` from client-go.** It would run the same loop: the
  closure would still have to read the Tenant, check the generation and apply the
  writer's fields. It adds a sleep between attempts (10 ms with jitter in
  `retry.DefaultRetry`), which buys nothing here, since a fresh read already carries
  the other writer's change.
- **A JSON merge patch of the owned fields.** It cannot conflict, and for most
  upstream writers it would work. It cannot check the generation, which the restart
  and configuration statuses need, and `updatePoolStatus` would still have to send
  the whole status. One write path, tested once, is simpler than two.
- **Server-side apply with a field manager per writer.** This is how Kubernetes
  means field ownership to work, and the clientset has apply configurations. But it
  changes how every status field is owned on live tenants (managed fields appear
  for each manager), and an apply that leaves out a field its manager owned before
  removes that field. That is a change of its own, with its own migration, not a
  refactor.

## Verification

On media-gw, Go 1.27.4:

- gofumpt v0.9.2 clean; golangci-lint v2.15.0: 0 issues; `go test -race ./pkg/...`:
  ok.
- New tests in `status_writer_test.go`:
  - `TestWriteTenantStatusRetriesConflicts`: four conflicts, the fifth write lands;
  - `TestWriteTenantStatusGivesUp`: every write a conflict, five writes, the
    conflict returned;
  - `TestWriteTenantStatusGeneration`: a Tenant changed meanwhile gives
    `errTenantChanged` with the check and the write without it;
  - `TestWriteTenantStatusOtherError`: an internal error, one write;
  - `TestConfigurationStatusSurvivesConflicts`: three conflicts in a row;
  - `TestUpdatePoolStatusKeepsTheChangeOnAConflict`: one conflict while the health
    check wrote green; the caller's pool entry, current state and `WaitingOnReady`
    are stored, and the health stays green;
  - `TestStatusWritersOnTheHelper`, for each of the eight writers of `status.go`
    and `monitoring.go`: a failed write returns the error and the tenant as the
    caller had it; after two conflicts in a row the field is written (returned and
    stored) and the caller's object is unchanged.
- The same tests on master's code: `TestConfigurationStatusSurvivesConflicts` fails
  ("the object has been modified"); `TestUpdatePoolStatusKeepsTheChangeOnAConflict`
  fails (the pool entry lost); `TestStatusWritersOnTheHelper` fails for every
  writer (an empty Tenant returned on an error, two conflicts not survived).
- The tests of notes 12, 41 and 42 (`TestUpdateHealthStatusConflict`,
  `TestHealthWriter`, `TestRestartDoneSurvivesConflicts`,
  `TestRestartDoneNotEmittedWhenWriteFails`, `TestClearRestartStatus`) pass
  unchanged.
- Mutation check (KB `tools/mutation-checks/mutate-l6a.sh`), 10 of 10 killed:
  - fewer attempts;
  - retry on any error;
  - no generation check;
  - the check always;
  - the caller's tenant not updated (fork writers);
  - only the pool entries put on the fresh read;
  - the health check's fields overwritten by the pool writer;
  - the caller's object written over;
  - the sync version not written;
  - the health fields not put on the fresh read.
