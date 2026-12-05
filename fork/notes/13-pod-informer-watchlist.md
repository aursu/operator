# 13 - The pod informer receives pod events again

## Problem

The Operator watches tenant pods with its own informer
(`utils.NewPodInformer`); each pod event queues a health check of the
tenant one second later (`handlePodChange`). The informer was built from a
hand-written `cache.ListWatch` whose list and watch functions **dropped the
options the reflector passes** and sent only the label selector.

client-go 0.35 (note 03) turns on `WatchListClient` by default: the
reflector gets its initial list as a watch with `sendInitialEvents=true`,
`allowWatchBookmarks=true` and `resourceVersionMatch=NotOlderThan`, and
waits for the bookmark that marks the end of the initial events. With the
options dropped, the API server received a plain watch and never sent that
bookmark: the informer never synced, its handlers got nothing, and the
Operator logged every 10 s

```
"Warning: event bookmark expired" err="k8s.io/client-go@v0.35.3/tools/cache/reflector.go:289: hasn't received required bookmark event marking the end of initial events stream, ..."
```

So no pod event ever queued a health check: the tenant's health was
checked only by the 5-minute monitor (`MONITORING_INTERVAL`). Measured on a
kind bench with `v7.1.1-aursu.4`: during a rolling restart every server
answered 503 on `/minio/health/cluster` for ~10 s, writes failed, and the
tenant stayed `Initialized / green`; the Operator's log had no health
check line at all, only the warning above. Note 12's status fix could not
show because the check did not run. Upstream used an older client-go and
was not affected.

The generated informers (Tenant, PolicyBinding) pass the options through
and declare their watch-list semantics (`ToListWatcherWithWatchListSemantics`);
they were not affected.

## Change

`NewPodInformer` is client-go's generated pod informer
(`informers/core/v1.NewFilteredPodInformer`) with the label selector set in
its list-options hook. Same resync period (30 s), same namespace index, same
callers.

## Why not the obvious alternatives

- **Pass the options through in the hand-written `ListWatch`.** Would work,
  but rebuilds what client-go already generates and keeps the code that
  went stale once; the generated informer follows client-go's changes.
- **Turn `WatchListClient` off** (`KUBE_FEATURE_WatchListClient=false`).
  Hides the defect for this one informer and gives up the streaming list
  for all of them.

## Tests

- `TestNewPodInformer` (`pkg/utils/utils_test.go`, fake clientset): the
  informer syncs, its store holds only the pod with the tenant label, a pod
  created after the sync reaches the add handler. The fake clientset does
  not do streaming lists, so it does not reproduce the defect itself.
- `gofmt`, `go build ./...`, `go vet`, `go test ./pkg/utils/...
  ./pkg/controller/...` pass (Go 1.27.4, build server).
- Kind bench (kind v1.33.1, one node; tenant 4 servers × 2 drives, MinIO
  aursu.7), rolling restart of the tenant through a pool annotation, status
  read every second:

  | | `v7.1.1-aursu.4` | development build of this change |
  |---|---|---|
  | `event bookmark expired` in the Operator log | every 10 s | none |
  | Health checks after pod events | none (no log line, status unchanged) | yes |
  | Status during the roll | `Initialized / green` throughout, also while every server answered 503 | yellow 1 s after the first pod went (+7 s), then `Waiting for Tenant to be healthy / yellow` for the whole roll, the ~10 s without quorum included |
  | Back to green | — | +47 s, 2 s after all servers answered 200 again; `Initialized` at +51 s |

  Red was not shown in the window without quorum: the single health worker
  was most likely still in the previous check's `StorageInfo` (up to
  120 s) while it lasted. The status no longer shows green there.
