# 43 - the sources of the applied configuration survive a failed status write

Date: 2026-12-09. Review 03, finding 2.7 (#41). The verifying agent reproduced it
with a worse effect than the review stated: a Secret value waiting for
confirmation was applied without it. In `.9` (Alexander, 2026-12-09; L4).

## What

The sources Secret `<tenant>-config-sources` (note 30) kept one entry: the sources
of the last decision, with its hash in an annotation. `syncConfiguration` writes it
**before** the status names the new applied hash. So when that status write failed
(an API error, conflicts, the Tenant changed during the sync), the next sync had:

- `status.configuration.applied` still the old hash;
- a sources Secret for the new one.

`appliedSources` then fell back to the old rendered Secret's `sources.json`, the
snapshot of its first render. A reference added after that render is not in the
snapshot, so `Hold` did not hold it, and its current value was used. When that
value was a Secret change waiting for confirmation, it went into the configuration,
and every server restarted with it. That is the guarantee of note 27 broken.

All of these were needed at once:

1. the applied sources differ from the first-render snapshot (a reference added
   later, or another configuration Secret with the same content);
2. a change in such a key waits for confirmation;
3. a change of the Tenant moves the applied hash;
4. that sync's status write fails.

Now the sources Secret keeps one key per hash (`sources-<hash>.json`): the
decision's, and those of the hash the status still names (`SourcesSecret(...,
others)`). The sources of any other hash go at the next write. `appliedSources`
reads the entry of the applied hash (`SourcesFor`). A failed status write leaves
the next sync the sources the applied configuration was really rendered from.

The decision's sources are also still written under `sources.json` with the hash
annotation. `SourcesFor` reads that format, and an Operator before this change
reads it too, so an upgrade and a roll-back keep working.

## Why not the obvious alternatives

- **Write the sources after the status.** A crash between the two would then leave
  the status naming a hash whose sources were never kept. Note 30 ordered it this
  way for that reason.
- **Make the rendered Secret mutable and keep the sources in it.** It is mounted
  into the pods and named after its content (note 30).

## Verification

On media-gw, Go 1.27.4:

- gofumpt v0.9.2 clean; golangci-lint v2.15.0: 0 issues; `go test -race ./pkg/...`
  ok; the sidecar module builds and its tests pass.
- `TestSourcesKeptAcrossAFailedStatusWrite` (`configuration_test.go`) is the
  verifying agent's reproduction.
  - "status write fails once" fails on master (`MINIO_OPTIONAL="unconfirmed"` in
    the rendered config.env) and passes here.
  - The control passes on both.
- `TestSourcesFor`: both entries, a hash it does not keep, and the format before
  this note.
