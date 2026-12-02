# Configuration

This guide covers ARUN 1.x. See the [ARUN 2.0 configuration guide](../charts/arun-2.0/README.md) for the control plane.

## LiteLLM

ARUN uses LiteLLM as the LLM gateway. You can start LiteLLM with your preferred providers:

```bash
litellm --model gpt-4 --api_key $OPENAI_API_KEY
# or with a config file
litellm --config litellm_config.yaml
```

### Environment Variables

| Variable | Default | Description |
|---|---|---|
| `LITELLM_API_KEY` | `""` | API key for LiteLLM server |
| `LITELLM_BASE_URL` | `http://localhost:4000` | LiteLLM server URL |
| `ARUN_MODEL_CODER` | `coder` | Model alias for coding tasks |
| `ARUN_MODEL_EMBEDDING` | `text-embedding-ada-002` | Model alias for embeddings |
| `ARUN_LLM_DEFAULT_PRESET` | `default` | Default Web UI model preset ID |
| `ARUN_LLM_PRESETS` | generated default | JSON array of server-side LLM presets |
| `ARUN_ORCHESTRATE_SUBTASK_TIMEOUT` | `10m` | Maximum runtime for one orchestration subtask |
| `ARUN_ORCHESTRATE_PLAN_TIMEOUT` | `90s` | Maximum runtime for orchestration planning |

### Validation Model Guidance

ARUN is model-agnostic: any LiteLLM-compatible chat model can be used if it
supports the repository workflows and token budgets you configure. For
repeatable open-weight validation, the current recommended validation model is
Qwen3.6-35B-A3B.

Treat this recommendation as an evaluation baseline, not a hard runtime
dependency. Production deployments can route presets to different proprietary
or open-weight models, but release validation and scenario comparisons should
record the model and preset used so regressions can be distinguished from model
changes.

### Governance Limits

Web UI and API orchestrations accept optional `limits` values. These are stored
on each orchestration record and copied from schedules to scheduled runs:

```json
{
  "maxDuration": "30m",
  "maxSubtasks": 12,
  "maxRetries": 3,
  "maxLlmTokens": 200000,
  "maxGitHubRequests": 100,
  "maxConcurrentRepoRuns": 1,
  "maxConcurrentOrgRuns": 4
}
```

When omitted, ARUN uses `30m` duration, `12` subtasks, and one active run per
repository. The server enforces maximum duration, planned subtasks, repository
concurrency, and organization concurrency. Token and GitHub request budgets are
reported in run detail as governance metadata until provider/request clients
expose reliable usage accounting.

### Storage Retention

Storage retention policy is persisted under `ARUN_HOME/storage/policy.json`
and can be managed from the Web UI Storage page or `/api/storage/policy`.

```json
{
  "repo": "",
  "baseBranch": "main",
  "orchestrationRetention": "720h0m0s",
  "runArtifactRetention": "336h0m0s",
  "workspaceRetention": "168h0m0s",
  "memoryRetention": "4320h0m0s",
  "guidelineRetention": "4320h0m0s",
  "keepLastOrchestrations": 100,
  "archiveBeforeDelete": true,
  "allowLinkedGitHubCleanup": false
}
```

Cleanup skips active orchestrations and, by default, orchestration records that
are linked to GitHub Issues or PRs. When archive-before-delete is enabled, old
orchestration records and run artifacts are moved under `ARUN_HOME/archive`.
Repository memory and guidelines are marked `archived`; audit logs are kept
separate and are not deleted by storage cleanup.

### Web UI Model Presets

The Web UI never receives API key values. It reads public preset metadata from
`/api/settings/llm` and sends only the selected preset ID when starting an
orchestration or scoped agent run.

Example `ARUN_LLM_PRESETS`:

```json
[
  {
    "id": "staips",
    "name": "STAIPS coder",
    "provider": "litellm",
    "baseUrl": "http://staips-litellm.staips-edge.svc.cluster.local",
    "model": "staips-chat",
    "apiKeyEnv": "LITELLM_API_KEY"
  }
]
```

Recommended production presets should keep the Web UI preset shape stable while
capturing operational guidance in deployment docs or the preset eval matrix:

| Preset ID | Intended use | Temperature | Max tokens | Retry guidance | Budget guidance |
| --- | --- | ---: | ---: | --- | --- |
| `coding` | repository implementation, CI fixes, small refactors | `0.1` | `4096` | retry once on transient gateway errors | normal work budget |
| `review` | PR review, risk analysis, security notes | `0.0` | `3072` | retry once; prefer deterministic output | normal work budget |
| `planning` | orchestration plan generation and task breakdown | `0.1` | `2048` | retry once; fail closed on malformed plans | normal work budget |
| `reporting` | scheduled status reports and stakeholder summaries | `0.2` | `2048` | retry once; keep prompts bounded | low to normal budget |
| `smoke` | low-cost health and staging checks | `0.0` | `512` | no retry or one retry only | low budget |

Orchestrations use these preset IDs by default when they are configured.
Planning uses `planning`; implementation-oriented agents use `coding`;
`reviewer` uses `review`; `qa` uses `smoke`; `analyst` uses `planning`; and
`reporter` uses `reporting`. If a recommended preset ID is missing, ARUN
falls back to the selected or default orchestration preset and records the
fallback in the orchestration detail.

ARUN currently exposes `id`, `name`, `provider`, `baseUrl`, `model`, and
`apiKeyEnv` to the server preset resolver. Timeout, temperature, token budget,
retry policy, and cost notes are evaluated through
`ARUN_EVAL_LLM_PRESET_MATRIX` so production presets can be validated without
changing the Web UI API contract.

---

## Qdrant Vector Store

By default, ARUN uses a local JSON-based vector store. To use Qdrant for production-scale vector search:

### Setup

```bash
# Start Qdrant with Docker
docker run -d --name qdrant -p 6333:6333 qdrant/qdrant
```

### Configuration

Set the `QDRANT_URL` environment variable:

```bash
export QDRANT_URL=http://localhost:6333
```

When `QDRANT_URL` is set, ARUN will automatically use the Qdrant client instead of the local JSON store.

Qdrant collections are created automatically by ARUN. No manual schema setup is required.

---

## Docker Sandbox

ARUN has a sandbox interface, but the Docker backend is currently a stub and
is not available in v1.0. Use the local backend only for trusted repositories and
run ARUN inside a separately isolated environment when executing untrusted
code.

The intended future configuration shape is:

```yaml
sandbox:
  backend: docker
  image: "custom-image:latest"
```

---

## MCP (Model Context Protocol)

ARUN supports connecting to MCP servers to extend the available tools.

### Configuration

MCP servers are registered via the CLI:

```bash
# Register an MCP server
arun mcp register my-server --command "python" --args "-m", "my_mcp_server"

# List registered servers
arun mcp list

# Call a tool from an MCP server
arun mcp call my-server tool_name '{"arg": "value"}'
```

### Environment Variables

MCP server commands inherit the ARUN environment variables, including `LITELLM_API_KEY`, `OPENAI_API_KEY`, etc.

---

## GitHub Integration

### Environment Variables

| Variable | Default | Description |
|---|---|---|
| `GITHUB_TOKEN` | `""` | GitHub personal access token fallback for issue/PR/checks operations |
| `GITHUB_APP_ID` | `""` | GitHub App ID for installation-token authentication |
| `GITHUB_APP_INSTALLATION_ID` | `""` | GitHub App installation ID used to create installation access tokens |
| `GITHUB_APP_PRIVATE_KEY` | `""` | GitHub App private key PEM, usually provided from a Kubernetes Secret |
| `GITHUB_APP_PRIVATE_KEY_FILE` | `""` | Path to a GitHub App private key PEM file |
| `ARUN_PUBLIC_URL` | `""` | Public ARUN base URL used in GitHub Issue comments |
| `ARUN_AUTH_REQUIRED` | `false` | Require signed GitHub sessions for work APIs |
| `ARUN_ADMIN_USERS` | `""` | Optional comma-separated GitHub logins allowed to run sensitive automation and view audit history |
| `GITHUB_OAUTH_CLIENT_ID` | `""` | GitHub OAuth App client ID |
| `GITHUB_OAUTH_CLIENT_SECRET` | `""` | GitHub OAuth App client secret |
| `GITHUB_OAUTH_CALLBACK_URL` | `""` | OAuth callback URL, for example `/auth/callback` on the public host |
| `GITHUB_OAUTH_SCOPE` | `read:user repo workflow` | GitHub OAuth scopes requested by browser and device-flow login |
| `GITHUB_OAUTH_DEVICE_CODE_URL` | `https://github.com/login/device/code` | GitHub OAuth device-code endpoint |
| `ARUN_SESSION_SECRET` | `""` | HMAC secret for signed Web UI session cookies |

When `GITHUB_APP_ID`, `GITHUB_APP_INSTALLATION_ID`, and either
`GITHUB_APP_PRIVATE_KEY` or `GITHUB_APP_PRIVATE_KEY_FILE` are set, ARUN uses
a GitHub App installation token for API and HTTPS Git access. Otherwise it falls
back to `GITHUB_TOKEN`/`GH_TOKEN`.

The fallback personal access token requires the following scopes:
- `repo` — for private repositories
- `public_repo` — for public repositories only

GitHub login uses OAuth to identify the UI user and, when available, uses the
user-scoped token for repository picker and orchestration publish operations.
The default `read:user repo workflow` scope lets ARUN create Issues, push
branches, open PRs, and publish generated GitHub Actions workflow files. OAuth
Apps must have device flow enabled before `/api/auth/device/start` can be used
for browserless authorization.

### Artifact Language and Templates

The Web UI can set an output language per orchestration. Repositories can also
define defaults in `.arun/config.yaml`; explicit Web UI choices override
repository defaults.

Supported built-in languages are:

- `en` for English
- `ja` for Japanese

Repository templates use Go `text/template` syntax. Available fields include
`RunID`, `Repository`, `BaseBranch`, `TargetBranch`, `PRBase`, `Strategy`,
`Agents`, `Task`, `Summary`, and `IssueURL`.

Example `.arun/config.yaml`:

```yaml
outputLanguage: ja
templates:
  issue:
    body: |
      ARUN Orchestrate により作成されました。

      - Run: `{{.RunID}}`
      - Repository: `{{.Repository}}`
      - Target branch: `{{.TargetBranch}}`

      ## タスク

      {{.Task}}
  pullRequest:
    body: |
      ARUN Orchestrate により作成されました。

      {{if .IssueURL}}Tracking issue: {{.IssueURL}}

      {{end}}## 概要

      {{.Summary}}
```

---

## Agent Templates

Multi-agent teams are defined in YAML template files:

```yaml
schema: "arun/v1"
agents:
  - name: "coder"
    role: "Coding agent"
    model: "coder"
    tools:
      - read_file
      - write_file
      - shell
      - git
      - test
coordination:
  strategy: "sequential"
```

See [profiles/agents/template.yaml](../profiles/agents/template.yaml) for a complete example.
