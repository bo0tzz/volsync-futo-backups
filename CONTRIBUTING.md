# Contributing

The operator's design is in [docs/design.md](docs/design.md), and the failures it guards against in
[docs/failure-modes.md](docs/failure-modes.md). A change to what it decides changes those documents too.

## Development

Tools are pinned with [mise](https://mise.jdx.dev). After `mise install`:

- `mise run check` lints and runs the unit tests.
- `mise run generate` generates the operator's RBAC from the `+kubebuilder` markers into
  `charts/volsync-futo-backups/files/role.yaml`. CI fails if it's out of date. The chart puts the Role in the
  release's namespace, so `namespace=volsync-futo-backups` in markers means the namespace the operator is
  installed in.
- `mise run test:integration` runs the controller against a local API server, with envtest, and a fake
  standalone.
- `mise run e2e:up` creates a kind cluster with VolSync, CloudNativePG, FUTO Backups' cloud services and a
  standalone, and installs the chart with an image built by [ko](https://ko.build) from the working tree. The
  standalone is [example/](example), with the changes in `test/e2e/manifests/standalone`, and the cloud
  services run at its version. Run it again to deploy a change. `mise run test:e2e` (which passes its
  arguments on to `go test`) connects the standalone to a mock account if it isn't, gives the operator an API
  key, and backs up and restores real data, so the operator only becomes ready once the tests have started.
  `mise run e2e:down` deletes the cluster. The cluster's kubeconfig is `.e2e/kubeconfig`. The tests read only
  that file, and only its `kind-volsync-futo-backups-e2e` context.

There are three layers of tests:

- **Unit tests** cover the decisions, which are pure functions: what to do with a Secret given what the
  standalone answered, when a credential counts as wrong, and naming.
- **Integration tests** run the controller against envtest and the fake standalone in
  `internal/futo/futotest`, which mirrors the standalone's answers, including its failures.
- **End-to-end tests** run the released images of the standalone and its services.

## Prose in code

- **Errors and log messages** are terse: lowercase, no trailing period. They say what's wrong.
- **Event and refusal messages** follow Kubernetes events: they start with a capital and have no trailing
  period. Objects are named as `Kind name`, such as `Secret app-restic`.
- **Doc comments** start with the name and say what it is or does, in one sentence. A second sentence is
  only for what a caller can't tell from the signature.
- **Comments** say why, where the code can't. They don't narrate what the code does.

## Commits

Commit messages are [conventional commits](https://www.conventionalcommits.org), one line, with no body.
PRs are squash-merged under their title, which is a conventional commit too.

## Releases

release-please opens a release PR from the conventional commits on `main`. Merging it tags the release, and
publishes the image to `ghcr.io/futo-org/volsync-futo-backups` and the chart to
`oci://ghcr.io/futo-org/charts/volsync-futo-backups`, with the same version.
