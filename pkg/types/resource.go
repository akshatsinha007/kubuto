package types

import "time"

// Resource represents any scannable Kubernetes resource
type Resource struct {
	ID             string       `json:"id" yaml:"id"`
	Name           string       `json:"name" yaml:"name"`
	Namespace      string       `json:"namespace" yaml:"namespace"`
	Type           ResourceType `json:"type" yaml:"type"`
	CurrentVersion string       `json:"current_version" yaml:"current_version"`
	LatestVersion  string       `json:"latest_version" yaml:"latest_version"`
	LatestMinor    string       `json:"latest_minor" yaml:"latest_minor"`
	LatestPatch    string       `json:"latest_patch" yaml:"latest_patch"`
	// LatestPrerelease is the highest pre-release version newer than the
	// current (or latest stable) version, exactly as published. Omitted
	// when the source has no newer pre-release.
	LatestPrerelease string            `json:"latest_prerelease,omitempty" yaml:"latest_prerelease,omitempty"`
	Repository       string            `json:"repository" yaml:"repository"`
	UpdateStatus     UpdateStatus      `json:"update_status" yaml:"update_status"`
	Labels           map[string]string `json:"labels" yaml:"labels"`
	Annotations      map[string]string `json:"annotations" yaml:"annotations"`
	LastChecked      time.Time         `json:"last_checked" yaml:"last_checked"`

	// Chart is the chart name the row resolves to (Helm release's
	// Chart.yaml name, ArgoCD source chart, Flux chart spec). It can
	// differ from Name, which is the release / Application / HelmRelease
	// name. Empty for container images and for rows whose chart could
	// not be determined.
	Chart string `json:"chart,omitempty" yaml:"chart,omitempty"`

	// StatusReason explains an `unknown` (or otherwise incomplete) row
	// with one of the StatusReason* constants, so a reader can tell "the
	// lookup was blocked" from "the repo doesn't have this chart" without
	// parsing logs. Empty when the row resolved normally.
	StatusReason StatusReason `json:"status_reason,omitempty" yaml:"status_reason,omitempty"`

	// SecurityRisk and Confidence are reserved: no scanner computes them
	// yet, so they are omitted from output rather than reported as a
	// misleading "no risk" / "zero confidence" answer.
	SecurityRisk SecurityRisk `json:"security_risk,omitempty" yaml:"security_risk,omitempty"`
	Confidence   float64      `json:"confidence,omitempty" yaml:"confidence,omitempty"`

	// Compatibility fields (populated when engine is available)
	CompatStatus    CompatStatus `json:"compat_status,omitempty" yaml:"compat_status,omitempty"`
	TargetVersion   string       `json:"target_version,omitempty" yaml:"target_version,omitempty"`
	MigrationAction string       `json:"migration_action,omitempty" yaml:"migration_action,omitempty"`

	// CompatStale propagates the engine's `is_stale` flag end-to-end so
	// users can tell when a "compatible" verdict was based on a row the
	// engine has not re-scraped recently. Output formatters should render
	// a warning marker when this is true.
	CompatStale bool `json:"compat_stale,omitempty" yaml:"compat_stale,omitempty"`
	// CompatSource carries the engine's source URL (vendor docs / release
	// notes) for the verdict, so users can verify the answer themselves.
	CompatSource string `json:"compat_source,omitempty" yaml:"compat_source,omitempty"`
	// CompatError captures any transport / parsing error returned by the
	// engine for this resource. The scan as a whole still succeeds; we
	// just couldn't classify this one row. Helpful for debugging in CI.
	CompatError string `json:"compat_error,omitempty" yaml:"compat_error,omitempty"`

	// DestinationServer/DestinationNamespace identify which cluster this
	// resource is actually deployed to, for ArgoCD-sourced rows where the
	// Application CR (and thus `Namespace` above) lives in the ArgoCD
	// control-plane cluster, not necessarily the same cluster the
	// workload runs on. ArgoCD Applications set spec.destination.server
	// XOR spec.destination.name (rarely both) — DestinationServer holds
	// whichever one the Application specified. Empty for non-ArgoCD
	// resource types.
	DestinationServer    string `json:"destination_server,omitempty" yaml:"destination_server,omitempty"`
	DestinationNamespace string `json:"destination_namespace,omitempty" yaml:"destination_namespace,omitempty"`

	// GeneratedBy names the ArgoCD ApplicationSet that generated this
	// resource's Application (via an ownerReference of Kind
	// "ApplicationSet"), when one exists. Deliberately JSON/export-only —
	// not rendered as a table column — to avoid cluttering the default
	// table view for the common case (most Applications aren't
	// ApplicationSet-generated). Empty for non-ArgoCD resource types and
	// for standalone Applications.
	GeneratedBy string `json:"generated_by,omitempty" yaml:"generated_by,omitempty"`

	// ManagedRelease is "<namespace>/<name>" of the Helm release a GitOps
	// row installs on the scanned cluster (Flux helm-controller writes
	// ordinary Helm release records). The scan uses it to drop the
	// duplicate helm-chart row for the same release; it is not output.
	ManagedRelease string `json:"-" yaml:"-"`
}

type ResourceType string

const (
	ResourceTypeHelmChart   ResourceType = "helm-chart"
	ResourceTypeImage       ResourceType = "container-image"
	ResourceTypeArgoApp     ResourceType = "argocd-application"
	ResourceTypeFluxRelease ResourceType = "flux-helmrelease"
	ResourceTypeFluxRepo    ResourceType = "flux-gitrepository"
)

type UpdateStatus string

const (
	UpdateStatusCurrent               UpdateStatus = "current"
	UpdateStatusPatch                 UpdateStatus = "patch-available"
	UpdateStatusMinor                 UpdateStatus = "minor-available"
	UpdateStatusMajor                 UpdateStatus = "major-available"
	UpdateStatusUnknown               UpdateStatus = "unknown"
	UpdateStatusDeprecated            UpdateStatus = "deprecated"
	UpdateStatusDigestUpdateAvailable UpdateStatus = "digest-update-available"
	UpdateStatusPinnedDigest          UpdateStatus = "pinned-digest"
)

type SecurityRisk string

const (
	SecurityRiskNone     SecurityRisk = "none"
	SecurityRiskLow      SecurityRisk = "low"
	SecurityRiskMedium   SecurityRisk = "medium"
	SecurityRiskHigh     SecurityRisk = "high"
	SecurityRiskCritical SecurityRisk = "critical"
)

type CompatStatus string

const (
	CompatStatusCompatible   CompatStatus = "compatible"
	CompatStatusIncompatible CompatStatus = "incompatible"
	CompatStatusDeprecated   CompatStatus = "deprecated"
	CompatStatusUnknown      CompatStatus = "unknown"
	CompatStatusNeedsGitOps  CompatStatus = "needs-gitops"
)

// StatusReason is a machine-readable explanation for a row that could not
// be fully resolved (usually UpdateStatus "unknown"). The set is open:
// new values may be added, so readers should treat unrecognised values
// as "unknown for some other reason".
type StatusReason string

const (
	// The chart comes from an OCI registry; latest-version lookup is not
	// supported for OCI yet.
	StatusReasonOCINotSupported StatusReason = "oci_not_supported"
	// The repository answered 401/403: it needs credentials kubuto
	// doesn't have.
	StatusReasonPrivateRepo StatusReason = "private_repo"
	// The source is a git revision rather than a chart version (a
	// non-Helm source, or the Chart.yaml could not be fetched).
	StatusReasonGitPinned StatusReason = "git_pinned"
	// The chart repository (or registry) could not be reached, or did
	// not serve an index.
	StatusReasonRepoUnreachable StatusReason = "repo_unreachable"
	// The repository was reached but does not list this chart.
	StatusReasonChartNotInRepo StatusReason = "chart_not_in_repo"
	// No repository could be determined for the chart.
	StatusReasonRepoUnknown StatusReason = "repo_unknown"
	// The current version could not be read as a version.
	StatusReasonVersionUnparseable StatusReason = "version_unparseable"
	// The image uses a floating tag (`latest`, `stable`, `lts-alpine`)
	// that names no version, so there is nothing to compare. Pin a
	// versioned tag or a digest to get update checks.
	StatusReasonFloatingTag StatusReason = "floating_tag"
	// The current version is a semver range (Flux `>=1.0.0 <2.0.0`), so
	// there is no single deployed version to compare.
	StatusReasonVersionRange StatusReason = "version_range"
	// The GitOps source object (HelmRepository, OCIRepository, ...) that
	// the release points at does not exist or could not be read.
	StatusReasonSourceNotFound StatusReason = "source_not_found"
	// The source is a git repository, not a Helm chart repository.
	StatusReasonNotAChartRepo StatusReason = "not_a_chart_repo"
)
