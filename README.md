# volsync-futo-backups

volsync-futo-backups gives [VolSync](https://volsync.readthedocs.io)'s restic movers repositories in
[FUTO Backups](https://futo.org). For each opted-in ReplicationSource or ReplicationDestination, it gets a
restic endpoint from the FUTO Backups standalone container running in the cluster, creating a repository or
picking up the existing one, and writes the restic Secret VolSync reads.

How it decides, and why, is in the [design](docs/design.md) and the [failure modes](docs/failure-modes.md) it
guards against.

## Requirements

- Upstream VolSync 0.17 or later.
- The FUTO Backups standalone container, 1.30 or later, in the cluster, connected to a FUTO Backups account,
  with restic endpoints enabled and authentication required. Run it on its own database, such as a
  CloudNativePG cluster with its own backups: after a disaster, the database restores first, the
  standalone comes back with its endpoints, and the volumes restore from those.
- A Service in front of the standalone, named `futo-backups` by default, in the namespace the operator is
  installed in, with ports for the API (22676) and the restic endpoint listener.

## Installing

Create two Secrets in the operator's namespace:

```sh
kubectl create secret generic volsync-futo-backups-api-key --from-literal=api-key=fbk_...
kubectl create secret generic volsync-futo-backups-password --from-literal=password='...'
```

The API key comes from the standalone's settings. The password encrypts every repository. Keep a copy
outside the cluster: it's all you need, with the FUTO Backups account, to restore without the cluster. It
can't have leading or trailing whitespace, and it can't be changed later without `restic key add` on every
repository first.

Then install the chart from `oci://ghcr.io/bo0tzz/charts/volsync-futo-backups`, in the same namespace:

```sh
helm install volsync-futo-backups oci://ghcr.io/bo0tzz/charts/volsync-futo-backups \
  --namespace futo-backups --set clusterName=home
```

`clusterName` starts every endpoint name. It must be unique among the clusters using one FUTO Backups
account, and stay the same when the cluster is rebuilt, so keep it in GitOps with the rest of the install.
[values.yaml](charts/volsync-futo-backups/values.yaml) has the other settings.

## Using it

Annotate the ReplicationSource and ReplicationDestination, and name a Secret that doesn't exist yet:

```yaml
apiVersion: volsync.backube/v1alpha1
kind: ReplicationSource
metadata:
  name: immich
  annotations:
    volsync-futo-backups.bo0tzz.me/enabled: "true"
spec:
  sourcePVC: immich
  trigger:
    schedule: "0 3 * * *"
  restic:
    repository: immich-restic
    copyMethod: Snapshot
    pruneIntervalDays: 7
    retain:
      daily: 7
```

The operator creates `immich-restic`. Objects that name the same Secret share its repository, which is
named `<cluster>_<namespace>_<secret>`, such as `home_immich_immich-restic`. A Secret that only
ReplicationDestinations name never gets a new repository: a restore waits for an existing one rather than
restoring nothing.

| Annotation | Effect |
|---|---|
| `volsync-futo-backups.bo0tzz.me/enabled: "true"` | Opts the object in |
| `volsync-futo-backups.bo0tzz.me/endpoint-name` | Uses this endpoint name instead, for example to keep a repository when an app moves namespace |
| `volsync-futo-backups.bo0tzz.me/repository-id` | Only ever uses this repository |

VolSync doesn't notice the Secret appear, and retries less and less often until it does, so the first sync
can start up to about 16 minutes after the Secret is written. Changing the object's trigger starts it at once.

The Secret's `volsync-futo-backups.bo0tzz.me/status` annotation is `Ready`, or why it isn't. Warning events
on the ReplicationSources and ReplicationDestinations say the same, and announce every new repository before
it's created.

## Restoring without the cluster

Every repository is a plain restic repository. With an endpoint for it, from the standalone or the FUTO
Backups app, and the password:

```sh
export RESTIC_REPOSITORY=rest:https://<endpoint URL>/ RESTIC_PASSWORD='...'
export RESTIC_REST_USERNAME=<endpoint name> RESTIC_REST_PASSWORD=<endpoint secret>
restic snapshots
```

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md).
