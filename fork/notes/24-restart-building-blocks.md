# 24 - restart building blocks: classification, revisions, preconditions, expectations

Date: 2026-12-08. Part 2 of the delivery of [note 22](22-operator-driven-restarts.md)
(issue #31), first half (PR A). Nothing calls this code yet. The Operator
behaves exactly as before. The second half (PR B) switches the pools to
`OnDelete` and uses these pieces.

## What

A new package, `pkg/restarts`, with the parts of note 22 that need no
cluster, each with table-driven tests:

- `class.go`: the change classes and `Classify(from, to)`.
  - `Metadata`: only pod labels or annotations differ.
  - `Sidecar`: only the image of the Operator's sidecar or init container
    differs.
  - `Template`: anything else in the pod template.
  - `ServersImage`: the image of the `minio` container differs, together
    with nothing that needs a new pod.
  - `Servers`: the `minio` container's command, arguments, `env` or
    `envFrom` differ, or the `configuration` volume differs.
  - `Combine` joins two changes into the stronger class. An image change
    together with a template change becomes `Servers`.
- `revision.go`:
  - `PodRevision`: the pod's `controller-revision-hash` label.
  - `TemplateFromRevision`: the pod template a ControllerRevision records.
  - `TargetHash`: the hash of the desired templates of all pools.
  - `DesiredStatefulSet`: a server-side dry-run Update.
- `pods.go`:
  - `ClassifyPool`: each pod against the target, by its own revision.
  - `TenantClass`: the strongest class among the pods.
  - `Unstartable`: a pod that cannot start on its current revision.
- `preconditions.go`: `Preconditions.Check`, which returns the blockers
  with a detail each:
  - `TenantNotHealthy`;
  - `KESNotReady`;
  - `OrderedReadyWithProbe`, for the classes `ServersImage` and `Servers`.
- `expectations.go`: pod deletions remembered by UID until the informer
  has seen them, forgotten after 5 minutes.

In the API:

- `TenantStatus.restart`: target, class, phase, pods updated and total,
  blockers, message, start time. It is generated into the deepcopy, the
  apply configurations and both copies of the Tenant CRD.
- The annotation keys `v1.min.io/restarts` (value `statefulset`: keep
  `RollingUpdate`) and `v1.min.io/restart-target`.

The fork README now also lists notes 22 and 23.

## Why

Note 22 classifies a change per pod and restarts by class. These are the
decisions that can be wrong in quiet ways: a pod classified against the
wrong template, a restart started while the tenant is not healthy, or a
pod deleted twice. Here they are pure functions with tests, outside the
sync loop. PR B then only wires them in.

The premise that makes per-pod classification work was checked on the
#31 kind bench (v1.33.1, 2026-12-08), on a pool already on `OnDelete`:

- The server-side dry-run of the live StatefulSet is byte-identical (sorted
  JSON) to the template in its `updateRevision` ControllerRevision. So
  "nothing changed" comes out as `None`.
- `status.currentRevision` still named the revision of the last rolling
  update, while all four pods ran `updateRevision`. So it cannot be used to
  classify a pod.

## Why not the obvious alternatives

- **Compare the generated StatefulSet with the live one**, as
  `poolSSMatchesSpec` does today. The generated template has no defaults,
  so it differs from the stored one almost always, and the diff says
  nothing about which pods run what. The dry-run gives the stored form,
  and the ControllerRevision gives what each pod was created from.
- **Compare with `status.currentRevision`.** Before Kubernetes 1.37,
  `OnDelete` never advances it (measured above).
- **Compare with the live pod.** Admission adds to it, for example the
  service account token volume, so it never equals a template.
- **A pod whose revision was pruned counts as `Template`.** What it runs
  is unknown. It may be an older binary or configuration, which MinIO
  compares at start-up. Restarting it alone could leave it refused by its
  peers. As `Servers` it restarts together with the others.
- **No separate `Sidecar` class until Delivery 4**, since PR B rolls a
  sidecar-only change like `Template`. The class is kept so that the
  status shows what the change is, and Delivery 4 needs only a new action,
  not a new classification.
- **The functions inside `pkg/controller`.** An unexported function that
  nothing calls fails the `unused` linter until PR B, and the controller
  package's tests need a fake cluster. A package of its own keeps the
  tests pure.
- **`make regen-crd` output taken as is.** controller-gen v0.17.2 with the
  current k8s.io modules (v0.35) also adds the Kubernetes 1.35 pod fields
  (`fileKeyRef`, `podCertificate`, `restartPolicyRules`, `stopSignal`). It
  resets the PolicyBinding CRD version annotation to `v5.0.15`, and in the
  helm copy it drops the `installCRDs` condition. None of that belongs to
  this change, so only the `restart` block is taken, in both copies of the
  Tenant CRD. The drift stays for a regeneration of its own.

## Verification

On media-gw, Go 1.27.4:

- `gofmt`, `go build ./...` and `go vet` are clean.
- golangci-lint v2.15.0 reports 0 issues.
- `go test -race ./pkg/restarts/`: ok, 92.9 % of statements covered.
- The tests of `pkg/apis/...` and `pkg/controller/...` still pass.

## Later

A review found faults in `Classify`, `Unstartable`, `Preconditions`,
`StatefulSetSettled` and the order of `ExpectDeletion`. They are fixed with
PR B; see note 25, "Fixed after a review of the building blocks".
