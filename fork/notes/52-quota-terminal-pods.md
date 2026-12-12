# 52 - a terminal pod is not a replica in place for the quota

Date: 2026-12-10. Review 08, item 1.5. In `.9`, agreed by Alexander.

## Background

Before a restart writes the new pool templates, `validateRestart` asks the API
server, as a dry run, whether a pod from each new template would be admitted.
The dry run asks for one pod more than the pool has. So a ResourceQuota with no
room for one more pod refuses it, although a restart only replaces pods.

Note 35 made that refusal not count when the restart grows nothing:
`replacesPodsWithin` checks that the pool has all its replicas, and that every
outdated pod was made from a template that counts at least as much against a quota
as the new one. Note 38 added the first half. A pool short of replicas (a new pool,
or one whose pods the quota did not let in) needs room for the missing pods, so the
refusal stands. Otherwise an expansion that does not fit the quota would restart
the other pools with arguments naming a pool whose servers never come, and the
tenant would be down.

## The defect

`replacesPodsWithin` counted every pod of the pool, terminal ones included. A pod
that is `Failed` (evicted, for example) or `Succeeded` holds no quota. Kubernetes
does not count terminal pods against `pods`, `requests.*` or `limits.*`. Its
replacement has to be admitted again. Take a pool of 2 with one pod `Running` and
one `Failed`: it counted as "all replicas in place", and the quota refusal was
ignored.

The window is short. The StatefulSet controller replaces a failed pod within
seconds, and the validation runs once per target, so both must meet a full quota.
The case that matters is the one note 38 is about: a new pool short of a pod, with
a full quota, ends with the tenant down. For an initialized pool nothing gets
worse: the tenant is one server short before and after. The count came with #50;
before #50 there was no count at all, and the hole was wider.

## What changed

`replacesPodsWithin` skips pods in the phase `Failed` or `Succeeded` before it
counts. A pool with such a pod is short of a replica, and the quota refusal stands.
This errs toward refusing: the worst case is a restart reported `Failed`
(`RestartValidationFailed`) a few seconds too early, which is tried again every minute.

## Tests

`TestValidateRestartQuotaPoolShortOfReplicas` gets one more step. The new pool has
all its pods, then one of them is `Failed`, or `Succeeded`, and the quota refuses
one pod: the validation must fail. Both cases fail on master and pass now.

Mutation check (`mutate-r08-5.sh`, KB): 3 of 3 caught. The three mutations:
terminal pods counted; only `Failed` skipped; only `Succeeded` skipped.

## Why not the obvious alternatives

- **Compare pod-level resources too** (`PodSpec.Resources`, the review's addition).
  They cannot be reached through a Tenant: `statefulsets.NewPool` sets resources
  on containers only. Only a mutating webhook on StatefulSets could add them. Left
  out until something can set them.
- **Count only `Running` pods.** A `Pending` pod already admitted holds its quota.
  Skipping it would refuse restarts that grow nothing. Only the terminal phases
  release the quota.
