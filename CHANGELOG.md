# Changelog

## Unreleased

### Added
- `kubuto mcp`: MCP server over stdio with `scan_cluster`, `get_latest_chart_version`, and (when an engine API key is configured) `check_compat` and `compat_cluster`. Publishes the scan result JSON Schema as `kubuto://schema/scan-result`.
- Rows: `chart` (chart name, which can differ from the release name) and `status_reason` (why a row is `unknown`).
- `statistics.unknown_resources`; `failed_scans` is now counted.
- Structured errors in `errors[]` (`code`, `scanner`, `namespace`, `resource`, `retryable`, `retry_after_seconds`) and documented exit codes (0 ok, 1 unexpected, 2 invalid input, 3 cluster unreachable/forbidden, 4 partial results).
- `-o json` prints `{"error": {...}}` on stdout for fatal errors.
- `pkg/api.Scan` library entry point.
- `-o wide`: the table plus Reason (`status_reason`) and Pre-release (`latest_prerelease`) columns.
- `--context` on `scan` and `compat cluster`.
- `status_reason: floating_tag` for images on a tag that names no version (`latest`, `stable`).
- ArgoCD Applications on a private Helm repository are checked with the credentials in ArgoCD's own repository / repo-creds secrets (type `helm`, exact URL or prefix match).

### Changed
- Flags override the config file only when set: `scanning.batch_size`, `scanning.concurrency` and `scanning.timeout` in the config now take effect. `scanning.timeout` defaults to 5m (matching `--timeout`).
- `--timeout`, `--concurrency` and `-q/--quiet` now work.
- `statistics.updates_available` no longer counts `unknown` rows.
- `latest_version`, `latest_minor` and `latest_patch` are reported exactly as published (`v1.16.2`, not `1.16.2`).
- Image scan returns a row for every container, including current images and failed lookups.
- `metadata` is filled in (timestamp, duration, cluster name, namespaces, scan types); rows get `id` and `last_checked`.
- YAML output uses the same snake_case keys as JSON.
- `confidence` and `security_risk` are omitted until they are computed.
- Errors print once to stderr, without the usage text; table notes moved to stderr.
- A scan that can't read the cluster now fails (exit 3) instead of printing an empty table with exit 0. ArgoCD and Flux list errors are reported instead of being swallowed.
- ArgoCD git sources: Chart.yaml is parsed with a real YAML parser (flush-left dependency lists were mis-read).
- `compat cluster` checks chart names (not release names), reports `unknown` (not `incompatible`) for charts the engine doesn't track, and URL-escapes names and versions.
- ArgoCD: a range or wildcard `targetRevision` (`18.*`) reports the version the controller resolved it to (`status.sync.revision(s)`). Schemeless OCI chart sources (`repoURL: registry-1.docker.io/bitnamicharts`) report `oci_not_supported`. Git-source charts with no dependencies report `not_a_chart_repo` instead of a bare `unknown`.
- Flux: the current version and chart name come from what helm-controller deployed (`status.history`, or `status.lastAppliedRevision` on v2beta1), so ranges, `chartRef` and git-path charts report the real chart. Charts built from a GitRepository or Bucket report `not_a_chart_repo`.
- `scan --all` lists each Flux-managed Helm release once (as the Flux row), not twice.
- Image scan also covers CronJobs, Jobs and standalone Pods (a Pod or Job owned by a scanned workload is not repeated); rows carry a `workload_kind` label. Listing them needs read access to pods, jobs and cronjobs.
- Image tags with a variant suffix (`3.12-slim`, `1.27.0-alpine3.21`) are compared only with tags of the same variant, instead of being read as pre-releases.
- Charts found through Artifact Hub report the chart repository's own URL instead of `artifacthub://<repo>` when Artifact Hub lists it.
- `kubuto` with no command prints the usage to stderr and exits 2 instead of 0.
- The MCP server is built on the official Go SDK (`github.com/modelcontextprotocol/go-sdk`) and speaks MCP 2026-07-28 and earlier revisions back to 2024-11-05. Tool arguments and results are validated against their JSON Schemas.
- Dependencies updated and pinned exactly: Go 1.27, `k8s.io/client-go` v0.38.0, cobra v1.10.2, viper v1.21.0; `gopkg.in/yaml.v3` replaced by its maintained successor `go.yaml.in/yaml/v3`. CI actions are pinned by commit SHA and GoReleaser by version; Dependabot keeps both current.
- Helm release records are decoded directly instead of through the Helm SDK, which removes most of the dependency tree.

### Removed
- `scan --watch`, `--dry-run` and `--no-cache`: they never did anything.

### Deprecated
- `--security-only`: security risk isn't computed yet, so it returns no rows.
