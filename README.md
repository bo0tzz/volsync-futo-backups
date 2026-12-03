# volsync-futo-backups

A Kubernetes operator that stores [VolSync](https://volsync.readthedocs.io) restic backups in
[FUTO Backups](https://futo.org).

When a ReplicationSource or ReplicationDestination opts in, the operator creates a restic endpoint for it on a
FUTO Backups standalone container, and writes the restic Secret that VolSync uses. If a repository for that
Secret already exists, the endpoint serves it. If none exists, the operator creates one, but only when a
ReplicationSource uses the Secret.

The [design](docs/design.md) explains how the operator decides what to do, and the
[failure modes](docs/failure-modes.md) list what it protects against.

## Requirements

- Upstream VolSync 0.17 or later.
- The [FUTO Backups standalone container](https://docs.futo.cloud/getting-started/standalone) 1.30 or later,
  connected to a FUTO Backups account. Restic endpoints and sign-in must be enabled, which they are by default.
- The operator must be able to reach the standalone's API, and VolSync's movers must be able to reach its
  [restic endpoints](https://docs.futo.cloud/guides/restic-endpoints). The standalone serves them on ports
  22676 and 22677. [Finding the standalone](#finding-the-standalone) explains how the operator gets their
  URLs.

## Installation

### 1. Run the standalone

Run the standalone on a separate database with its own backups, such as a
[CloudNativePG](https://cloudnative-pg.io) cluster. After a disaster, you restore that database first, and the
standalone comes back with its endpoints, connected to your account.

[example/](example) has manifests for this setup: a CloudNativePG cluster, the standalone's Deployment with a
volume for its logs, and its Service. The end-to-end tests deploy the same manifests. The example doesn't
configure backups for the database, so add them for your storage. Deploy it in the namespace you will install
the operator in, or see [finding the standalone](#finding-the-standalone) to run it elsewhere.

Open the standalone's web app, connect it to your FUTO Backups account, and create an
[API key](https://docs.futo.cloud/guides/api-keys) under **Configure**. Do this right after deploying. Until an
account is connected, the API has no authentication, so anything that can reach the Service can configure it.

### 2. Create the Secrets

Create these Secrets in the operator's namespace:

| Secret | Key | Value |
|---|---|---|
| `volsync-futo-backups-api-key` | `api-key` | The standalone's API key |
| `volsync-futo-backups-password` | `password` | The restic password for all repositories. Read [the restic password](#the-restic-password) first. |

### 3. Install the chart

The chart is `oci://ghcr.io/bo0tzz/charts/volsync-futo-backups`. Install it in the same namespace, with
`clusterName` set:

```yaml
clusterName: home
```

Endpoint names start with `clusterName`, unless an annotation overrides them. Each cluster that uses the same
FUTO Backups account needs a different one. Keep it the same when you rebuild the cluster, so the operator
finds the existing repositories. [values.yaml](charts/volsync-futo-backups/values.yaml) lists
the other settings.

## The restic password

> [!CAUTION]
> The restic password is the only way to decrypt your backups. FUTO never sees it and can't recover it. If
> you lose it, your backups are lost.

restic encrypts each repository with this password before any data leaves the cluster. Store a copy outside
the cluster, for example in a password manager or on paper. A password manager that runs in the same cluster
doesn't count, and neither does a copy in Git that is encrypted with a key only the cluster has.

Every repository keeps the password it was created with, so pick it once and don't change it. It can't start
or end with whitespace.

## Finding the standalone

The operator needs two URLs: the standalone's API URL, and the `RESTIC_REPOSITORY` URL that movers use to
reach its restic endpoints. You can set both in the chart values, for example when the standalone runs outside
the cluster. The standalone only serves plain HTTP, so outside the cluster put a reverse proxy with TLS in
front of it, and use the proxy's URLs:

```yaml
apiUrl: https://futo-backups.example.com
resticUrl: rest:https://restic.example.com/
```

If a URL isn't set, the operator looks for a Service named `futo-backups` in its own namespace. Set `service`
to use another name. It uses the Service's TCP port named `api` for the API URL, and the one named `restic`
for the restic URL, with the Service's cluster DNS name as the host. With the ports in the example, the URLs
are `http://futo-backups.<namespace>.svc:22676` and `rest:http://futo-backups.<namespace>.svc:22677/`.

## Usage

Add the `volsync-futo-backups.bo0tzz.me/enabled: "true"` annotation to a ReplicationSource or
ReplicationDestination, and set `spec.restic.repository` to the name of a Secret that doesn't exist yet. The
operator creates that Secret.

```yaml
apiVersion: volsync.backube/v1alpha1
kind: ReplicationSource
metadata:
  name: paperless
  namespace: documents
  annotations:
    volsync-futo-backups.bo0tzz.me/enabled: "true"
spec:
  sourcePVC: paperless-data
  trigger:
    schedule: "0 3 * * *"
  restic:
    repository: paperless-restic
    copyMethod: Snapshot
    pruneIntervalDays: 7
    retain:
      daily: 7
```

The repository is named `<cluster>_<namespace>_<secret>` by default, in this case
`home_documents_paperless-restic`. Long names and names with dots are shortened and get a hash suffix; the
[design](docs/design.md#identity) has the exact rules. All objects that use the same Secret share its
repository.

A Secret that only ReplicationDestinations use never gets a new repository. The restore waits for an existing
one instead of restoring nothing.

| Annotation | Effect |
|---|---|
| `volsync-futo-backups.bo0tzz.me/enabled: "true"` | Opts the object in. |
| `volsync-futo-backups.bo0tzz.me/endpoint-name` | Overrides the endpoint name. Use it to keep a repository when an app moves to another namespace. |
| `volsync-futo-backups.bo0tzz.me/repository-id` | Uses only this repository. The operator never creates a repository for the Secret, and won't use an endpoint that serves a different one. |

The Secret's `volsync-futo-backups.bo0tzz.me/status` annotation shows the last decision the operator recorded:
`Ready`, `RepositoryGone`, or the reason it refused to act. Refusals and other problems with a Secret are also
recorded as Warning events on the ReplicationSources and ReplicationDestinations that use it. The operator
also records a Warning event before it creates each new repository. Other errors, such as the standalone
being unreachable, are only logged and retried, and don't change the annotation.

VolSync doesn't watch for the Secret to appear. It retries with a growing backoff, so the first sync can start
up to about 16 minutes after the operator writes the Secret. To start it right away, change the object's
trigger.

## Disaster recovery

To get your volumes back after losing the cluster, you need:

- the FUTO Backups account,
- the restic password,
- the backups of the standalone's database,
- your manifests, with the same `clusterName`,
- the API key. The standalone only stores a hash of it, so keep the key itself with your other secrets, or
  sign in to the restored standalone and create a new one.

Restore in this order:

1. The standalone's database, from its backups, and then the standalone. It starts with its endpoints,
   connected to your account.
2. The operator's two Secrets: the restic password, and the API key you kept or a new one from the restored
   standalone.
3. The operator, and your ReplicationSources and ReplicationDestinations. The operator writes the restic
   Secrets again, and the ReplicationDestinations restore the volumes.

If the database can't be restored, connect a new standalone to the same account and put a new API key in the
API key Secret. The operator finds each repository by its endpoint name, so the restores still work.

### Restoring without the cluster

Each repository is a normal restic repository. To use one without the operator,
[create an endpoint for it](https://docs.futo.cloud/guides/restic-endpoints#serve-an-existing-repository) in
a standalone connected to the account. Then run restic with the endpoint's credentials and the restic
password:

```sh
export RESTIC_REPOSITORY=rest:http://<standalone>:22677/ RESTIC_PASSWORD='...'
export RESTIC_REST_USERNAME=<endpoint name> RESTIC_REST_PASSWORD=<endpoint secret>
restic snapshots
```

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md).
