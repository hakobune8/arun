# Deployment

This guide covers the ARUN 1.x chart. See the [ARUN 2.0 Helm guide](arun-2.0-helm.md) for the 2.0 control plane.

ARUN can be deployed in Kubernetes using the official Helm chart.
This deploys the ARUN Web UI server with persistent storage for
run artifacts.

## Prerequisites

- Kubernetes 1.22+
- Helm 3.8+
- A running [LiteLLM](https://litellm.vercel.app) proxy (or any
  OpenAI-compatible API) accessible from the cluster

## Quick Install

```bash
# Add the ARUN Helm repository
helm repo add arun https://hakobune8.github.io/arun
helm repo update

# Install ARUN
helm install arun arun/arun \
  --namespace arun --create-namespace \
  --set env.LITELLM_BASE_URL=http://litellm:4000 \
  --set secrets.litellmApiKey=<litellm-api-key>
```

The chart repository is published from the `gh-pages` branch by the Helm Chart
workflow. Already published chart versions are skipped, so bump
`charts/arun/Chart.yaml` before publishing a new chart release.

### From Local Chart

```bash
helm install arun ./charts/arun \
  --namespace arun --create-namespace \
  --set env.LITELLM_BASE_URL=http://litellm:4000 \
  --set secrets.litellmApiKey=<litellm-api-key>
```

## Configuration

### Required

| Parameter | Description | Example |
|-----------|-------------|---------|
| `env.LITELLM_BASE_URL` | LiteLLM proxy URL | `http://litellm:4000` |
| `secrets.litellmApiKey` or `secrets.existingSecret` | LiteLLM API key source | `arun-secrets` |

### Optional

See [values.yaml](../charts/arun/values.yaml) for all available options.

| Parameter | Default | Description |
|-----------|---------|-------------|
| `image.tag` | `v1.3.0` | Container image tag |
| `env.ARUN_MODEL_CODER` | `coder` | LLM model for coding tasks |
| `env.ARUN_HOME` | `/home/arun/.arun` | State directory for run artifacts and local vector indexes |
| `env.ARUN_PUBLIC_URL` | `""` | Public ARUN base URL used in GitHub Issue comments |
| `env.ARUN_ADMIN_USERS` | `""` | Optional comma-separated GitHub logins allowed to run sensitive automation and view audit history |
| `env.ARUN_ORCHESTRATE_SUBTASK_TIMEOUT` | `10m` | Maximum runtime for one orchestration subtask |
| `env.QDRANT_URL` | `""` | Qdrant vector DB URL (optional) |
| `env.GITHUB_TOKEN` | `""` | GitHub API token fallback (optional) |
| `env.GITHUB_APP_ID` | `""` | GitHub App ID for installation-token authentication |
| `env.GITHUB_APP_INSTALLATION_ID` | `""` | GitHub App installation ID |
| `env.GITHUB_APP_PRIVATE_KEY_FILE` | `""` | Path to a mounted GitHub App private key PEM |
| `auth.required` | `false` | Require GitHub login for work-triggering APIs |
| `auth.github.clientId` | `""` | GitHub OAuth App client ID |
| `auth.github.callbackUrl` | `""` | GitHub OAuth callback URL |
| `llm.presets` | default LiteLLM preset | Admin-defined LLM presets shown in the Web UI |
| `secrets.existingSecret` | `""` | Existing Kubernetes Secret containing sensitive values |
| `secrets.githubAppPrivateKey` | `""` | GitHub App private key PEM rendered into the chart Secret |
| `persistence.size` | `10Gi` | Storage for run artifacts |
| `ingress.enabled` | `false` | Enable Ingress |
| `resources.limits.cpu` | `500m` | CPU limit |
| `networkPolicy.enabled` | `false` | Create an ingress NetworkPolicy |

## State and Persistence

ARUN stores run artifacts and the local vector index under `ARUN_HOME`.
The chart sets `ARUN_HOME=/home/arun/.arun` and mounts persistence at
the same path. If persistence is disabled, the chart uses `emptyDir` and state
is lost when the pod is recreated.

## Security

The container runs as a non-root `arun` user by default. For shared
environments, enable GitHub login and keep API keys in Kubernetes Secrets.
Optional NetworkPolicy rendering can be enabled with
`networkPolicy.enabled=true`.

### GitHub Login

Create a GitHub OAuth App with a callback URL that matches the public URL for
your deployment:

```text
https://arun.hakobune8.com/auth/callback
```

Then install or upgrade with authentication enabled:

```bash
kubectl -n arun create secret generic arun-secrets \
  --from-literal=LITELLM_API_KEY=<litellm-api-key> \
  --from-literal=GITHUB_TOKEN=<github-token> \
  --from-literal=GITHUB_OAUTH_CLIENT_SECRET=<oauth-client-secret> \
  --from-literal=ARUN_SESSION_SECRET=<random-32-byte-secret>

helm upgrade --install arun ./charts/arun \
  --namespace arun --create-namespace \
  --set secrets.existingSecret=arun-secrets \
  --set auth.required=true \
  --set auth.github.clientId=<oauth-client-id> \
  --set auth.github.scope="read:user repo workflow" \
  --set auth.github.callbackUrl=https://arun.hakobune8.com/auth/callback
```

When authentication is enabled, the Web UI shows the signed-in GitHub identity
and work-triggering APIs require a valid signed session. Session cookies are
always marked `Secure`, so GitHub login should be served over HTTPS.

For browserless authorization, enable **Device flow** on the same GitHub OAuth
App. ARUN exposes `POST /api/auth/device/start` to request a user code and
verification URL, then `POST /api/auth/device/poll` to exchange the approved
device code for a signed ARUN session cookie. Successful poll responses include
the requested OAuth scope, while the GitHub token remains inside the signed
session and is never returned as JSON. Device-flow start, success, failure, and
logout token-removal events are written to the audit log. Device flow does not
require the OAuth client secret, but ARUN still requires `ARUN_SESSION_SECRET`
so it can sign the resulting session.

### LLM Presets

Use `llm.presets` to expose administrator-approved model choices in the Web UI.
Only public metadata is returned to browsers; API key values are read from
environment variables backed by Kubernetes Secrets.

```yaml
llm:
  defaultPreset: coding
  presets:
    - id: coding
      name: Coding
      provider: litellm
      baseUrl: http://staips-litellm.staips-edge.svc.cluster.local
      model: staips-chat
      apiKeyEnv: LITELLM_API_KEY
    - id: review
      name: Review
      provider: litellm
      baseUrl: http://staips-litellm.staips-edge.svc.cluster.local
      model: staips-chat
      apiKeyEnv: LITELLM_API_KEY
    - id: smoke
      name: Low-cost smoke
      provider: litellm
      baseUrl: http://staips-litellm.staips-edge.svc.cluster.local
      model: staips-chat
      apiKeyEnv: LITELLM_API_KEY
```

Safe rollout flow for preset changes:

1. Add the new preset while keeping the current default.
2. Run `arun evals --litellm-preset-evals --scenario litellm-preset-matrix`
   in staging with `ARUN_EVAL_LLM_PRESET_MATRIX`.
3. Deploy the preset list with Helm and verify `/api/settings/llm` only exposes
   public metadata and `keyConfigured`.
4. Switch `llm.defaultPreset` after staging reports are acceptable.
5. Roll back by restoring the previous `llm.defaultPreset` and preset list, then
   redeploying the prior Helm values.

### GitHub Container Registry

The chart uses images from `ghcr.io/hakobune8/arun`. If your
cluster requires pull credentials, create a secret:

```bash
kubectl -n arun create secret docker-registry ghcr \
  --docker-server=ghcr.io \
  --docker-username=<your-username> \
  --docker-password=<your-token>
```

## Architecture

```
                          ┌─────────────┐
                          │  LiteLLM    │
                          │  (external)  │
                          └──────┬──────┘
                                 │
                    ┌────────────▼────────────┐
                    │  arun (Deployment)    │
                    │  ┌────────────────────┐ │
                    │  │  arun serve     │ │
                    │  │  (port 8080)       │ │
                    │  └────────────────────┘ │
                    └────────────┬────────────┘
                                 │
                    ┌────────────▼────────────┐
                    │  PersistentVolume       │
                    │  (run artifacts)        │
                    └─────────────────────────┘
```

## Verifying

```bash
# Check pod status
kubectl -n arun get pods

# Port-forward to test
kubectl -n arun port-forward svc/arun 8080:8080

# Test health endpoint
curl http://localhost:8080/api/health
```

Expected response:
```json
{"status":"ok","time":"2026-06-29T02:39:15Z"}
```
