# Development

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

## Run it on your computer

You need Go and a kubeconfig. Write a [`config.toml`](configuration.md) first; [`config.example.toml`](../config.example.toml) is a good start.

```bash
git clone https://github.com/1995parham/deities.git
cd deities
go build -o deities .
./deities
```

## Project Structure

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
