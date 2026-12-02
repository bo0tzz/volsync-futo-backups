# Failure modes

The operator is in the critical path of every backup and every restore. The worst outcome is not an error:
it is **silently starting a blank repository**. The RD then logs "No eligible snapshots found", succeeds,
and the app comes up empty while its RS starts backing up the empty state. Everything below is ranked
against that.

Repository lookup order, referenced throughout:

1. An endpoint with our exact name exists on the instance → use it.
2. Exactly one repository in the account has our exact name, and no endpoint serves it → attach it by
   `repositoryId`.
3. Otherwise → create.

A repository ID pinned by annotation or recorded on the Secret short-circuits this: only that repository
is ever used, and nothing is created. [The design](design.md#reconciling-a-secret) has the full order.

Assumed setup: the standalone runs in-cluster on its own CNPG, and the cluster name lives in GitOps, so a
rebuild reapplies the same name.

## Invariants

1. **Create only on a complete "no".** Every lookup that could have found an existing repository must have
   answered successfully. Any error, timeout, 4xx/5xx or partial answer stops the reconcile.
2. **Never degrade a Secret on error.** No blanking, no deleting, no half-written Secrets. The operator is
   not in the data path: if it or the API is down, existing Secrets keep backups running.
3. **A credential is bad only on positive proof**, never because a check failed to answer.
4. **One identity ↔ one repository ↔ at most one writer.** Naming is injective; once a Secret has a
   repository, it never moves to another one by itself; one RS per endpoint.
5. **Creating a repository is loud**: a Warning Event on every referencing RS/RD before the call, and a
   metric.
6. **`RESTIC_PASSWORD` is never changed in an existing Secret.**
7. **Endpoints are never deleted.** Step 1 is the strongest identity we have; deleting it pushes us onto
   step 2.

## Identity and naming

| Scenario | Outcome without a guard | Guard |
|---|---|---|
| `media` + `foo-bar` vs `media-foo` + `bar` | Both become `cluster-media-foo-bar`: two apps share one repository | Separate with `_`, which endpoint names allow and Kubernetes names can't contain: `clusterfuck_media_foo-bar`. The cluster name must not contain `_` either |
| `.` in a Secret name, or the name exceeds 63 characters | Not a valid endpoint name; naive mapping collides | Map and truncate only when needed, then append `__<hash of the raw identity>`. Unchanged names never contain `__`, and the suffix survives truncation, so a changed name can't equal an unchanged one |
| Secret renamed, or app moved to another namespace | New identity → blank repository | Volsync treats the Secret as the repository, so this is consistent, but surprising. Optional name-override annotation; the create is loud |
| Two clusters on one account with the same cluster name | Step 2 attaches cluster B to cluster A's repositories: `/repositories` only hides repositories served by *this* instance | Cluster name required, no default, unique per account |

## Lookup and create

| Scenario | Outcome without a guard | Guard |
|---|---|---|
| API error, timeout, 502, or 400 "not connected" during a lookup | Read as "not found" → create | Invariant 1 |
| Create times out after the server did it | Retry, or worse, a retry under another name; the new repository then looks like an ordinary existing one | Retry with the same name → 409 → step 1 → rotate. The `CreatingRepository` Warning was emitted before the call. For 10 minutes after a create with an unknown outcome, only look for its result: with several standalone replicas a retry could create a second repository. That isn't remembered across a restart, so nothing is created in the operator's first 10 minutes |
| Create returns 409 because the repository is already served under another name | Endless retries | Find the endpoint serving the repository; refuse |
| Endpoint deleted, repository renamed, Secret still there | Step 2 misses it → blank, and the Secret's recorded repository is overwritten | The Secret's `repository-id` acts as a pin: attach only that repository, never create |
| Attached or existing repository is append-only | `forget` and prune fail on every RS run | Refuse when an RS names the Secret, before rotating, copying or attaching anything; restores are fine |
| Server created the cloud repository, then failed to insert the endpoint row | Orphan repository with our name | Step 2 attaches it |
| Repository renamed in the FUTO web app (`PATCH /repositories/:id`) and the endpoint is gone | Step 2 misses it → blank | Invariant 7 keeps step 1 alive; optional `repositoryId` pin |
| Repository served by an endpoint under another name (e.g. a hand-made "restore-x" for grabbing files on a laptop) | Hidden from `/repositories` → blank, or an empty orphan with our name attached instead | Before attaching by name or creating, list every repository with `GET /repository`, which includes served ones. A served repository with our name vetoes the create and makes attaching by name ambiguous |
| `GET /repository` hits a FUTO Backups error after `/repositories` succeeded | The standalone logs the error and answers with only its own backups, from its database and possibly under old names, so a served repository with our name vanishes → blank | The listing only counts if no repository in it is offline, it includes every attachable repository, and it isn't empty while the instance has endpoints; otherwise refuse |
| The instance has another backend, such as a local directory, whose repositories share an ID or our name with the account's | A local repository stands in for a missing cloud one, or vetoes a name it doesn't hold | Only repositories on the cloud backend count |
| A repository is both served by an endpoint and imported again as the instance's own backup | Listed under the instance's own ID, so the endpoint's repository looks missing and every lookup refuses | An online repository proves the listing is whole; endpoints' repository IDs aren't looked up in it |
| Someone attaches our repository under another endpoint name while we look | It vanishes from `/repositories` after we listed endpoints; if `GET /repository` then fails too → blank | After `GET /repository`, list the attachable repositories and then the endpoints again; refuse if either changed. If someone also deletes an endpoint or adds a backup registration for it during the lookup, or renames a repository to or from our name, it can still be missed |
| The instance's own backup registration for a repository with our name is removed while we look | Hidden from the first `/repositories` as the instance's backup, then missing from a failed `GET /repository` → blank | List the attachable repositories again after `GET /repository`; refuse if they changed |
| An attachable repository with our name is renamed between `/repositories` and `GET /repository`, and a served one has our name | The name count still says one → the wrong, possibly empty repository is attached | Attach by name only if the single repository with our name in the full list is the candidate itself |
| Two or more repositories with our exact name | Arbitrary pick | Refuse and emit an Event |
| Only RDs reference the Secret (restore-only) | Blank repository restored into a PVC | RD-only never creates; attach or rotate only. This can't deadlock a new app: the RS object exists even while it waits on the PVC |
| Repository deleted from the account while our endpoint still points at it | Movers fail (restic-proxy answers 404); a "helpful" recreate would make it blank | Never recreate automatically. An authenticated `GET /config` returning "no such repository" → Event. A pinned repository that 404s on attach → refuse |

## Credentials

| Scenario | Outcome without a guard | Guard |
|---|---|---|
| Secret missing or incomplete, and the endpoint exists | No credential | Rotate; we're the only holder. Within an hour of the last rotation, wait |
| Something else keeps rewriting our Secret (another controller, a GitOps tool) | Rotation on every pass | At most one rotation per endpoint per hour, whatever the reason |
| Crash between create/rotate and writing the Secret | The plaintext, returned only once, is lost | Next reconcile rotates. Converges |
| Rotate returns 503 ("saved, but the listener is offline"), or its answer is lost | The rotation may have happened; the new secret was never returned | Treat it as lost, and forget the credential known before it. It counts towards the hourly limit, so repeatedly lost answers can't rotate in a loop |
| A Secret on an endpoint is reconciled before the cache shows another Secret just written for it | It finds no credential to copy and rotates, breaking the Secret just written | Keep the latest credential for each endpoint in memory, after the write too |
| A 401 from 22677 that isn't about our secret: the listener serves for a moment before it has loaded its endpoint table, a second standalone replica can lag a rotation by seconds, and a rejected cloud token also comes back as 401 | Needless rotations | Rotate only on a 401 that carries `WWW-Authenticate: Basic realm="restic"` (a rejected cloud token doesn't), for an endpoint the API lists, and only after three rejections, the first and the last a minute apart, with no success in between. A false positive costs one unnecessary rotation |
| The restic URL leads to a different listener than the API (explicit URLs pointing at two instances) | Every rotation is rejected too: a rotation storm | At most one rotation per endpoint per hour. If a rotation's own credential is rejected too, stop every rotation of that endpoint and refuse |
| `--restic-url` copied from an endpoint's full URL, with its name and secret in it | restic ignores `RESTIC_REST_*` when the URL has credentials: every mover uses that one endpoint | Reject a restic URL with a user or password |
| Writing the Secret fails after a rotation (conflict) | Another rotation, then another | Retry the write with the credential held in memory; a write failure never rotates |
| Two Secrets claim one endpoint (override annotation across namespaces, migrations) | Rotation ping-pong | Before rotating, copy the secret from another managed Secret for the same endpoint. One Secret reconciles at a time, so two can't rotate concurrently. Still at most one RS |
| Someone rotates in the UI, or CNPG point-in-time recovery lands before our last rotation | Our Secret is stale | Probe → rotate |

## Password

| Scenario | Outcome without a guard | Guard |
|---|---|---|
| Password Secret missing or empty at startup (ESO not synced yet) | Repositories initialised with an empty password | Refuse to reconcile |
| Password value has leading or trailing whitespace (typically a trailing newline from `--from-file` or a templated value) | restic uses `RESTIC_PASSWORD` verbatim but trims `--password-file` and `--password-command`. Everything works in-cluster; an off-cluster restore with a password file or `op read` fails with "wrong password" | Reject passwords with surrounding whitespace |
| Wrong value synced (wrong vault item) | New repositories encrypted with a password you don't have. Silent until a restore | Accepted risk for now; an expected-fingerprint check was considered and skipped |
| Shared password changed | Every existing repository fails with "wrong password" | Invariant 6: existing Secrets keep their password, with a Warning event. A Secret written later, for example after it was lost, gets the new password and fails loudly. The password is documented as permanent; changing it means `restic key add` on every repository first |

## Volsync

| Scenario | Outcome without a guard | Guard |
|---|---|---|
| Two RSs reference one Secret | Both back up as host `volsync` from the same path: interleaved snapshots, `forget` across both, restore picks whichever is newest | Detected, not prevented: VolSync starts movers from the Secret alone. Refuse to reconcile and emit Warning events on every RS. Same as VolSync with any repository Secret |
| An RS opts out, but its managed Secret keeps working, and another RS opts in on the same endpoint name | Two writers | Count RSs naming a managed Secret that holds the endpoint's credential as writers, opted in or not |
| Two movers initialise the same new repository at once | Each writes a key and a config; restic can't open the result | Usually loud. A mover stalled between its check and its writes can replace a config a backup already depends on. A populating RD finishes before the RS for that PVC runs, so the usual layout never starts two. Same as restic on any backend |
| A mover dies after restic created the bucket but before it wrote the config | michael answers 409 to every later create, so no mover can initialise the repository | Needs a fix in michael, or the empty bucket removed by hand. Warning event when the operator can tell |
| RD reconciles before the Secret exists | The PVC waits | Nothing needed; volsync retries |
| A Secret with that name exists without our label (kopia leftover, hand-made) | Clobbered | Refuse to touch it |
| Someone edits our Secret | Drift | Reconcile it back, except for invariant 6 |
| Annotation removed | — | Stop managing; leave the Secret and the endpoint |
| RS and RD reconcile concurrently | Duplicate creates or rotations | Key the work queue on the Secret; one reconcile at a time; leader election |

## Standalone and platform

| Scenario | Outcome without a guard | Guard |
|---|---|---|
| Standalone down or restarting | — | Back off; Secrets untouched; movers fail until it's back |
| Instance not connected, or connected to a different account | Creates in the wrong account | API keys are bound to the account → 401 → stop |
| Instance runs with `YUCCA_DISABLE_AUTH=true` | Accepts any caller, so a misdirected URL creates in whatever account it's connected to | Require an API key, and refuse an instance whose onboarding status says `requiresAuthentication: false` |
| Endpoints disabled (`enabled: false`) or listener down (`port` absent) | Secrets pointing at nothing | Don't write or rotate |
| Backend falsely says the config is absent → volsync runs `restic init` on a live repository | Overwritten config | Checked in michael: `HEAD config` answers infra failures with 5xx, only real absence with 404. restic-proxy answers 404 for a repository missing from the account, which makes restic try `init`; creating it fails the same way |
| Standalone upgrade changes the API | Misparsed responses read as "empty" | Build against 1.30; test against released images; decoding is strict on the fields we rely on |
| Discovered endpoint URL is wrong (wrong Service port, wrong namespace) | Every Secret points at nothing | Before writing Secrets, send an unauthenticated request to the URL and expect 401 with `Basic realm="restic"` |
| All schedules at 03:00 | Every mover's data goes through one pod | Operational, not correctness |
