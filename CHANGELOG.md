# Changelog

## Unreleased

### Added
- `kubuto mcp`: MCP server over stdio with `scan_cluster`, `get_latest_chart_version`, and (when an engine API key is configured) `check_compat` and `compat_cluster`. Publishes the scan result JSON Schema as `kubuto://schema/scan-result`.
- Rows: `chart` (chart name, which can differ from the release name) and `status_reason` (why a row is `unknown`).
- `statistics.unknown_resources`; `failed_scans` is now counted.
- Structured errors in `errors[]` (`code`, `scanner`, `namespace`, `resource`, `retryable`, `retry_after_seconds`) and documented exit codes (0 ok, 1 unexpected, 2 invalid input, 3 cluster unreachable/forbidden, 4 partial results).
- `-o json` prints `{"error": {...}}` on stdout for fatal errors.
- `pkg/api.Scan` library entry point.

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

### Removed
- `scan --watch`, `--dry-run` and `--no-cache`: they never did anything.

### Deprecated
- `--security-only`: security risk isn't computed yet, so it returns no rows.
