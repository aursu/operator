# 53 - the dry-run cache drops entries past the ttl

Date: 2026-12-10. Review 08, item 1.7. In `.9`, agreed by Alexander (lowest
priority of the review 08 fixes).

## Background

Every sync of every tenant used to make one server-side dry-run update per pool
StatefulSet, to learn what the API server would store for the new template, with
admission and every webhook applied. Note 45 caches that answer per StatefulSet
(`dryRunCache`). The key is the StatefulSet's `resourceVersion` and a hash of the
candidate spec. An entry is reused for up to `dryRunTTL` (10 minutes), so a webhook
installed meanwhile is seen.

## The defect

Entries were only overwritten, never removed. The map holds one entry per
StatefulSet name (`namespace/name`), each with a deep copy of a whole StatefulSet.
An entry of a StatefulSet that is gone (a pool removed, a tenant deleted) stayed
for the life of the Operator. The entry is never read again: `get` refuses it after
the ttl.

The review called this unbounded growth. It is not growth per sync: a
StatefulSet that stays keeps one entry. What grows is the number of StatefulSets
the Operator has ever seen. On an Operator that creates and deletes test tenants
for months, that is a slow leak of StatefulSet copies. New in #57.

## What changed

`put` first deletes every entry past `dryRunTTL`, then stores the new one. An
entry of a live StatefulSet not synced for 10 minutes goes too; it could not be
used anyway, and its next sync makes one dry run, as it does after the ttl today.
The map is bounded by the StatefulSets synced in the last 10 minutes.

The cost is one pass over the map per `put`, under the lock it already takes, and
`put` runs only after a real dry run. That is tens of entries for an Operator with
tens of tenants.

## Tests

`TestDryRunCacheDropsEntriesPastTheTTL` (`dryrun_test.go`) puts three entries past
the ttl, one within it, and one now. Two must remain, and both entries within the
ttl must still be served. It fails on master: 5 entries.
`TestDesiredStatefulSetCached` passes unchanged.

Mutation check (`mutate-r08-6.sh`, KB): 3 of 3 caught. The three mutations: no
sweep; every entry swept; entries within the ttl swept.

## Why not the obvious alternatives

- **Delete the entry in the StatefulSet informer's `DeleteFunc`** (the review). That
  is exact, but it adds a handler and couples the cache to the informer, for
  memory that the ttl already says is dead. A missed delete event (an Operator
  restart in between) would leave the entry anyway.
- **A size limit.** The entries a limit would evict are live ones, and a live one
  evicted costs a dry run. The ttl evicts only entries that are of no use.
- **A background sweeper.** That is a goroutine and its shutdown, for work `put`
  can do in passing.
