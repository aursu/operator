# 41 - the restart status is written before its event, and survives conflicts

Date: 2026-12-09. A leftover of review 02 ("events before the status write";
1.2 and L6, a status write lost on a conflict), found again on the bench while
part 4 was measured (KB report 16). Agreed by Alexander for `.9` (L4).

## What

- **The event follows the status.** `RestartDone`, `RestartStarted`,
  `RestartTargetRecorded`, `RestartPrePulling`, `RestartBlocked` and the reasons
  of `restartFailed` were emitted before `setRestartStatus`. When the write failed,
  the next sync found the old phase, did the same step again and emitted the event
  a second time. Now each event goes out after its status write succeeded. Whether
  it is due is decided from the status read at the start of the sync, as before.
- **The write survives a few conflicts.** `setRestartStatus` tried once more after
  a conflict. Other writers of the tenant status win more than one round: the health
  check writes every second while the tenant is not green, which on 8 servers is
  several seconds after every restart. A lost write of `Done` was retried only by
  the queue's backoff. Now the write is tried up to five times
  (`restartStatusAttempts`), each time on a fresh read, with the same generation
  check (`errTenantChanged`).

## Measured (kind bench r31, 2 pools x 4, under load)

| Build | Image change in place | `RestartDone` | "the object has been modified" in the Operator log |
|---|---|---|---|
| part 4 (`p4`), 4 runs | 8 of 8 patched | 3-4 s after the patch, **and again about 60 s later** | once per run |
| this change (`l4a`), 2 runs | 8 of 8 patched | **once**, 6-8 s after the patch | none |

The Operator upgrade to this build (class Sidecar, 8 pods) on the same bench:
the pods were patched 2 s apart, `Done` came 17 s after `RestartStarted`, and 0
requests failed through the Service. Logs: KB
`restarts-evidence/*-l4a-*.log`.

## Why not the obvious alternatives

- **A merge patch of `status.restart` only.** It cannot conflict, but it also
  cannot notice a Tenant changed meanwhile. The generation check on a fresh read
  keeps a restart status from being written for an older spec.
- **One status helper for every writer** (review 02's refactoring, L6). It is the
  larger change; this fixes the restart status without touching the other writers.

## Verification

On media-gw, Go 1.27.4:

- gofumpt v0.9.2 clean; golangci-lint v2.15.0: 0 issues; `go test -race ./pkg/...`:
  ok.
- New tests in `restarts_inplace_test.go`, both failing on master's `restarts.go`:
  - `TestRestartDoneSurvivesConflicts`: three conflicts in a row, `Done` written,
    `RestartDone` emitted;
  - `TestRestartDoneNotEmittedWhenWriteFails`: every write a conflict, no
    `RestartDone`.
- The bench above.
