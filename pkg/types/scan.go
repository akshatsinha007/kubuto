package types

import "time"

// ScanResult encapsulates the complete scan operation result
type ScanResult struct {
	Metadata   ScanMetadata `json:"metadata" yaml:"metadata"`
	Resources  []Resource   `json:"resources" yaml:"resources"`
	Statistics ScanStats    `json:"statistics" yaml:"statistics"`
	Errors     []ScanError  `json:"errors,omitempty" yaml:"errors,omitempty"`
}

// ScanMetadata contains metadata about a scan.
type ScanMetadata struct {
	Timestamp     time.Time `json:"timestamp" yaml:"timestamp"`
	Duration      string    `json:"duration" yaml:"duration"`
	ClusterName   string    `json:"cluster_name" yaml:"cluster_name"`
	KubutoVersion string    `json:"kubuto_version" yaml:"kubuto_version"`
	// Namespaces the scan was restricted to. Empty means cluster-wide.
	Namespaces []string `json:"namespaces" yaml:"namespaces"`
	// ScanTypes lists the scanners that ran (helm, image, argocd, flux).
	ScanTypes []string `json:"scan_types" yaml:"scan_types"`
}

// ScanStats contains statistics about a scan.
type ScanStats struct {
	TotalResources   int `json:"total_resources" yaml:"total_resources"`
	CurrentResources int `json:"current_resources" yaml:"current_resources"`
	// UpdatesAvailable counts rows with a known newer version (patch,
	// minor, major, deprecated or digest update). Rows whose status is
	// unknown are counted in UnknownResources instead.
	UpdatesAvailable int `json:"updates_available" yaml:"updates_available"`
	UnknownResources int `json:"unknown_resources" yaml:"unknown_resources"`
	SecurityIssues   int `json:"security_issues" yaml:"security_issues"`
	// FailedScans counts scanners (helm, image, argocd, flux) that hit at
	// least one error. Their rows may still be partially present.
	FailedScans int `json:"failed_scans" yaml:"failed_scans"`
}

// ScanError represents an error that occurred during a scan. Code is one
// of the documented error codes (see README "Errors and exit codes").
type ScanError struct {
	Code      string `json:"code" yaml:"code"`
	Message   string `json:"message" yaml:"message"`
	Scanner   string `json:"scanner,omitempty" yaml:"scanner,omitempty"`
	Namespace string `json:"namespace,omitempty" yaml:"namespace,omitempty"`
	Resource  string `json:"resource,omitempty" yaml:"resource,omitempty"`
	Retryable bool   `json:"retryable" yaml:"retryable"`
	// RetryAfterSeconds is set for RATE_LIMITED errors when the server
	// said how long to wait.
	RetryAfterSeconds int   `json:"retry_after_seconds,omitempty" yaml:"retry_after_seconds,omitempty"`
	Err               error `json:"-" yaml:"-"` // The actual error, not marshalled
}
