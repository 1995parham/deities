# Running Deities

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
