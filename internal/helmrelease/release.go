// Package helmrelease holds the subset of Helm's release record that
// kubuto reads. Helm stores each release revision as JSON (gzipped and
// base64-encoded) in a `sh.helm.release.v1.*` Secret; kubuto only needs
// the name, namespace, status and chart metadata from it.
//
// Defining these few fields here, instead of importing the Helm SDK,
// keeps kubuto off Helm's large dependency graph. The JSON field names
// match Helm's (helm.sh/helm/v3/pkg/release and pkg/chart), which have
// been stable since Helm 3.0 and are unchanged in Helm 4's v1 release
// format.
package helmrelease

// Status is a release's lifecycle state.
type Status string

// Release statuses, as Helm writes them.
const (
	StatusUnknown         Status = "unknown"
	StatusDeployed        Status = "deployed"
	StatusUninstalled     Status = "uninstalled"
	StatusSuperseded      Status = "superseded"
	StatusFailed          Status = "failed"
	StatusUninstalling    Status = "uninstalling"
	StatusPendingInstall  Status = "pending-install"
	StatusPendingUpgrade  Status = "pending-upgrade"
	StatusPendingRollback Status = "pending-rollback"
)

// Release is one revision of a Helm release.
type Release struct {
	Name      string `json:"name,omitempty"`
	Info      *Info  `json:"info,omitempty"`
	Chart     *Chart `json:"chart,omitempty"`
	Version   int    `json:"version,omitempty"`
	Namespace string `json:"namespace,omitempty"`
}

// Info is the release's status block.
type Info struct {
	Status      Status `json:"status,omitempty"`
	Description string `json:"description,omitempty"`
}

// Chart is the chart a release was installed from.
type Chart struct {
	Metadata *Metadata `json:"metadata,omitempty"`
}

// Name returns the chart's name, or "" when metadata is missing.
func (c *Chart) Name() string {
	if c == nil || c.Metadata == nil {
		return ""
	}
	return c.Metadata.Name
}

// Metadata is the chart's Chart.yaml content (the fields kubuto uses).
type Metadata struct {
	Name        string            `json:"name,omitempty"`
	Version     string            `json:"version,omitempty"`
	AppVersion  string            `json:"appVersion,omitempty"`
	Description string            `json:"description,omitempty"`
	Home        string            `json:"home,omitempty"`
	Sources     []string          `json:"sources,omitempty"`
	Annotations map[string]string `json:"annotations,omitempty"`
	Deprecated  bool              `json:"deprecated,omitempty"`
}

// String returns the status as Helm writes it.
func (s Status) String() string { return string(s) }
