# 06 - Kind tests: the runner's inotify limits

## Problem

The Kind tests failed now in one job, now in another (#4's runs, #2 after
`master` was merged): a pool pod stayed in `Init:Error` because its init
container could not reach the API server (`dial tcp 10.96.0.1:443: i/o
timeout`), or the Operator never set a Tenant's status.

The diagnostics of note 04 showed why (#2, `test-policy-binding`): on the
node of the failing pod, kube-proxy was in `Error` with six restarts, and
its log said

    "command failed" err="failed complete: fsnotify watcher init: too many open files"

A node without kube-proxy has no routes to the service IPs. All five kind
nodes, their kubelets, kube-proxies and containers share the host's
inotify limits; the runner allows 128 instances per user. kube-proxy was
Ready when the cluster started (the wait of note 04 passed) and failed
later, once more pods had started. This is kind's documented known issue
("Pod errors due to too many open files"). The `docker build` of the
Operator image shows the same exhaustion as a GLib warning
(`Error creating IO channel for /proc/self/mountinfo: Too many open files`)
in every run.

## Change

`setup_kind` raises `fs.inotify.max_user_instances` to 512 and
`fs.inotify.max_user_watches` to 524288 (kind's values) before it creates
the cluster, on the CI runner only: with `OPERATOR_DEV_TEST` set the host
is someone's machine and is not changed. A higher existing value is kept.
It prints both limits in every mode, so a log shows what the cluster ran
with.

## Tests

- shellcheck v0.10.0 with the CI's exclusions: 0 findings.
- The Kind tests run on this pull request.
