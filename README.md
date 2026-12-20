# kubuto

[![CI](https://github.com/akshatsinha007/kubuto/actions/workflows/ci.yml/badge.svg)](https://github.com/akshatsinha007/kubuto/actions/workflows/ci.yml)
[![Ask DeepWiki](https://deepwiki.com/badge.svg)](https://deepwiki.com/akshatsinha007/kubuto)
[![Release](https://img.shields.io/github/v/release/akshatsinha007/kubuto)](https://github.com/akshatsinha007/kubuto/releases)
[![License](https://img.shields.io/github/license/akshatsinha007/kubuto)](LICENSE)

**A CLI that tells you what's actually deployed in your cluster, and how far behind it is.**

`kubuto scan` walks your Helm releases, ArgoCD `Application`s, and Flux `HelmRelease`s in one pass and reports each chart's current vs. latest upstream version.

```
$ kubuto scan --all
+----------------+-----------+--------------------+-----------------+---------+------------------+
| NAME           | NAMESPACE | TYPE               | CURRENT VERSION | LATEST  | STATUS           |
+----------------+-----------+--------------------+-----------------+---------+------------------+
| ingress-nginx  | default   | helm-chart         | 4.10.0          | 4.15.1  | minor-available  |
| cert-manager   | argocd    | argocd-application | v1.15.3         | v1.21.2 | minor-available  |
| kf-alb         | utils     | helm-chart         | 3.5.0           |         | current          |
+----------------+-----------+--------------------+-----------------+---------+------------------+
```

## Install

**Homebrew:**
```bash
brew install akshatsinha007/kubuto/kubuto
```

**Install script** (detects your OS/arch, installs the matching release binary):
```bash
curl -sSL https://raw.githubusercontent.com/akshatsinha007/kubuto/main/install.sh | sh
```
Covers `darwin`/`linux` on `amd64`/`arm64`. Installs to `/usr/local/bin` by default — override with `KUBUTO_INSTALL_DIR`, or pin a version with `KUBUTO_VERSION=v0.1.0`. Or just grab the archive for your platform directly from the [releases page](https://github.com/akshatsinha007/kubuto/releases/latest).

**From source** (Go 1.27+):
```bash
git clone https://github.com/akshatsinha007/kubuto.git
cd kubuto && go build -o /usr/local/bin/kubuto ./cmd/kubuto
```

## Quick start

```bash
export KUBECONFIG=~/.kube/config     # kubuto uses whatever cluster kubectl would talk to

kubuto scan                          # every Helm release + its latest upstream version
kubuto scan --all                    # also include ArgoCD- and Flux-deployed charts
kubuto scan --filter major-available # only what has a major version bump waiting
kubuto scan -o wide                  # add why a row is unknown and any newer pre-release
kubuto scan --context staging        # pick a kubeconfig context without switching kubectl
kubuto scan -o json | jq '.resources[].name'
```

## Use with AI agents (MCP)

`kubuto mcp` runs kubuto as a [Model Context Protocol](https://modelcontextprotocol.io) server over stdio, so a coding agent can ask what's deployed and what's outdated, then edit your charts or GitOps repo with real version numbers.

**Claude Code:**
```bash
claude mcp add kubuto -- kubuto mcp --context my-cluster
```

**Claude Desktop** (`claude_desktop_config.json`) **or Cursor** (`.cursor/mcp.json`):
```json
{
  "mcpServers": {
    "kubuto": {
      "command": "kubuto",
      "args": ["mcp", "--context", "my-cluster"],
      "env": { "KUBECONFIG": "/home/me/.kube/config" }
    }
  }
}
```

| Tool | What it returns |
|---|---|
| `scan_cluster` | The full scan result (same JSON as `kubuto scan -o json`) plus a one-paragraph summary. Inputs: `namespaces`, `gitops` (`none`/`argocd`/`flux`/`all`, default `all`), `include_images`, `status` filter, `destination_cluster`. |
| `get_latest_chart_version` | Latest stable version of a chart in an HTTP(S) chart repo (plus any newer pre-release). Needs no cluster access. Local/private-network repo URLs are rejected unless the server is started with `--allow-local-repos`. |
| `check_compat` | Whether a chart version works on a target Kubernetes version. Only offered when `engine.api_key` is set. |
| `compat_cluster` | Every deployed chart checked against a target Kubernetes version. Only offered when `engine.api_key` is set. |

The resource `kubuto://schema/scan-result` is the JSON Schema of a scan result.

All tools are read-only. The cluster is fixed when the server starts (`--kubeconfig`, `--context`, `--config`, `KUBECONFIG`); tool arguments can't change it, and credentials never appear in tool input or output.

Example prompts:
- "What's outdated in prod? Group it by how risky the upgrade is."
- "Which charts would block a move to Kubernetes 1.33?"
- "Open a PR bumping cert-manager to the latest version in our ArgoCD repo."

## Commands

| Command | What it does |
|---|---|
| `kubuto scan` | Discovers deployed Helm/ArgoCD/Flux resources and reports each one's current vs. latest upstream version. |
| `kubuto mcp` | Runs kubuto as an MCP server over stdio for AI agents (see above). |
| `kubuto config init` / `show` | Write or inspect the effective config (`~/.kubuto/config.yaml`). |
| `kubuto compat ...` | Checks whether a chart version is compatible with a target Kubernetes version. **Coming in v2** — not yet usable out of the box. |

Run `kubuto <command> --help` for the full flag reference on any of these — `scan` in particular has quite a few (namespace/GitOps scoping, output format, filtering, sorting).

## Configuration

Resolved in this order (later wins): built-in defaults → `~/.kubuto/config.yaml` (or `--config <path>`) → `KUBUTO_*` environment variables → CLI flags.

```yaml
scanning:
  argocd:
    enabled: true
  flux:
    enabled: true
```

See `example-config.yaml` for a complete example.

## How version resolution works

For each discovered resource, `kubuto` fetches its chart repository's `index.yaml` once and picks the highest non-prerelease version, reported exactly as the repository publishes it (`v1.16.2` stays `v1.16.2`). If a newer pre-release exists it is reported separately in `latest_prerelease` (omitted when none), so the conservative stable-only update status is never hiding it. This is deliberately conservative: an OCI-based chart, a raw git source, or a private repo it can't reach anonymously all produce an honest `unknown` rather than a guess, and each such row says why in `status_reason`:

| `status_reason` | Meaning |
|---|---|
| `oci_not_supported` | Chart comes from an OCI registry; lookup isn't supported yet. |
| `repo_unreachable` | The chart repository or registry couldn't be reached. |
| `private_repo` | The repository answered 401/403. |
| `chart_not_in_repo` | The repository doesn't list this chart. |
| `repo_unknown` | No repository could be determined for the chart. |
| `source_not_found` | A Flux HelmRelease points at a source object that doesn't exist. |
| `git_pinned` | The source is a git revision, not a chart version. |
| `version_unparseable` / `version_range` | The current version isn't a single semantic version. |
| `floating_tag` | The image uses a tag such as `latest` or `stable` that names no version. Pin a version or digest to get update checks. |
| `not_a_chart_repo` | The chart is built from a git repo or bucket, not published in a Helm repository. |

For GitOps rows, `current_version` is what is actually deployed where the controller records it: an ArgoCD Application with a range or wildcard `targetRevision` reports the version in `status.sync.revision`, and a Flux HelmRelease reports the chart helm-controller installed (`status.history`). ArgoCD Applications on a private Helm repository are checked with the credentials ArgoCD already stores for that repository. A Helm release that Flux manages appears once, as its Flux row.

In table output the same reasons are summarised under the table (on stderr). `statistics.updates_available` counts only rows with a known newer version; unknown rows are in `statistics.unknown_resources`.

## Errors and exit codes

| Exit code | Meaning |
|---|---|
| `0` | Success. |
| `1` | Unexpected error (including `TIMEOUT` and compat engine failures). |
| `2` | Invalid input: bad flag, value or output format. |
| `3` | The cluster couldn't be read: unreachable, forbidden, or credentials missing. |
| `4` | Partial result: output was written, but some scanners failed. |

Errors go to stderr. With `-o json`, a fatal error is also written to stdout as JSON so a parser never sees plain text:

```json
{"error": {"code": "FORBIDDEN", "message": "...", "retryable": false}}
```

Partial results keep the normal JSON shape and list what failed in `errors[]` (`code`, `message`, `scanner`, `namespace`, `resource`, `retryable`, `retry_after_seconds`). Error codes: `CLUSTER_UNREACHABLE`, `FORBIDDEN`, `INVALID_INPUT`, `REPO_UNREACHABLE`, `AUTH_REQUIRED`, `ENGINE_UNAVAILABLE`, `RATE_LIMITED`, `PARTIAL_RESULT`, `TIMEOUT`, `INTERNAL`. Credentials are removed from every message.

## Troubleshooting

**Most rows show `status=unknown`.** Check `status_reason` (or the notes under the table). For `private_repo` / `repo_unreachable`, add the repository under `scanning.helm.custom_repos`, or accept the gap.

**Flux or ArgoCD scan finds nothing.** Pass `--all` or `--gitops <provider>` explicitly — GitOps scanning isn't on by default with a plain `kubuto scan`.

## Contributing

See [`AGENTS.md`](AGENTS.md) for repo layout and conventions.

## License

[Apache License 2.0](LICENSE).
