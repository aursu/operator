# 51 - the restart phase says Applying when the restart is applied

Date: 2026-12-10. Review 08, items 1.2 and 1.3. In `.9`, agreed by Alexander.

## Background

`status.restart.phase` tells the user where an Operator-driven restart stands:
- `Blocked`: a precondition holds it, `blockedBy` names which;
- `PrePulling`;
- `Applying`: the templates are written and servers restart;
- `Failed`, `Done`.

Two paths could show `Blocked` while servers were restarting.

### 1.2: a conflict in the round returned before the status write

For the classes ServersImage and Servers, every server restarts at once:
`restartAllServers` patches the image into each pod, or deletes the pod. Since
note 40, a conflict on one pod does not end the round. The other pods are patched
in the same sync, and the one with the conflict is patched in the next, a second
later. But the caller still returned on the conflict *before* it wrote `Applying`,
in two places: the main path, and the path for a pod that cannot start.

It shows only when the round starts from `Blocked`. In the normal flow the phase is
already `Applying`, written with the templates. Then:
- `Restarting MinIO Pods` goes out and the event `RestartImagesPatched 2 of 3`, but
  the phase stays `Blocked`, `blockedBy: [TenantNotHealthy]`, for about a second;
- the next sync patches the last pod and writes `Applying`.

The review's worse cases are rare:
- "The last pod stays blocked": the next sync checks the preconditions again, but
  drops `TenantNotHealthy` for exactly this mixed state. Only KES going not ready
  inside that second holds the last pod.
- "`RestartDone` is never emitted": only when the last pod also reaches the target
  by itself and is verified within the same second.

Since #44 (note 32), not released.

### 1.3: `Blocked` by `TenantNotHealthy` right after `RestartStarted`

A ServersImage or Servers change on a tenant with a pod that cannot start goes
like this:
1. `holdingWrite` lets the template write pass the tenant's health (note 39): a
   broken pod makes the tenant unhealthy, and the new template may be its fix;
2. the status written right after it used the unfiltered blockers, so the phase
   said `Blocked` by `TenantNotHealthy` together with the event `RestartStarted`;
3. the next sync restarts every server whatever the health says.

The status was wrong for one or two syncs. Nothing depends on it, but someone who
alerts on `phase=Blocked` gets a blip, and it contradicted note 39 ("`TenantNotHealthy`
no longer shows where it does not hold"). In `.8` too.

## What changed

- **1.2.** On a conflict both paths write `Applying` first, then requeue after one
  second as before. The round ran and servers restart, so `Applying` is what is true.
- **1.3.** After the template write, for a broken pod with the class ServersImage or
  Servers, `TenantNotHealthy` is taken out of the blockers before the status is
  written. That is the same rule the next sync applies.
- The Sidecar class's conflict is left as it was. There a conflict means one pod,
  nothing done in that sync, so checking the preconditions again next time is right.

## Tests

`restarts_phase_test.go`:

| Test | On master | Now |
|---|---|---|
| `TestConflictInARoundWritesApplying`, the round after a hold | pods 1, 2 patched, phase `Blocked` | `Applying` |
| the same, the round for a pod that cannot start | pods 1, 2 patched, phase `Blocked` | `Applying` |
| `TestBrokenPodWriteIsNotHeldByHealth` | `Blocked` by `TenantNotHealthy` after the write | `Applying` |
| `TestTemplateWriteWithBrokenPodStaysHeld` (guard) | `Blocked` | `Blocked`: a Template change still waits for a healthy tenant |

No golden file of `TestSyncModes` changes: none of its scenarios has a conflict or a
broken pod.

Mutation check (`mutate-r08-4.sh`, KB): 4 of 4 caught. The four mutations:
`TenantNotHealthy` kept after the write; dropped for the class Template too; the
conflict returning before the status in each of the two paths. The Template
mutation survived the first run, because no test looked at the phase right after
a Template write with a broken pod. That is why the guard test was added.

## Why not the obvious alternatives

- **Have `restartAllServers` return whether it made progress** (the review). That
  is a third return value for a distinction the status does not need. After any
  round that ran, the code already writes `Applying`; it does so too when the round
  only waits.
- **Retry the conflicting pod at once inside the round.** Note 40 chose not to: the
  next sync re-reads the pod from the cache a second later, with the same
  guarantees and no second write path.
