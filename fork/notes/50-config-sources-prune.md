# 50 - the sources of a replaced configuration go once the status names the new one

Date: 2026-12-10. Review 08, item 1.4. In `.9`, agreed by Alexander.

## Background

The Operator renders the tenant's configuration into an immutable Secret named
after its hash (note 26). Beside it, it keeps a snapshot of the values it was
rendered from (the "sources") in one Secret per tenant, `<tenant>-config-sources`.
The snapshot is what lets it tell a Secret change that waits for confirmation
from one that is already applied (notes 27, 30).

Note 43 made that Secret keep two entries for a moment, one key each
(`sources-<hash>.json`):
- the sources of the decision, written before the status names its hash;
- the sources of the hash the status still names as applied.

A status write that fails then leaves the next sync the applied sources, and not
the rendered Secret's first snapshot, which may be older than a reference added
since.

The other entry was dropped only when the Secret was written again, and it was
written only when something changed (`configuration.go`):

```
if kept == nil || appliedHash != decision.Rendered.Hash || !DeepEqual(*kept, decision.Sources) {
	keepSources(...)
}
```

After a confirmed rotation H1 -> H2 the sync that confirms writes both entries,
and the next sync's status names H2. From then on all three conditions are false,
so `sources-H1.json` stays, with the old value, until the next configuration change
of the tenant. That can be months. The garbage collection deletes the old rendered
Secret `<tenant>-config-H1`, but not this copy of its values.

## Impact

Every rotation leaves it: the old root password, an old OIDC client secret, an old
LDAP bind password. The Secret sits in the tenant's namespace under the same RBAC
as the live Secrets, so nobody gains access they did not have. It is hygiene: the
old value is still in etcd, in every etcd backup taken later, and it contradicts
"I rotated it, the old value is gone". New in #55; `.8` kept one entry and
overwrote it with every decision.

## What changed

- `configuration.KeepsOtherSources(secret, hash)`: whether the sources Secret keeps
  a `sources-<other hash>.json`. The key of the format before note 43
  (`sources.json`) does not count: it is rewritten with every decision anyway.
- `appliedSources` already reads that Secret in every sync. It now also returns
  `stale`, which is `KeepsOtherSources` for the applied hash.
- `stale` joins the condition above. `keepSources` already writes the Secret with
  the decision and, beside it, only the applied hash's sources. Once the status
  names the decision, these are the same hash, so the other entry goes.

The order of note 43 is kept. While the status still names H1, the H1 entry is the
applied one, and it stays: a failed status write still finds it
(`TestSourcesKeptAcrossAFailedStatusWrite` passes unchanged).

## Cost

One GET and one UPDATE of the sources Secret, once after each configuration
change. In the `TestSyncModes` traces that is 8 GET and 8 UPDATE lines, in the
eight scenarios that change the configuration. Nothing in an idle sync.

## Tests

`TestSourcesOfAReplacedConfigurationGo` (`configuration_test.go`):
1. a confirmed rotation;
2. right after the confirming sync both entries are there (note 43's order);
3. after the next sync the old value is in no key;
4. the next sync with nothing to change writes nothing.

It fails on master: the old value stays under `sources-H1.json`.

Mutation check (`mutate-r08-3.sh`, KB): 5 of 5 caught. The five mutations: `stale`
out of the condition, never set, the applied key counted as another, the
old-format key counted as another, never stale.

## Why not the obvious alternatives

- **Prune in the same sync, right after `setConfigurationStatus`** (the review's
  variant). That is a second write path into the Secret, with its own failure
  handling between two writes. The next sync already reads the Secret and has the
  write; one more condition is all it needs.
- **Keep only the decision, always** (as before note 43). That reopens the hole note
  43 closed: a status write that fails would leave the applied hash without its
  sources.
- **Delete the old entry when the garbage collection deletes the old rendered
  Secret.** That ties two unrelated things together. The GC deletes by what no pod,
  template or revision uses, which can be later than the status change, and it
  would need to write a Secret it otherwise only reads.
