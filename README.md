<div align="center">
<h1>Deities</h1>
<h6>Kubernetes Image Update Controller</h6>
<img src="./.github/assets/banner.jpg" alt="banner" height="500px" />
</div>
<div align="center">
  <img alt="GitHub Actions Workflow Status" src="https://img.shields.io/github/actions/workflow/status/1995parham/deities/ci.yml?style=for-the-badge&logo=github">
  <img alt="GitHub Tag" src="https://img.shields.io/github/v/tag/1995parham/deities?sort=semver&style=for-the-badge&logo=github">
  <img alt="GitHub go.mod Go version" src="https://img.shields.io/github/go-mod/go-version/1995parham/deities?style=for-the-badge&logo=go">
</div>

## Introduction

Deities is a Go application that monitors Docker registries for image updates and automatically triggers rollouts of Kubernetes deployments when new images are pushed. It uses image digests (not tags) to detect updates, ensuring accurate change detection even when tags are reused.

## Features

- 🔍 **Digest-based monitoring** - Uses image digests instead of tags for accurate update detection
- 🔄 **Automatic rollouts** - Triggers Kubernetes deployment rollouts when new images are detected
- 🐳 **Multi-registry support** - Works with Docker Hub, GCR, ECR, and other Docker registries
- 🔐 **Authentication support** - Supports private registries with username/password authentication
- ⏱️ **Configurable intervals** - Set custom check intervals for monitoring
- 📊 **Colorful logging** - Beautiful, structured logging with pterm integration
- 🎨 **Pretty output** - Colorful ASCII logo and well-formatted logs
- 🏗️ **Clean architecture** - Built with Uber's fx dependency injection framework
- 🔧 **Environment variables** - Override configuration via environment variables
- 🏷️ **Discovery** - Label a workload `deities.io/watch: "true"` and Deities finds its images itself, no `config.toml` entry needed
- 🧱 **Deployments, StatefulSets and DaemonSets**
- 🔢 **Semver tracking** - Move a workload to the newest tag matching `^1.2`, `~1.2.3`, a regex, ...
- ⚡ **Webhooks** - Docker Hub, Harbor, GitHub Packages or any HTTP client can trigger an immediate check
- 📣 **Notifications** - Slack, Telegram or a generic webhook
- 📈 **Prometheus metrics** and `/healthz`, `/readyz` probes
- 🛡️ **Rollout watching, rollback and dry-run**
- 💾 **Persistent state** in a file or a ConfigMap

## Requirements

- Go 1.27 or later
- Access to Kubernetes cluster (in-cluster or via kubeconfig)
- Workloads must have `imagePullPolicy: Always` (workloads that track tags with `deities.io/semver` are exempt)

## Installation

### Build from source

```bash
git clone https://github.com/parham/deities.git
cd deities
go mod download
go build -o deities .
```

### Install dependencies

```bash
go mod download
```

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
- A tag that fails to roll out can be reverted automatically; see [Rollouts](#rollouts-rollback-and-dry-run).

## Webhooks

Polling every few minutes is a fine default, but a registry can tell Deities about a push the moment it happens.
Give Deities a secret token and it serves `POST /webhook`:

```bash
kubectl create secret generic deities-webhook --from-literal=token="$(openssl rand -hex 24)"
```

```yaml
# values.yaml
webhook:
  tokenSecretRef:
    name: deities-webhook
```

Point the registry's webhook at `https://deities.example.com/webhook?token=<token>`. The token may also be sent as
`Authorization: Bearer <token>` or `X-Deities-Token: <token>`. The webhook is **off** while no token is configured.
Proxies and access logs can record a token in the URL, so prefer a header when the registry can send one.

Docker Hub, Harbor and GitHub Packages (`package` events) payloads are understood, as is a plain
`{"repository": "myorg/myapp", "tag": "stable"}` or `{"image": "ghcr.io/me/app:v1"}` from your own CI. Only images
in that repository are checked. Anything else that is valid JSON checks everything. The call returns `202`
immediately; the check runs in the background, serialised with the regular polling.

Deities itself does not terminate TLS; expose the Service (`service.enabled`) through your Ingress.

## Notifications

```toml
[[notify.channels]]
type = "slack"
url = "${SLACK_WEBHOOK_URL}"

[[notify.channels]]
type = "telegram"
token = "${TELEGRAM_TOKEN}"
chat_id = "-1001234567890"
events = ["restarted", "rollout_failed", "rolled_back"] # default: all

[[notify.channels]]
type = "webhook" # POSTs the event as JSON, plus a human-readable "message"
url = "https://example.com/hooks/deities"
```

Events: `restarted`, `tag_updated`, `rollout_succeeded`, `rollout_failed`, `rolled_back`, `failed`. `${VAR}` is
expanded from the environment, so secrets can come from `extraEnv` instead of the ConfigMap. A channel that is down
is logged and never delays or blocks the others, or the controller.

## Rollouts, rollback and dry-run

- `controller.wait_rollout` (default `true`): after Deities restarts or updates a workload it follows the rollout in
  the background and reports whether it completed within `controller.rollout_timeout` (default `10m`) via the log,
  metrics and notifications.
- A digest that has been acted on is remembered, so a rollout that is slow or stuck is **never restarted again for
  the same digest**. A workload that is mid-rollout is skipped.
- `controller.rollback` (or `deities.io/rollback`): when a *tag update* fails to roll out, put the previous image
  back and never choose that tag again. A restart for a new digest of the *same* tag cannot be rolled back,
  because the previous image is no longer what the tag points to; it is only reported.
- `controller.dry_run` (or `deities.io/dry-run`): log and notify what would be restarted or updated, and do
  nothing. Good for trying Deities on a real cluster.

## Metrics and health

Served on `server.address` (default `:8080`):

| Endpoint        | Purpose                                                               |
| --------------- | --------------------------------------------------------------------- |
| `GET /healthz`  | Liveness.                                                             |
| `GET /readyz`   | Readiness: `200` once the first check cycle has completed.            |
| `GET /metrics`  | Prometheus text format.                                               |

`deities_checks_total{result}`, `deities_check_duration_seconds`, `deities_last_check_timestamp_seconds`,
`deities_watched_containers`, `deities_registry_errors_total{registry}`,
`deities_restarts_total{kind,namespace,workload}`, `deities_tag_updates_total{...}`, `deities_rollouts_total{result}`,
`deities_rollbacks_total{...}`, `deities_webhook_requests_total{result}`.

The Helm chart can create a `ServiceMonitor` (`metrics.serviceMonitor.enabled`). Set `server.address = ""` to turn
the server off.

## State

By default Deities forgets what it has seen when it restarts, which is safe but can mean one redundant check. Keep
it with:

```toml
[state]
backend = "configmap" # memory (default) | file | configmap
namespace = "deities-system"
name = "deities-state"
# backend = "file", path = "/var/lib/deities/state.json"
```

The Helm chart grants the ConfigMap access for you when `config.state.backend` is `configmap`.

## Configuration

Create a `config.toml` file with your repositories and deployments:

```toml
# Logger configuration
[logger]
level = "info"  # Options: debug, info, warn, error

# Kubernetes configuration
[k8s]
kubeconfig = "$HOME/.kube/config"  # Path to kubeconfig (empty for in-cluster config)

# Controller configuration
[controller]
check_interval = "5m"  # How often to check for image updates

# Registries configuration (define registry addresses and authentication)
[[controller.registries]]
name = "https://registry-1.docker.io"  # Docker Hub

[[controller.registries]]
name = "https://gcr.io"
[controller.registries.auth]
username = "_json_key"
password = "${GCR_JSON_KEY}"

# Images to monitor (each image references a registry)
[[controller.images]]
name = "nginx"
registry = "https://registry-1.docker.io"
tag = "latest"

[[controller.images]]
name = "nginx"
registry = "https://registry-1.docker.io"
tag = "stable"

[[controller.images]]
name = "myorg/myapp"
registry = "https://registry-1.docker.io"
tag = "stable"

# Deployments to manage
[[controller.deployments]]
name = "nginx-deployment"
namespace = "default"
container = "nginx"
image = "nginx"

[[controller.deployments]]
name = "myapp-deployment"
namespace = "production"
container = "app"
image = "myorg/myapp"
```

### Configuration Options

#### Logger Settings (`[logger]`)

- `level`: Log level (options: "debug", "info", "warn", "error")

#### Kubernetes Settings (`[k8s]`)

- `kubeconfig`: Path to kubeconfig file (leave empty for in-cluster config)

#### Controller Settings (`[controller]`)

- `check_interval`: How often to check for updates (e.g., "5m", "1h", "30s")
- `dry_run`: Only report what would be restarted or updated (default: `false`)
- `wait_rollout`: Follow rollouts that Deities starts (default: `true`)
- `rollout_timeout`: How long to wait for them (default: `"10m"`)
- `rollback`: Revert tag updates whose rollout fails (default: `false`)
- `discovery.enabled`: Watch workloads labelled `deities.io/watch: "true"` (default: `true`)
- `discovery.namespaces`: Limit discovery to these namespaces (default: all)

#### Server (`[server]`), State (`[state]`) and Notifications (`[[notify.channels]]`)

- `server.address`: Where to serve probes, metrics and the webhook (default: `":8080"`, empty disables)
- `server.webhook_token`: Enables `POST /webhook` (default: empty, webhook off)
- `state.backend`: `memory` (default), `file` or `configmap`; `state.path`, `state.namespace`, `state.name` configure them
- `notify.channels`: see [Notifications](#notifications)

#### Registries (`[[controller.registries]]`)

- `name`: Registry address (e.g., "https://registry-1.docker.io" for Docker Hub)
- `auth`: Optional authentication credentials
  - `username`: Registry username
  - `password`: Registry password

#### Images (`[[controller.images]]`)

- `name`: Image name (for Docker Hub, omit "library/" prefix for official images)
- `registry`: Reference to a registry defined in `[[controller.registries]]`
- `tag`: Image tag to monitor (e.g., "latest", "stable")

#### Deployments (`[[controller.deployments]]`)

- `kind`: `Deployment` (default), `StatefulSet` or `DaemonSet`
- `name`: Workload name in Kubernetes
- `namespace`: Kubernetes namespace
- `container`: Container name within the workload
- `image`: The image repository to match against `[[controller.images]]`, e.g. `nginx` or `ghcr.io/me/app`. It has to
  name the **same repository**: `nginx` no longer matches `nginx-exporter`, as it did when this was a prefix match.

### Environment Variables

Configuration can also be set via environment variables with the `deities_` prefix. Use double underscores (`__`) to represent nested fields:

```bash
# Examples:
export deities_logger__level=debug
export deities_k8s__kubeconfig=/path/to/kubeconfig
export deities_controller__check_interval=10m
```

Environment variables override values from `config.toml`.

## Usage

### Run locally

```bash
./deities
```

### Run in Kubernetes

Deploy Deities using the provided Helm chart:

```bash
helm install deities ./charts/deities -n deities-system --create-namespace
```

#### Helm Chart Configuration

The chart is fully customizable via `values.yaml`. Key configuration options:

**RBAC Configuration** - Choose between cluster-wide or namespace-scoped permissions:

```yaml
rbac:
  create: true
  clusterWide: true # Set to false for namespace-only access
```

- `clusterWide: true` - Creates ClusterRole/ClusterRoleBinding (manages deployments across all namespaces)
- `clusterWide: false` - Creates Role/RoleBinding (manages deployments only in release namespace)

**Application Configuration** - The `config` section is automatically converted to TOML:

```yaml
config:
  logger:
    level: info

  k8s:
    kubeconfig: "" # Empty for in-cluster config

  controller:
    check_interval: "5m"

    registries:
      - name: "https://registry-1.docker.io"
      - name: "https://gcr.io"
        auth:
          username: "_json_key"
          password: "YOUR_GCR_JSON_KEY"

    images:
      - name: "nginx"
        registry: "https://registry-1.docker.io"
        tag: "latest"

    deployments:
      - name: "nginx-deployment"
        namespace: "default"
        container: "nginx"
        image: "nginx"
```

**Using Secrets for Credentials:**

```bash
kubectl create secret generic registry-creds --from-literal=gcr-key='YOUR_JSON_KEY'
```

```yaml
extraEnv:
  - name: deities_controller__registries__1__auth__password
    valueFrom:
      secretKeyRef:
        name: registry-creds
        key: gcr-key
```

#### Registry Authentication

The Helm chart supports two methods for providing registry authentication credentials:

**Method 1: Direct Values (Simple)**

Provide credentials directly in your `values.yaml`:

```yaml
config:
  controller:
    registries:
      - name: "https://my-registry.example.com"
        auth:
          username: "myuser"
          password: "mypassword"
```

**Pros:** Simple and straightforward

**Cons:** Credentials are stored in plain text in values files

**Method 2: Kubernetes Secrets (Recommended)**

Reference credentials from a Kubernetes secret:

**Step 1: Create a Secret**

```bash
# Using kubectl
kubectl create secret generic my-registry-credentials \
  --from-literal=username="myuser" \
  --from-literal=password="mypassword"

# Or for GCR with JSON key
kubectl create secret generic gcr-credentials \
  --from-literal=username="_json_key" \
  --from-file=password=./gcr-key.json
```

**Step 2: Reference in values.yaml**

```yaml
config:
  controller:
    registries:
      - name: "https://gcr.io"
        auth:
          secretRef:
            name: gcr-credentials
            # usernameKey: username  # optional, defaults to "username"
            # passwordKey: password  # optional, defaults to "password"
```

**Pros:** Secure, credentials not exposed in config files

**Cons:** Requires additional step to create secrets

**Custom Secret Keys**

If your secret uses different key names:

```yaml
config:
  controller:
    registries:
      - name: "https://my-registry.example.com"
        auth:
          secretRef:
            name: custom-credentials
            usernameKey: registry-user
            passwordKey: registry-pass
```

**Mixed Approach**

You can use both methods in the same configuration:

```yaml
config:
  controller:
    registries:
      # Public registry (no auth)
      - name: "https://registry-1.docker.io"

      # Private registry with direct auth (dev/test)
      - name: "https://dev-registry.example.com"
        auth:
          username: "devuser"
          password: "devpassword"

      # Production registry with secret
      - name: "https://gcr.io"
        auth:
          secretRef:
            name: gcr-credentials
```

**How It Works**

When you use `secretRef`:

1. The chart automatically injects environment variables from the specified secret
2. The config file uses environment variable placeholders (e.g., `${DEITIES_REGISTRY_0_USERNAME}`)
3. The application expands these variables at runtime
4. Credentials are never stored in ConfigMaps

**Complete Example**

See [examples/registry-auth-secret.yaml](charts/deities/examples/registry-auth-secret.yaml) for a complete working example with:

- Secret manifests for different registry types
- Multiple registry configurations
- Custom secret key names

**Troubleshooting Registry Authentication**

*Secret not found error*

Make sure the secret exists in the same namespace as the Deities deployment:

```bash
kubectl get secret <secret-name> -n <namespace>
```

*Authentication still failing*

Verify the secret contains the correct keys:

```bash
kubectl get secret <secret-name> -o jsonpath='{.data}' | jq
```

*Check environment variables*

Verify the environment variables are correctly injected:

```bash
kubectl describe pod <deities-pod-name>
```

Look for the `DEITIES_REGISTRY_*` environment variables in the output.

See `charts/deities/values.yaml` for all available configuration options.

## Important Notes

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

## How It Works

Each cycle (every `check_interval`, and immediately when a webhook arrives):

1. **Collect targets**: the configured `images`/`deployments`, plus every workload labelled
   `deities.io/watch: "true"`. Containers that share an image share one registry request.
2. **Follow versions** (only for workloads with `deities.io/semver` or `deities.io/tag-pattern`): list the tags and
   move the container to a newer matching one.
3. **Fetch the digest** of each image with a `HEAD` request. The image is never downloaded, so on Docker Hub this
   does not count against the pull rate limit.
4. **Compare with what is running**: every ready pod of the workload reports the digest it started from. If any
   differs from the registry's, the workload is stale.
5. **Restart** it (like `kubectl rollout restart`), once per digest, unless it is mid-rollout or in dry-run mode.
6. **Follow the rollout**, then report: log, metrics and notifications; optionally roll back a failed tag update.

## Troubleshooting

### Authentication Errors

If you see authentication errors:

- Verify your username and password are correct
- For Docker Hub, you may need to use an access token instead of your password
- For private registries, ensure you're using the correct authentication method
- For discovered workloads, either list the registry with credentials under `controller.registries`, or set
  `rbac.readPullSecrets: true` so that Deities can use the workload's `imagePullSecrets`

### Deployment Not Updating

If deployments aren't updating:

- Check that `imagePullPolicy: Always` is set (the log says "Skipping workload ... imagePullPolicy" otherwise)
- For static configuration, verify `deployments[].image` names the same repository as an `images[]` entry
- For discovery, verify the label is exactly `deities.io/watch: "true"` and look for "Ignoring workload" in the log
- A rollout that is in progress is skipped, and a digest that was already acted on is not restarted twice; try
  `debug` log level to see which of these applies
- Try `controller.dry_run = true` to see what Deities would do

### Permission Errors

If you see Kubernetes permission errors:

- Ensure the ServiceAccount has appropriate RBAC permissions
- Verify the role allows `get`, `list` and `update` on `deployments`, `statefulsets` and `daemonsets`, and `get`,
  `list` on `pods`
- With `rbac.clusterWide: false`, discovery is limited to the release namespace

## Development

### Project Structure

```
deities/
├── main.go                      # Application entry point with fx setup
├── internal/
│   ├── config/                  # Configuration loading, defaults and validation
│   ├── controller/              # The check cycle: targets, digests, restarts, rollout watching
│   ├── k8s/                     # Kubernetes client (workloads, rollout status, pull secrets, state ConfigMap)
│   ├── registry/                # Container registry client (digests, tags)
│   ├── imageref/                # Image reference parsing
│   ├── semver/                  # Version parsing and constraints
│   ├── policy/                  # deities.io/* labels and annotations
│   ├── dockerconfig/            # .dockerconfigjson parsing for pull secrets
│   ├── state/                   # Memory / file state, ConfigMap backend lives in k8s
│   ├── notify/                  # Slack, Telegram and webhook notifications
│   ├── metrics/                 # Prometheus text exposition
│   ├── server/                  # /healthz, /readyz, /metrics and /webhook
│   ├── logger/                  # Logger module with pterm integration
│   └── logo/                    # ASCII logo with pterm
├── charts/deities/              # Helm chart
├── config.example.toml          # Example configuration
└── README.md
```

Each module follows the **dependency injection pattern** using Uber's fx framework:

- Each module provides a `Provide()` function for fx dependency injection
- Configuration is modular - each module defines its own `Config` struct
- All modules are wired together in `main.go` using fx
