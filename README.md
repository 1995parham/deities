# deities

<p align="center">
<img alt="deities: new image out, your pods follow. A panda with a halo sits on a cloud and puts a shining golden container in the place of an old grey one." src=".github/assets/banner.webp" width="100%">
</p>

[![release](https://img.shields.io/github/v/tag/1995parham/deities?sort=semver&style=flat-square&logo=github&label=release&color=FBBF24)](https://github.com/1995parham/deities/tags)
[![ci](https://img.shields.io/github/actions/workflow/status/1995parham/deities/ci.yml?branch=main&style=flat-square&logo=githubactions&logoColor=white&label=ci)](https://github.com/1995parham/deities/actions/workflows/ci.yml)
[![helm](https://img.shields.io/github/actions/workflow/status/1995parham/deities/helm.yml?branch=main&style=flat-square&logo=githubactions&logoColor=white&label=helm)](https://github.com/1995parham/deities/actions/workflows/helm.yml)
[![Go version](https://img.shields.io/github/go-mod/go-version/1995parham/deities?style=flat-square&logo=go&logoColor=white&color=00ADD8)](go.mod)
[![License: GPL-3.0](https://img.shields.io/badge/license-GPL--3.0-FB7185?style=flat-square)](LICENSE)

Deities watches your container registries, and when a new image is out, it updates the workloads in your Kubernetes cluster that use it. You opt a workload in with one label.

- 🏷️ **One label is enough.** Deities reads the images from the workload itself, be it a Deployment, a StatefulSet or a DaemonSet.
- 🔍 **It sees what really changed.** It compares digests, so a new `latest` or `stable` is noticed although the tag is the same.
- 🔢 **It can follow versions.** With `^1.2` it moves the workload to the newest matching tag, and never down.
- ⚡ **It can react at once.** Docker Hub, Harbor, GitHub Packages or your CI can call a webhook, so you don't wait for the next check.
- 🛟 **It watches the rollout.** It tells you on Slack or Telegram how it ended, and can put the old version back.
- 🧪 **It can only look.** A dry run says what it would do and touches nothing.

## Quick start

**1. Install it** with [Helm](https://helm.sh), from this repository.

```bash
git clone https://github.com/1995parham/deities.git
helm install deities ./deities/charts/deities \
  --namespace deities-system --create-namespace
```

> [!NOTE]
> The published chart, v3.0.0, is older than this page: it does not know the label yet, and it prints registry passwords to its log.

To see what it would do before you trust it, add `--set config.controller.dry_run=true`.

**2. Label a workload.**

```yaml
apiVersion: apps/v1
kind: Deployment
metadata:
  name: myapp
  labels:
    deities.io/watch: "true" # this is all Deities needs
spec:
  template:
    spec:
      containers:
        - name: app
          image: myorg/myapp:stable
          imagePullPolicy: Always # needed when the tag stays the same
```

**3. Push a new image** and watch. Deities looks every five minutes.

```bash
kubectl logs --namespace deities-system --selector app.kubernetes.io/name=deities --follow
```

> [!WARNING]
> Anyone who can label a workload can opt it in, and by default Deities may update workloads in every namespace. If your namespaces don't trust each other, read [who can opt in](docs/workloads.md#discovery-label-your-workloads) first.

## How it works

```mermaid
flowchart LR
    R[("registry")] -->|"digest and tags"| D["Deities"]
    H(["webhook"]) -.->|"check now"| D
    D -->|"what runs now?"| K["your workloads"]
    D ==>|"restart, or a newer tag"| K
    K -->|"how did it go?"| D
    D --> N(["Slack, Telegram"])

    classDef gold fill:#FBBF24,stroke:#92600A,color:#2B1B00
    classDef teal fill:#2DD4BF,stroke:#0F766E,color:#042F2A
    classDef coral fill:#FB7185,stroke:#9F1239,color:#3F0413
    class D gold
    class R,K teal
    class H,N coral
```

1. **It collects the images** of every labelled workload, and of those you listed by hand.
2. **It asks the registry for the digest.** The image itself is never downloaded, so this doesn't count against the pull limit of Docker Hub.
3. **It compares** the digest with the one your pods run.
4. **It restarts the workload** when they differ, once for each digest, and never in the middle of another rollout.
5. **It follows the rollout** and reports how it ended.

## Follow versions instead of one tag

```yaml
metadata:
  labels:
    deities.io/watch: "true"
  annotations:
    deities.io/semver: "~1.2" # 1.2.0 or later, below 1.3.0
```

When `1.2.7` comes out, Deities changes the image of the container from `1.2.0` to `1.2.7`, and Kubernetes does the rest. [All the annotations](docs/workloads.md).

## Documentation

| | |
| --- | --- |
| 🏷️ [Workloads](docs/workloads.md) | the label, the annotations, and following versions |
| 🔔 [Webhooks and notifications](docs/integrations.md) | a check right after a push, and messages to Slack, Telegram or a URL |
| ⚙️ [Configuration](docs/configuration.md) | `config.toml`, environment variables, and workloads listed by hand |
| ⎈ [Helm chart](docs/helm.md) | permissions, and the passwords of private registries |
| 🩺 [Running it](docs/operations.md) | rollback, metrics, what it remembers, and when something goes wrong |
| 🛠️ [Development](docs/development.md) | how the code is organised |

## License

[GPL-3.0](LICENSE). The illustration in the banner was made with an image model.
