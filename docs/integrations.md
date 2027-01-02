# Webhooks and notifications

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
