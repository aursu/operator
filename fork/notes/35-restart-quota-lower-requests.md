# 35 - lowering the pods' resources under a full quota is not refused

Date: 2026-12-09. A leftover of the second external review of the restarts
(review 02, finding 1.10). It goes into `.9` (Alexander, 2026-12-09).

## What

Before a restart the Operator asks the API server, in a dry run, whether a pod
from the new template would be accepted (note 25). That pod comes on top of the
tenant's pods. A namespace quota with no room for one more pod refuses it,
although the restart only replaces pods.

Until now that refusal was ignored only when the restart re-created the pods with
**the same** resources as they had (`replacesPodsAlike`). A change that **lowers**
the requests or limits was refused (`Failed`, `RestartValidationFailed`). Yet it
frees quota.

Now the refusal is ignored when the new template counts no more against a quota
than the template of each outdated pod of the pool (`replacesPodsWithin`,
`resourcesWithin`):

- the same pod overhead, runtime class and priority class. A priority class can
  select another quota scope;
- the same containers and init containers;
- each with the same requests and limits set, and none of them higher.

## Why the comparison is strict on the set of resources

- **A request or limit added** counts against the quota where there was nothing.
- **A request or limit removed** is not "less" for sure:
  - a LimitRange can fill in a default when the pod is admitted, which may be
    higher than the value removed;
  - a quota on `limits.cpu` refuses a pod without such a limit ("must specify",
    which is not "exceeded quota").

  Both stay a refusal, and the restart is retried every minute, as before.

## Why not the obvious alternatives

- **Compare the effective pod request** (the larger of the sum of the containers
  and the largest init container). Per-container "not higher" implies that, and
  it is simpler to read.
- **Ignore every quota refusal.** A template with larger requests would then be
  written and the pods deleted. The new pods would stay Pending for lack of
  quota, one restart away from an outage (note 28).

## Verification

On media-gw, Go 1.27.4:

- gofumpt v0.9.2 clean; golangci-lint v2.15.0: 0 issues.
- `go test -race ./pkg/...`: ok.
- `TestValidateRestartQuota` covers: same, more, fewer, less CPU but more
  memory, a resource added, a limit removed, another priority class, a policy
  refusal.
- Mutation check (`tools/mutation-checks/mutate-l3.sh` in the knowledge base):
  5 mutations, each makes the test fail. They are: a higher quantity accepted, a
  resource on one side only accepted, the priority class ignored, the limits
  ignored, the old equality.
