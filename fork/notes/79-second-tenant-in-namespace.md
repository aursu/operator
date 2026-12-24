# 79 — A second Tenant in a namespace no longer stops the first

Date: 2026-12-24. Review 19, finding F4 (upstream code).

The Operator allows one Tenant per namespace. The check in `syncHandler` went
through every Tenant of the namespace and wrote `StatusFailedAlreadyExists`
into the **first one that was not `Initialized`**, whichever Tenant was being
synced, then ended the sync. So:

- while a second Tenant B existed, every sync of the running Tenant A stopped
  at the check, before its pools: A's image, pool, configuration and template
  changes were not applied, and A's status still said `Initialized`;
- if B was created while A was not `Initialized` (a restart in progress), A's
  sync wrote the refusal into A's own status, with `availableReplicas: 0`, and
  the restart stopped half way;
- deleting B did not queue A, which went on only at its next own event.

## What changed

The decision is `refusedInNamespace`: a Tenant is refused when, in the list
just read from the API, it is not `Initialized` and another Tenant of the
namespace was created before it (the name breaks a tie). Only the Tenant being
synced can be refused, and only its own status is written. The Tenant created
first is never refused, in whatever state it is.

The state is read from that list, as before, not from the copy being synced:
the steps of the sync before the check (Services, certificates) may already
have written a provisioning state for a new Tenant.

What stays as it was: a later Tenant that is `Initialized` (two Tenants an
older Operator let in) is not refused while it stays `Initialized`; the check
still comes after the Services and certificates of the refused Tenant.

## Tests

- `TestSyncHandler_SecondTenantInTheNamespace` (sync bench): with a second
  Tenant in the namespace, the first Tenant's image change reaches its
  StatefulSet in six syncs, and neither Tenant's status is written by the
  other's sync; the second Tenant's own sync refuses it. On `master`
  (`b5310c5c`) the StatefulSet keeps `minio:v1`.
- `TestRefusedInNamespace`: the decision for the first and later Tenant in
  each state, and the tie on the creation time.

`go test ./pkg/...` passes; golangci-lint: 0 issues.

## Why the creation time and not the state

The state of the first Tenant changes during every restart; deciding by it is
what let a second Tenant stop the first. The creation time does not change,
and it is the order in which an administrator would expect "the namespace is
taken".
