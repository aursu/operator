# 36 - an optional reference made required applies at once; a clearer "not found"

Date: 2026-12-09. Leftovers of the external reviews of the rendered configuration
(review 02 finding 1.5, review 01 finding 3.5). They go into `.9` (Alexander,
2026-12-09).

## What

- **An optional reference made required.** A `spec.env[].valueFrom.secretKeyRef`
  with `optional: true` whose key did not exist was recorded in the applied sources
  as absent (`nil`). Then the user made it required (`optional: false`), and the key
  existed by then. `Hold` kept the applied absence for that key. The held
  configuration could not render ("not found" for a required key), so `Decide`
  returned an error and the sync stopped. The way out was to make it optional again,
  or to delete the rendered Secret.

  Now `Hold` takes the keys the Tenant's env refers to without `optional`
  (`requiredReferences`). It does not hold the absence of such a key: the value
  comes from what the Secret holds now. That is the rule `Hold` already had for a
  new reference: a change of the Tenant applies at once. A key that has a held
  **value** is still held while a change of it waits for confirmation.
- **The error text.** The rendered sources keep only the keys `spec.env` refers to.
  So the getter that serves them to the render answered "secrets "x" not found"
  also for a Secret that exists without any of those keys. It now says `secret "x"
  does not exist or has none of the keys spec.env refers to`. It is still a
  NotFound error, so an optional reference without its key is still left out.

## Why not the obvious alternatives

- **Treat the appearance of the value as a Secret change waiting for
  confirmation.** The applied configuration never had that value: the variable was
  left out. The user's change of the Tenant says the value must be there, and the
  held configuration cannot render without it. A confirmation would only add a step
  that can end one way.
- **Record in the sources whether each Secret exists**, for an exact message. That
  changes the format of `sources.json` in every rendered Secret for a wording; the
  message now names both cases.

## Verification

On media-gw, Go 1.27.4:

- gofumpt v0.9.2 clean; golangci-lint v2.15.0: 0 issues.
- `go test -race ./pkg/...`: ok; the sidecar module builds and its tests pass.
- `TestDecide`:
  - "optional reference made required, its key there now: at once";
  - made required with the key still missing: an error with the new text.

  The other cases are unchanged; among them, an optional Secret created later is
  still held and pending.
- Mutation check (`tools/mutation-checks/mutate-l1.sh` in the knowledge base): 4
  mutations, each makes a test fail:
  - the absence of a required key held, as before;
  - the absence of an optional key not held;
  - the bare not-found message;
  - optional and required swapped.
