# Configuration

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

## Configuration Options

### Logger Settings (`[logger]`)

- `level`: Log level (options: "debug", "info", "warn", "error")

### Kubernetes Settings (`[k8s]`)

- `kubeconfig`: Path to kubeconfig file (leave empty for in-cluster config)

### Controller Settings (`[controller]`)

- `check_interval`: How often to check for updates (e.g., "5m", "1h", "30s")
- `dry_run`: Only report what would be restarted or updated (default: `false`)
- `wait_rollout`: Follow rollouts that Deities starts (default: `true`)
- `rollout_timeout`: How long to wait for them (default: `"10m"`)
- `rollback`: Revert tag updates whose rollout fails (default: `false`)
- `discovery.enabled`: Watch workloads labelled `deities.io/watch: "true"` (default: `true`)
- `discovery.namespaces`: Limit discovery to these namespaces (default: all)

### Server (`[server]`), State (`[state]`) and Notifications (`[[notify.channels]]`)

- `server.address`: Where to serve probes, metrics and the webhook (default: `":8080"`, empty disables)
- `server.webhook_token`: Enables `POST /webhook` (default: empty, webhook off)
- `state.backend`: `memory` (default), `file` or `configmap`; `state.path`, `state.namespace`, `state.name` configure them
- `notify.channels`: see [Notifications](integrations.md#notifications)

### Registries (`[[controller.registries]]`)

- `name`: Registry address (e.g., "https://registry-1.docker.io" for Docker Hub)
- `auth`: Optional authentication credentials
  - `username`: Registry username
  - `password`: Registry password

### Images (`[[controller.images]]`)

- `name`: Image name (for Docker Hub, omit "library/" prefix for official images)
- `registry`: Reference to a registry defined in `[[controller.registries]]`
- `tag`: Image tag to monitor (e.g., "latest", "stable")

### Deployments (`[[controller.deployments]]`)

- `kind`: `Deployment` (default), `StatefulSet` or `DaemonSet`
- `name`: Workload name in Kubernetes
- `namespace`: Kubernetes namespace
- `container`: Container name within the workload
- `image`: The image repository to match against `[[controller.images]]`, e.g. `nginx` or `ghcr.io/me/app`. It has to
  name the **same repository**: `nginx` no longer matches `nginx-exporter`, as it did when this was a prefix match.

## Environment Variables

Configuration can also be set via environment variables with the `deities_` prefix. Use double underscores (`__`) to represent nested fields:

```bash
# Examples:
export deities_logger__level=debug
export deities_k8s__kubeconfig=/path/to/kubeconfig
export deities_controller__check_interval=10m
```

Environment variables override values from `config.toml`. Lists (registries, images, deployments and notification channels) can only be set in the file: a variable such as `deities_controller__registries__0__name` replaces the whole list.

To keep a password out of the file, write `password = "${GCR_JSON_KEY}"` and set `GCR_JSON_KEY` in the environment.

Deities prints its configuration to the log when it starts, with every password, token and notification URL masked.
