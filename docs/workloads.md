# Workloads

## Discovery: label your workloads

The simplest way to use Deities. Instead of listing every workload in `config.toml`, put a label on the
Deployment, StatefulSet or DaemonSet itself. Deities reads the images from its pod template:

```yaml
apiVersion: apps/v1
kind: Deployment
metadata:
  name: myapp
  labels:
    deities.io/watch: "true" # opt in
  annotations:
    deities.io/containers: "app" # optional: only this container (default: all)
spec:
  template:
    spec:
      containers:
        - name: app
          image: myorg/myapp:stable # Deities reads this
          imagePullPolicy: Always
```

Registries that need credentials are taken from `controller.registries` in the configuration or, failing that,
from the workload's own `imagePullSecrets` (this needs `rbac.readPullSecrets: true` in the Helm chart). Containers
pinned to a digest (`image@sha256:...`) are ignored, since they can never change.

Discovery is on by default (`controller.discovery.enabled`) and can be limited to some namespaces
(`controller.discovery.namespaces`). It works alongside the static `images`/`deployments` lists; a container that
is in both is watched once, as configured.

Anyone who can label a workload can opt it in, and Deities then updates it with its own permissions: with
`rbac.clusterWide: true` it may update Deployments, StatefulSets and DaemonSets in every namespace. A discovered
workload whose image is on a registry in `controller.registries` is checked with those credentials, so the digests
and tags of that registry reach every namespace that discovery covers. When the namespaces do not trust each
other, limit `controller.discovery.namespaces`, or keep credentials out of `controller.registries` and let each
workload bring its own `imagePullSecrets`.

| Annotation               | Meaning                                                                          |
| ------------------------ | -------------------------------------------------------------------------------- |
| `deities.io/containers`  | Comma-separated container names to watch. Default: every container.              |
| `deities.io/semver`      | Constraint such as `^1.2`; Deities moves the image to the newest matching tag.   |
| `deities.io/tag-pattern` | Regular expression that the tags considered must match.                          |
| `deities.io/dry-run`     | `"true"` to only report what would happen, for this workload.                    |
| `deities.io/rollback`    | `"true"` / `"false"` to override `controller.rollback` for this workload.        |

An annotation that cannot be parsed makes Deities ignore that workload and say why in the log.

### Following versions with semver

```yaml
metadata:
  labels:
    deities.io/watch: "true"
  annotations:
    deities.io/semver: "~1.2" # >=1.2.0 <1.3.0
    deities.io/tag-pattern: '^\d+\.\d+\.\d+$' # ignore 1.2.3-alpine and friends
spec:
  template:
    spec:
      containers:
        - name: app
          image: ghcr.io/me/app:1.2.0
```

Each cycle Deities lists the tags of the repository and, when a newer one satisfies the constraint, changes the
container's image (`ghcr.io/me/app:1.2.0` → `ghcr.io/me/app:1.2.7`). Kubernetes rolls the workload out by itself.

- Constraints: `^1.2`, `~1.2.3`, `1.x`, `1.2`, `>=1.0, <2.0`, `!=1.5.0`, and alternatives with `||`.
  Pre-releases (`1.3.0-rc.1`) are only considered if the constraint itself names one.
- It never **downgrades**: if the workload already runs something newer than the constraint allows, it is left alone.
- Without `semver`, `tag-pattern` alone picks the greatest matching tag, which suits date-like tags
  (`release-20261231`).
- A tag that fails to roll out can be reverted automatically; see [Rollouts](operations.md#rollouts-rollback-and-dry-run).

## What a workload needs

### ImagePullPolicy Requirement

All workloads managed by Deities **must** have `imagePullPolicy: Always`. This ensures that when the deployment is updated with a new digest, Kubernetes will pull the latest image from the registry.

```yaml
spec:
  containers:
    - name: myapp
      image: myapp:latest
      imagePullPolicy: Always # REQUIRED
```

Without `imagePullPolicy: Always` a restart would only start the cached image again. Deities therefore skips such
a workload and logs a warning, rather than restarting it on every cycle.

### Digest-based Updates

Deities uses image digests (SHA256 hashes) rather than tags to detect updates. This means:

- Even if a tag like `latest` is reused, Deities will detect the new image
- Updates are based on actual image content changes, not tag changes
- A workload is restarted (like `kubectl rollout restart`) when the digest its pods run differs from the registry's,
  and only once per digest
