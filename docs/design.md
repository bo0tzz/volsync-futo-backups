# Design

volsync-futo-backups gives [VolSync](https://volsync.readthedocs.io) restic movers a repository in
[FUTO Backups](https://futo.cloud). It watches ReplicationSources and ReplicationDestinations that opt in,
gets a restic endpoint for each from the FUTO Backups standalone container's API, creating a repository or
picking up an existing one, and writes the Secret the movers read.

[Failure modes](failure-modes.md) lists what can go wrong and the invariants that guard against it. This
document describes the design those invariants shape.

## Context

### The standalone container

The standalone container (`ghcr.io/futo-org/backups/standalone`, 1.30 or later) is connected to a FUTO
Backups account. With `YUCCA_RESTIC_ENDPOINTS_LISTEN` set, which the image does by default, it serves
**restic endpoints** on port 22677: restic REST servers that forward to repositories in that account.

Its API on port 22676 manages them, with an API key as a bearer token (`Authorization: Bearer fbk_...`).
API keys are created in the web app by someone signed in; an API key can't create API keys. A key belongs
to the account the instance was connected to when it was created, and stops working on any other.

| Call | Use |
|---|---|
| `GET /api/futo-backups/onboarding` | Whether the instance `requiresAuthentication`, which is only false before it's connected or with `YUCCA_DISABLE_AUTH=true` |
| `GET /api/futo-backups/restic-endpoint` | Lists endpoints (`id`, `name`, `repositoryId`, `appendOnly`), whether endpoints are `enabled`, the `port` the listener bound inside the container, and the `publicUrl` if one is configured |
| `GET /api/futo-backups/repository` | Lists every repository on the instance's backends: the account's (`backends.primary.id` is the fixed cloud backend ID), including those already served by an endpoint, and any on other backends such as a local directory. When FUTO Backups can't be reached, the error is logged and the answer has only the instance's own backups in the account, from its database and marked offline (`backends.primary.online: false`) |
| `GET /api/futo-backups/restic-endpoint/repositories` | Lists repositories in the account an endpoint can serve, with their `appendOnly`: everything except repositories this instance already serves and the instance's own backups. Fails with 502 when FUTO Backups can't be reached |
| `POST /api/futo-backups/restic-endpoint` | Creates an endpoint with `name`, serving a new repository of that name, or `repositoryId`. Returns the endpoint and its secret. 409 if the name is taken, or if the repository is already served by another endpoint |
| `POST /api/futo-backups/restic-endpoint/{id}/secret` | Rotates the secret. The old one stops working immediately. 503 if the change was saved but the listener couldn't be updated |

Properties the design depends on:

- **An endpoint's secret is returned once.** Only its SHA-256 is stored. The Secret this operator writes is
  the only copy; losing it means rotating.
- **A repository is served by at most one endpoint** on an instance, and **endpoint names are unique** on
  an instance. Endpoint names match `^[a-z0-9][a-z0-9_-]{0,62}$`.
- **An endpoint serving an existing repository inherits its append-only setting.**
- restic authenticates to an endpoint with HTTP basic auth: the endpoint's name and secret. The listener
  answers an unknown name, a wrong secret, and any request before it has loaded its endpoints the same
  way: 401 with `WWW-Authenticate: Basic realm="restic"`.

The recommended deployment runs the standalone in the same cluster, on its own CloudNativePG cluster with
its own backups. Recovery is then: CNPG restores, the standalone comes up with its endpoints, the operator
rewrites the Secrets, and VolSync restores the PVCs. If the standalone's database is lost anyway, a new
standalone connected to the same account works too: the operator gives each Secret the repository of its
endpoint name again (see [Identity](#identity)).

### VolSync

This targets upstream VolSync (0.17 or later). Its restic mover reads these keys from the Secret named in
`spec.restic.repository`:

| Key | Value |
|---|---|
| `RESTIC_REPOSITORY` | `rest:http://<standalone service>.<namespace>.svc:<port>/`, the same for every Secret |
| `RESTIC_REST_USERNAME` | The endpoint's name |
| `RESTIC_REST_PASSWORD` | The endpoint's secret |
| `RESTIC_PASSWORD` | The repository password |

Behaviour the design depends on:

- Both backups and restores initialise a repository when `restic cat config` reports that it doesn't exist.
- A restore from a repository without snapshots succeeds and restores nothing.
- Every ReplicationSource runs `forget` after backups when `retain` is set, and prunes at least every
  `pruneIntervalDays`. Neither works on an append-only repository.
- VolSync starts movers as soon as the Secret has the keys it needs. It doesn't consult this operator.
- VolSync doesn't watch the Secret. While it's missing, VolSync retries with controller-runtime's backoff,
  which grows to about 16 minutes, so the first sync can start that long after the Secret is written.

## Opting in

A ReplicationSource or ReplicationDestination opts in with an annotation:

```yaml
metadata:
  annotations:
    volsync-futo-backups.bo0tzz.me/enabled: "true"
spec:
  restic:
    repository: immich-restic
```

The **Secret** named in `spec.restic.repository` is what the operator manages, not the volsync objects.
VolSync already treats that Secret as the repository: a ReplicationSource and a ReplicationDestination
that name the same Secret use the same repository, whatever they're called. The operator manages a Secret
when at least one opted-in object in its namespace names it.

Optional annotations, on any of the objects that name the Secret; where several set one, they must agree:

| Annotation | Effect |
|---|---|
| `volsync-futo-backups.bo0tzz.me/endpoint-name` | Uses this endpoint name instead of the derived one, for example to keep a repository when an app moves namespace |
| `volsync-futo-backups.bo0tzz.me/repository-id` | Only ever uses this repository: never creates one, and refuses an endpoint that serves another |

## Identity

The endpoint name is the repository's identity. It's derived from the cluster name, the namespace and the
Secret's name:

```
<cluster>_<namespace>_<secret>
```

`_` can't appear in Kubernetes names or in the cluster name, so different triples never produce the same
name, and no derived name contains `__`. When the Secret's name contains `.`, which endpoint names don't
allow, or the name would be longer than 63 characters, `.` becomes `-`, the name is cut to fit, and `__`
plus the first 10 hex characters of the SHA-256 of `<cluster>/<namespace>/<secret>` is appended. Only those
names contain `__`, wherever the cut falls, so they can't equal an unchanged name.

The cluster name is required, has no default, and must be unique among the clusters using one FUTO
Backups account. It's set in GitOps with the rest of the install, so a rebuild reapplies it.

Once a Secret has been written, its `repository-id` annotation is part of its identity too: from then on
it behaves exactly like the `repository-id` pin. A Secret never moves to another repository by itself.

## Reconciling a Secret

The work queue holds Secrets (`namespace/name`). A change to an opted-in ReplicationSource or
ReplicationDestination, or to a managed Secret, queues its Secret. Each Secret is also requeued
periodically, to check its credential. Changes to the operator's configuration Secrets or the
standalone's Service queue every managed Secret.

1. **Collect the objects that name the Secret**: all ReplicationSources and ReplicationDestinations in the
   namespace whose `spec.restic.repository` is this Secret, opted in or not. Stop if none of them opted
   in. Refuse if their override annotations disagree.
2. **Check the Secret.** If it exists without the `app.kubernetes.io/managed-by: volsync-futo-backups`
   label, refuse.
3. **Check the configuration**: the repository password, the API key, and the API and restic URLs (see
   [Configuration](#configuration)). Stop if any is missing or invalid.
4. **Check the standalone.** Stop if `requiresAuthentication` is false, if listing endpoints fails, if
   endpoints aren't `enabled`, or if no `port` is reported.
5. **Count writers.** Across the cluster, more than one ReplicationSource on one endpoint name is refused.
   A ReplicationSource writes to an endpoint when it names an opted-in Secret with that endpoint name, or a
   managed Secret holding its credential, opted in or not. See [Limits](#limits) for what that does and
   doesn't stop.
6. **Find the repository.** The repository ID is *pinned* when the annotation sets it or the Secret
   records one. Every call must succeed, or the reconcile stops. Before anything is attached, rotated or
   copied, a repository that's append-only is refused if a ReplicationSource names the Secret: `forget`
   and prune can't work on it. Restores from append-only repositories are fine.
   1. **An endpoint with the name exists.**
      - If the repository ID is pinned and the endpoint serves another repository, refuse: someone
        replaced the endpoint.
      - If the Secret holds a credential for this endpoint ID, keep it, unless it has been shown to be wrong
        (see [Checking a credential](#checking-a-credential)).
      - Otherwise, if another managed Secret holds a credential for the same endpoint ID that isn't known to
        be wrong, copy it.
      - Otherwise, rotate, unless rotation is stopped for the endpoint or it was rotated less than an hour
        ago (see [Checking a credential](#checking-a-credential)).
   2. **An endpoint serves the pinned repository under another name**: refuse.
   3. **List the attachable repositories.** If the repository ID is pinned, create the endpoint for that
      repository; if it isn't listed, refuse. A pinned repository is never replaced. Unpinned, two or more
      with the endpoint's name: refuse. None, and only ReplicationDestinations name the Secret: refuse, as
      a restore never starts from a blank repository.
   4. **List every repository** (`GET /repository`), **then the attachable repositories and the endpoints
      again**, in that order. A repository already served by an endpoint is only in this list.
      Repositories on the instance's other backends aren't in the account and are ignored. The standalone
      answers without what it fails to fetch from FUTO Backups, so the list only counts if no repository in
      it is offline, it includes every attachable repository, and it isn't empty while the instance has
      endpoints. The endpoints and attachable repositories must be the same as before, so no endpoint or
      backup registration of the instance changed between the listings to hide a repository from the
      attachable list. Otherwise refuse.
   5. **One attachable repository has the name**: create the endpoint for it, if it's also the only
      repository with that name in the full list. Otherwise refuse.
   6. **None has the name**: if any repository in the full list has it, refuse, because it exists but
      another endpoint or the instance's own backups hold it. Only then create the endpoint with a new
      repository.

   A create that returns 409 requeues; the next pass finds the endpoint either by name (6.1) or by
   repository (6.2).
7. **Write the Secret.** `RESTIC_PASSWORD` is only written when the Secret doesn't have one. If it has a
   different one, keep it and emit a Warning event.

Refusing means emitting a Warning event on the objects that name the Secret, recording the reason in the
Secret's status annotation if the Secret exists, and requeueing with backoff. Nothing is created, rotated
or overwritten, and an existing Secret keeps its credential. The backoff, for refusals and errors alike,
grows to the resync period and no further, so a Secret is retried soon after the standalone or FUTO Backups
recovers rather than up to 16 minutes later.

Creating a new repository (6.6) writes a Warning `CreatingRepository` event on every object naming the
Secret *before* the call, so a create whose answer is lost is still on record. If the events can't be
written, nothing is created.

### Concurrency

The operator runs one replica with leader election, and reconciles one Secret at a time, so two Secrets that
share an endpoint never rotate it concurrently. The standalone also serialises creates and answers a
duplicate name with 409.

The latest credential the standalone returned for each endpoint is kept in memory, and copied into a
Secret that needs one. A failed write, such as a conflict, is retried with the same credential; it never
causes another rotation. It's kept after the Secret is written, so a Secret on the same endpoint reconciled
before the cache shows that write copies it instead of rotating. The Secret it was first written to doesn't
get it back, so deleting that Secret still rotates the endpoint. A restart loses it, which a later pass
recovers from by rotating.

A create whose outcome is unknown, because it timed out, lost its connection or failed with a 5xx, may
still be running on the standalone. With several standalone replicas a retry could reach another one, and
both could create a repository before either records its endpoint. So for 10 minutes after such a create,
the operator only looks for its result (6.1, 6.2) and doesn't create or attach for that name again. It
doesn't remember those creates across a restart, so for 10 minutes after it starts it creates no new
repositories at all. Attaching existing repositories isn't held off, so restores after a disaster aren't
slowed down.

### The managed Secret

```yaml
apiVersion: v1
kind: Secret
metadata:
  name: immich-restic
  labels:
    app.kubernetes.io/managed-by: volsync-futo-backups
  annotations:
    volsync-futo-backups.bo0tzz.me/endpoint-name: clusterfuck_immich_immich-restic
    volsync-futo-backups.bo0tzz.me/endpoint-id: 0b5f...
    volsync-futo-backups.bo0tzz.me/repository-id: 9c1e...
    volsync-futo-backups.bo0tzz.me/status: Ready
type: Opaque
data:
  RESTIC_REPOSITORY: ...
  RESTIC_REST_USERNAME: ...
  RESTIC_REST_PASSWORD: ...
  RESTIC_PASSWORD: ...
```

The Secret has no owner references. It outlives the objects that named it, like the endpoint, and goes
when its namespace does. Deleting it makes the operator rotate the endpoint's secret into a new one, for
the same repository if the endpoint still exists.

`endpoint-id` tells a replaced endpoint from ours without a probe. `repository-id` pins the repository.

### Checking a credential

The operator sends an authenticated `GET /config` to the restic URL:

| Answer | Meaning |
|---|---|
| 200 | The credential works and the repository is initialised |
| 404 with `no such repository` in the body | The credential works, but the repository is gone from the account. Warning event; it's never recreated |
| Other 404 | The credential works; the repository isn't initialised yet |
| 401 with `WWW-Authenticate: Basic realm="restic"` | Possibly wrong |
| Anything else, including connection errors | Unknown |

A credential is wrong when at least three probes, made while the API lists the endpoint, found it
"possibly wrong", the first and the last at least a minute apart, and none since the first found it works.
Unknown answers neither count nor reset. The listener answers 401 to everything right after it starts, and
a second standalone replica can lag a rotation by a few seconds; a rejected cloud token gives 401 too, but
without the header.

Repeated 401s can also mean the restic URL leads to a different listener than the API, or a standalone
replica has stopped following changes. Rotating can't fix either, so rotations are bounded. The operator
rotates an endpoint at most once an hour, also when a Secret has no credential for it, so two things
fighting over a Secret can't rotate in a loop. A rotation whose answer is lost counts too, and the
credential known before it is forgotten, as it may no longer work. If the credential a rotation produced is itself shown to be
wrong, it stops rotating that endpoint, refuses, and leaves it to a human; restarting the operator clears
that. Neither limit survives a restart, so a crash-looping operator can rotate once per start.

## Configuration

The operator's configuration Secrets, and the Service it finds the standalone through, are in the operator's
namespace. With `--api-url` and `--restic-url` set, the standalone can run anywhere.

| Flag | Default | Purpose |
|---|---|---|
| `--cluster-name` | required | First part of every endpoint name |
| `--password-secret` | `volsync-futo-backups-password` | Secret in the operator's namespace whose `password` key is the repository password for every repository |
| `--api-key-secret` | `volsync-futo-backups-api-key` | Secret in the operator's namespace whose `api-key` key is the standalone's API key |
| `--service` | `futo-backups` | Service in the operator's namespace that exposes the standalone, with ports named `api` and `restic` |
| `--api-url` | from `--service` | Overrides the API's base URL |
| `--restic-url` | from `--service` | Overrides `RESTIC_REPOSITORY`. Must be `rest:http://` or `rest:https://` with no user or password: restic ignores `RESTIC_REST_USERNAME` and `RESTIC_REST_PASSWORD` when the URL has them, so every mover would use the same endpoint |
| `--resync-period` | `5m` | How often each Secret's credential is checked, and the longest wait before retrying a failure |
| `--create-hold-off` | `10m` | How long no repository is created after the operator starts, or for an endpoint name after a create whose outcome is unknown. Only lowered in tests |

The API key is required, and the standalone must require authentication. Only then is every call bound to
the account the key belongs to: an instance with `YUCCA_DISABLE_AUTH=true` accepts any caller, so a
misdirected URL could create repositories in another account.

The repository password is rejected if it's empty or has leading or trailing whitespace: restic uses
`RESTIC_PASSWORD` as is but trims passwords from files and commands, so a trailing newline works in the
cluster and fails an off-cluster restore.

The shared password is permanent. Existing Secrets keep the password they were written with, but a Secret
written after a change gets the new one, and restic can't open a repository initialised with the old one.
Changing it means adding the new password to every repository with `restic key add` first.

### Finding the standalone

Without overrides, both URLs come from the Service's TCP ports named `api` and `restic`. The API URL is
`http://<service>.<namespace>.svc:<api port>`, and the restic URL is
`rest:http://<service>.<namespace>.svc:<restic port>/`. The URL needs the full name because movers run in
other namespaces. `publicUrl` is ignored: it's for clients outside the cluster.

Before writing any Secret, the operator checks the restic URL with a request without credentials, which
must get a 401 with the restic realm. Every 10 seconds, the operator also checks its configuration and the
standalone in the background, and gives up on a check after 30 seconds. The readiness probe reports the last
result, so it fails while either isn't usable, with the reason in the log, and never waits on the standalone.

## Limits

- **A second ReplicationSource is detected, not prevented.** VolSync starts movers from the Secret alone, so
  once a Secret works, any ReplicationSource that names it can back up into the repository. The operator
  refuses to reconcile the Secret and emits Warning events on every ReplicationSource, but doesn't take the
  credential away from the one that was there first.
- **Concurrent initialisation.** restic checks for a config and then writes one, and FUTO Backups only makes
  the config write-once for append-only repositories. Two movers starting on the same new repository at the
  same moment can each write a key and a config. Usually restic then fails to open it, loudly. If one of
  them stalls between its check and its writes for longer than the other takes to initialise and back up,
  its config replaces one that a backup already depends on. A ReplicationDestination populating a PVC
  finishes before the ReplicationSource for that PVC can run, so the usual layout never starts two.
- **An interrupted initialisation can't be finished.** restic creates the repository's bucket, then writes a
  key and the config. michael answers 409 to the create when the bucket exists, and restic gives up, so a
  mover that dies between those steps leaves a repository no later mover can initialise. This needs a fix
  in michael, or the empty bucket removed by hand. The operator emits a Warning event when it can tell.
- **Some changes during one lookup aren't seen.** The lookup can miss a repository with our name if,
  during it, a repository is renamed to or from our name, or FUTO Backups fails to answer the full listing
  while someone deletes an endpoint or adds a backup registration of the instance for it. A lookup takes a
  fraction of a second, and a rename to our name just after it would leave two repositories with our name
  all the same; later lookups then find our endpoint by name.
- **An existing repository without snapshots restores nothing.** The operator doesn't look at snapshots. A
  restore-only Secret that finds an existing repository uses it, as VolSync would.
- **A genuinely new repository restores nothing.** When the lookup finds nothing and a ReplicationSource
  exists, the repository is new and its first restore is empty, as it should be for a new app. The lookup
  is what keeps that from happening to an app that had backups.

## Observability

- **Events** on the ReplicationSources and ReplicationDestinations that name a Secret: Warning
  `CreatingRepository` before a new repository is created, Normal `RepositoryAttached`, `EndpointRotated`
  and `CredentialCopied`, and Warning events for every refusal.
- **The Secret's `status` annotation**: `Ready`, or the reason for the last refusal. Only written when it
  changes.
- **Metrics**: counts of repositories created and attached, rotations and refusals by reason, and the
  number of managed Secrets by status.

## Implementation

Go with controller-runtime, laid out like [kupra](https://github.com/futo-org/kupra): tools pinned by mise,
an image built by ko, a Helm chart, and release-please.

- VolSync's API types come from `github.com/backube/volsync/api/v1alpha1`.
- The standalone's API client is small and hand-written; responses are decoded strictly enough that a
  missing field is an error rather than a zero value.
- The cache holds managed Secrets (by label), Secrets in the operator's namespace, ReplicationSources,
  ReplicationDestinations and the standalone's Service. Unmanaged Secrets are read uncached, only to check
  that a Secret about to be created isn't someone else's.
- A field index on `spec.restic.repository` finds the objects naming a Secret.
- The decision in step 6 is a pure function of the API's answers and the Secret, which is where most of the
  tests are.

### Tests

- **Unit tests**: naming, the step 6 decision, probe classification and Service port matching.
- **Integration tests** with envtest and a fake standalone that implements the endpoint API and the
  listener's authentication.
- **End-to-end tests** in kind: upstream VolSync, FUTO Backups' development stack (mock OIDC, yucca-api,
  michael, object storage) and a standalone on CloudNativePG, deployed from `example/`. They back up,
  prune and restore real data, and cover recovery after the Secrets or the standalone are lost, the
  operator restarts, a credential is rotated elsewhere, and FUTO Backups is down or can create repositories
  but not list them.
