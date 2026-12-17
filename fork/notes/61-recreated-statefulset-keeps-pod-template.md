# 61 - a re-created StatefulSet keeps the template its pods run

Date: 2026-12-17. Review of #68 and #75, finding F1; the code fix that
[note 60](60-policy-edit-of-its-own.md) announced.

## Problem

A StatefulSet that the Operator re-creates for a new `podManagementPolicy`
(note 20) was created from the Tenant (`ensurePools`, `statefulsets.NewPool`).
When the policy changed together with the image or the configuration, the new
template was on the StatefulSet at once, under `OnDelete`, before the pre-pull
and the configuration check (note 54). A pod created again before the restart
(a drain, an eviction, a lost node) started on it:

- the check refused: the pod ran the refused template, and the Operator never
  acted on it (`Failed`, the refused target returns early);
- the tenant was not healthy when the restart was due: the pod could not join
  the old servers, and the restart stayed `Blocked` (`TenantNotHealthy`).

Both ended only with a Tenant edit. Note 60 has the probes that showed it.

## Change

With Operator-driven restarts the create path gives a re-created pool's
StatefulSet the template of the StatefulSet it replaces
(`recreatedTemplate`, `pool-recreate.go`; called in `tenant_sync.go`):

- The template comes from the newest ControllerRevision of the pool's selector
  that the deleted StatefulSet left behind: a revision without a controller
  (orphaned with the StatefulSet), or one still controlled by a StatefulSet of
  the same name (the garbage collector has not removed the reference yet).
  Revisions of another StatefulSet are skipped.
- The newest revision is the deleted StatefulSet's own template. The
  StatefulSet controller gives the highest number to the revision of the
  current template, also when it takes an older one again. Mid-restart, when
  the pods run two revisions (the case B8 of the review), that is the template
  the old StatefulSet carried, not the one most pods run.
- A StatefulSet created with that template takes the same revision again (the
  StatefulSet controller finds an equal revision and reuses it), so the pods
  are not outdated by the re-creation alone.
- The event says which template was used: `PoolRecreated ... re-created; with
  the template its pods run; no restart`.
- No revision found: the Tenant's template, as before, and a log line. A
  revision that cannot be read: the Tenant's template and a Warning event
  `PoolRecreatedFromTenant`. A pool with no StatefulSet must get one: its pods
  are not re-created otherwise.

The Tenant's template then comes the way of any change of the template: the
adoption wait (note 58), validation, pre-pull, the configuration check, the
write, the restart. Until the write, a pod created again starts on the template
the other pods run.

The StatefulSet restart mode is unchanged. There the template is written by
the normal update before the re-creation (note 20, "the re-create waits for the
template"), so the newest revision is the Tenant's anyway, or will be once the
StatefulSet controller has caught up.

`upgrade.md` step 2.5 (note 60) is needed only for Operators before `.13`.

## Why not the obvious alternatives

- **Keep the old StatefulSet's spec in an annotation (on the Tenant or the
  pods) before the orphan deletion.** One more write per pool, an annotation to
  clean up, and a copy that can go stale. The ControllerRevision is already
  there, orphaned with the pods, and the StatefulSet controller compares
  against it anyway.
- **The revision the pods run (their `controller-revision-hash`) instead of
  the newest.** Mid-restart the pods run two revisions, and the old StatefulSet
  carried the newer one: the newest revision is what the StatefulSet was.
- **Re-create only once the template is written.** Rejected in note 58: the
  restart would run under the old policy, one server at a time for
  `OrderedReady`, the long window step 2.2 sets `Parallel` to avoid.
- **Also for the StatefulSet restart mode.** It would add a template write and
  a rolling update step with nothing gained; the template is written before the
  re-creation there.

## Left as it is

- The re-created StatefulSet has no target annotation, so a restart that was
  being applied when the policy changed (B8) goes through the check again
  before it goes on. The check repeats; nothing restarts unchecked.
- A pool whose revisions are gone (deleted by hand) is re-created from the
  Tenant, as before this note.

## Tests

- `pool-recreate_test.go`, `TestRecreatedTemplate`: no revision; only another
  pool's; the newest of several (one orphaned, one still controlled by the
  deleted StatefulSet, one of another StatefulSet with a higher number skipped,
  one of another pool); an older revision renumbered newest; a revision that
  holds no template (an error).
- `restarts_recreate_test.go`: the bench's re-created pool now carries the
  template the pods run. Two regression tests from the review's probes:
  - `TestRecreatedStatefulSetRefusedKeepsTemplate`: the check refuses; three
    syncs delete nothing, the phase is `Failed`, and the StatefulSet still
    carries the template its pods run, with no target;
  - `TestRecreatedStatefulSetHeldByHealth`: the tenant is yellow; `Blocked`,
    nothing deleted, the StatefulSet keeps its template.
- `sync_modes_test.go`: two scenarios, "policy and image change" and "the same,
  refused by the check", through `syncHandler` with the re-creation (the first
  also with the StatefulSet restart mode, whose trace the fix does not change). The bench numbers its ControllerRevisions as the StatefulSet
  controller does. With the fix removed (the Tenant's template on the created
  StatefulSet) both Operator-mode traces fail: after the refusal the
  StatefulSet shows `minio:v2` instead of `minio:v1`.
- Kind, `testing/pool-recreate.sh`, new step "Policy and a configuration MinIO
  refuses in one edit": the restart ends `Failed`, the StatefulSets' update
  revisions are the ones from before the edit, and a pod deleted then (a drain)
  comes back Ready. Then the configuration and the policy go back in one edit:
  `Done`, no pod replaced, no MinIO restart.

Run on the build host in `golang:1.27.5`: `gofmt`, `go vet`, `go test ./pkg/...`
(green), `go test -race -count=5 ./pkg/controller/` (green), golangci-lint
v2.15.0 with the repository's configuration (0 issues), shellcheck v0.10.0 on
the script.
