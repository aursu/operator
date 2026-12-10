# 45 - the ControllerRevisions from a cache, the dry run reused while nothing changed

Date: 2026-12-09. Second part of the API savings of the external reviews (review 02
section 3, review 03 3.1). In `.9` (Alexander, 2026-12-09).

## What

- **ControllerRevisions from an informer.** `restartView` (every sync of every
  tenant) and the garbage collection of rendered Secrets listed a pool's
  ControllerRevisions from the API. A ControllerRevision informer now caches them.
  It is limited to revisions with the tenant label (`v1.min.io/tenant`, which the
  StatefulSet controller copies from the pod template), so the Operator does not
  hold the revisions of every StatefulSet and DaemonSet of the cluster.
- **A cache behind is not trusted.** `poolRevisions` takes the cache only when it has
  every revision the caller needs: the pods' own revisions and the update revision.
  Otherwise it lists that pool from the API, as before. A pod created from a revision
  the cache has not seen yet would otherwise have an unknown revision. That
  classifies as Servers, which restarts every server.
- **The dry run reused.** The server-side dry-run update of each pool StatefulSet
  (`restarts.DesiredStatefulSet`, through admission and every webhook) ran in every
  sync. Its result is now kept per StatefulSet (`dryRunCache`), keyed by the
  StatefulSet's `resourceVersion` and a hash of the candidate's spec, for at most
  10 minutes. Any change of either makes a new dry run. The ttl covers a webhook
  installed meanwhile, which changes what the API server would store without
  touching the StatefulSet. Copies are handed out, so no caller changes a cached
  entry.
- **RBAC:** `watch` on `controllerrevisions` in the ClusterRole of the chart and of
  `resources/`. `upgrade.md` ("From `.8` to `.9`") tells those who manage the
  Operator's RBAC apart from the chart or `resources/` to add it (review 08).)

## Why not the obvious alternatives

- **An informer for all ControllerRevisions.** It would cache every StatefulSet's
  and DaemonSet's history in the cluster.
- **Skip the dry run when the live template equals the expected one.** The live
  template carries defaults and admission's changes; the expected one does not.
  That is why the dry run is there (note 22).

## Verification

On media-gw, Go 1.27.4:

- gofumpt v0.9.2 clean; golangci-lint v2.15.0: 0 issues; `go test -race ./pkg/...`
  ok; `helm lint` clean.
- `TestPoolRevisionsFromCache`:
  - a needed revision in the cache: no API list;
  - one missing: the API is asked.
- `TestDesiredStatefulSetCached`:
  - one dry run for an unchanged StatefulSet in three calls;
  - a new one for another `resourceVersion` and for another candidate;
  - the copy handed out does not change the cache;
  - a new dry run after the ttl.
- The Kind jobs run the Operator with the informer and the RBAC change.
