// Package api is kubuto's library entry point. The `kubuto scan` command
// and the MCP server both call Scan, so the CLI and an agent always get
// the same rows, statistics and errors for the same inputs.
package api

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/go-logr/logr"

	"github.com/akshatsinha007/kubuto/internal/client"
	"github.com/akshatsinha007/kubuto/internal/config"
	"github.com/akshatsinha007/kubuto/internal/errs"
	"github.com/akshatsinha007/kubuto/internal/output"
	"github.com/akshatsinha007/kubuto/internal/scanner"
	"github.com/akshatsinha007/kubuto/pkg/types"
)

// GitOps provider values accepted by Options.GitOpsProvider.
const (
	GitOpsNone   = "none"
	GitOpsArgoCD = "argocd"
	GitOpsFlux   = "flux"
	GitOpsAll    = scanner.GitOpsProviderAll
)

// ValidSortFields lists the values Options.SortBy accepts.
var ValidSortFields = []string{"name", "namespace", "status", "risk", "destination"}

// ValidStatusFilters lists the shorthand values Options.Filters accepts.
// The full update_status names (e.g. "minor-available") are accepted too.
var ValidStatusFilters = []string{"current", "patch", "minor", "major", "deprecated", "unknown", "digest-update", "pinned-digest"}

// Options controls a scan. Zero values mean "use the config file /
// default". Cluster credentials come only from Config (kubeconfig path
// and context) and the environment — never from per-request input.
type Options struct {
	// Config is the loaded kubuto config. Required.
	Config *config.Config
	// Kubeconfig overrides Config.Cluster.Kubeconfig when non-empty.
	Kubeconfig string

	// ScanTypes selects resource kinds: "helm", "image".
	ScanTypes []string
	// GitOpsProvider adds GitOps sources: "", "none", "argocd", "flux", "all".
	GitOpsProvider  string
	GitOpsNamespace string
	// Namespaces restricts the scan; empty means cluster-wide (or the
	// config file's include list).
	Namespaces []string
	// K8sVersion overrides the auto-detected cluster version.
	K8sVersion string

	// Post-scan shaping.
	Filters            []string
	SecurityOnly       bool
	DestinationCluster string
	SortBy             string

	// Concurrency caps network lookups per scanner (0 = config/default).
	Concurrency int
	// Timeout bounds the whole scan (0 = no limit beyond ctx).
	Timeout time.Duration

	DefaultGitAuth client.GitAuth
	Logger         logr.Logger
	// Version is the kubuto build version stamped into the result.
	Version string
}

// Validate checks the options that don't need the cluster. It returns an
// INVALID_INPUT *errs.Error.
func (o Options) Validate() error {
	if o.Config == nil {
		return errs.InvalidInput("config is required")
	}
	for _, t := range o.ScanTypes {
		if !scanner.IsValidScanType(t) {
			return errs.InvalidInput(
				"--type %q is not a valid resource type. Valid values: %v. "+
					"To scan ArgoCD or Flux sources use --gitops argocd|flux, or --all to combine helm + GitOps in one pass.",
				t, scanner.ValidScanTypes)
		}
	}
	switch o.GitOpsProvider {
	case "", GitOpsNone, GitOpsArgoCD, GitOpsFlux, GitOpsAll:
	default:
		return errs.InvalidInput("gitops %q is not valid. Valid values: none, argocd, flux, all", o.GitOpsProvider)
	}
	if o.SortBy != "" && !contains(ValidSortFields, o.SortBy) {
		return errs.InvalidInput("sort-by %q is not valid. Valid values: %s", o.SortBy, strings.Join(ValidSortFields, ", "))
	}
	for _, f := range o.Filters {
		v := strings.ToLower(strings.TrimSpace(f))
		if !contains(ValidStatusFilters, strings.TrimSuffix(v, "-available")) && !contains(ValidStatusFilters, v) {
			return errs.InvalidInput("filter %q is not valid. Valid values: %s", f, strings.Join(ValidStatusFilters, ", "))
		}
	}
	if o.Concurrency < 0 {
		return errs.InvalidInput("concurrency must be 0 or more, got %d", o.Concurrency)
	}
	if o.Timeout < 0 {
		return errs.InvalidInput("timeout must be 0 or more, got %s", o.Timeout)
	}
	return nil
}

// Scan discovers deployed charts (and optionally images) and resolves
// their latest versions. It returns a result even when some scanners
// failed: the failures are in result.Errors with codes, and Assess tells
// the caller whether the result is complete, partial or unusable. A
// non-nil error means no result could be produced at all (bad input, no
// usable kubeconfig).
func Scan(ctx context.Context, opts Options) (*types.ScanResult, error) {
	if err := opts.Validate(); err != nil {
		return nil, err
	}
	start := time.Now()

	if opts.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, opts.Timeout)
		defer cancel()
	}

	cfg := opts.Config
	if len(opts.Namespaces) > 0 {
		cfg.Scanning.Namespaces.Include = opts.Namespaces
	}
	if opts.Kubeconfig != "" {
		cfg.Cluster.Kubeconfig = opts.Kubeconfig
	}
	logger := opts.Logger
	if logger.GetSink() == nil {
		logger = logr.Discard()
	}

	k8sVersion := opts.K8sVersion
	if k8sVersion == "" {
		if kc, err := client.NewKubeClient(&cfg.Cluster); err == nil {
			if v, err := client.GetClusterK8sVersion(kc); err == nil {
				k8sVersion = v
			} else {
				logger.V(1).Info("Failed to detect K8s version", "error", err)
			}
		}
	}

	concurrency := opts.Concurrency
	if concurrency == 0 {
		concurrency = cfg.Scanning.Concurrency
	}

	result, err := scanner.RunClusterScan(ctx, scanner.ClusterScanParams{
		Config:          cfg,
		Logger:          logger,
		GitOpsProvider:  opts.GitOpsProvider,
		GitOpsNamespace: opts.GitOpsNamespace,
		ScanTypes:       opts.ScanTypes,
		K8sVersion:      k8sVersion,
		Version:         opts.Version,
		DefaultGitAuth:  opts.DefaultGitAuth,
		Concurrency:     concurrency,
	})
	if err != nil {
		if e, ok := errs.As(err); ok {
			return nil, e
		}
		return nil, errs.FromKube(err)
	}

	Finalize(result, opts, start)
	return result, nil
}

// Finalize applies filters, destination selection and sorting, assigns
// row ids, recomputes statistics and fills timing metadata. Exported so
// callers that build a ScanResult another way (compat cluster) shape it
// identically.
func Finalize(result *types.ScanResult, opts Options, start time.Time) {
	result.Resources = output.FilterResources(result.Resources, opts.Filters, opts.SecurityOnly)
	result.Resources = output.FilterByDestination(result.Resources, opts.DestinationCluster)
	sortBy := opts.SortBy
	if sortBy == "" {
		sortBy = "name"
	}
	result.Resources = output.SortResources(result.Resources, sortBy)
	if result.Resources == nil {
		result.Resources = []types.Resource{}
	}
	assignIDs(result.Resources)
	ComputeStatistics(result)

	if !start.IsZero() {
		result.Metadata.Timestamp = start.UTC()
		result.Metadata.Duration = time.Since(start).Round(time.Millisecond).String()
		for i := range result.Resources {
			if result.Resources[i].LastChecked.IsZero() {
				result.Resources[i].LastChecked = result.Metadata.Timestamp
			}
		}
	}
	if result.Metadata.Namespaces == nil {
		result.Metadata.Namespaces = []string{}
	}
	if result.Metadata.ScanTypes == nil {
		result.Metadata.ScanTypes = []string{}
	}
}

// ComputeStatistics recounts the statistics block from result.Resources,
// keeping FailedScans (which comes from the scanners) as is.
func ComputeStatistics(result *types.ScanResult) {
	failed := result.Statistics.FailedScans
	st := types.ScanStats{TotalResources: len(result.Resources), FailedScans: failed}
	for _, r := range result.Resources {
		switch r.UpdateStatus {
		case types.UpdateStatusCurrent:
			st.CurrentResources++
		case types.UpdateStatusPatch, types.UpdateStatusMinor, types.UpdateStatusMajor,
			types.UpdateStatusDeprecated, types.UpdateStatusDigestUpdateAvailable:
			st.UpdatesAvailable++
		case types.UpdateStatusUnknown, "":
			st.UnknownResources++
		}
		if r.SecurityRisk != types.SecurityRiskNone && r.SecurityRisk != "" {
			st.SecurityIssues++
		}
	}
	result.Statistics = st
}

// assignIDs gives every row a stable id: type/namespace/name, plus the
// workload and container for images (the same image can run in several
// workloads). Duplicates get a numeric suffix so ids stay unique.
func assignIDs(resources []types.Resource) {
	seen := map[string]int{}
	for i := range resources {
		r := &resources[i]
		if r.ID != "" {
			continue
		}
		parts := []string{string(r.Type), r.Namespace}
		if r.Type == types.ResourceTypeImage {
			if w := r.Labels["workload"]; w != "" {
				parts = append(parts, w)
			}
			if c := r.Labels["container"]; c != "" {
				parts = append(parts, c)
			}
		}
		parts = append(parts, r.Name)
		id := strings.Join(parts, "/")
		if n := seen[id]; n > 0 {
			seen[id] = n + 1
			id = fmt.Sprintf("%s#%d", id, n+1)
		} else {
			seen[id] = 1
		}
		r.ID = id
	}
}

// Assess classifies a finished scan:
//
//   - nil when the scan completed without errors;
//   - a CLUSTER_UNREACHABLE / FORBIDDEN / AUTH_REQUIRED / TIMEOUT error
//     when every scanner failed and nothing was found — the result
//     carries no usable information;
//   - a PARTIAL_RESULT error otherwise (rows are present but some
//     scanners or namespaces failed).
func Assess(result *types.ScanResult) *errs.Error {
	if result == nil || len(result.Errors) == 0 {
		return nil
	}
	allFailed := len(result.Metadata.ScanTypes) > 0 && result.Statistics.FailedScans >= len(result.Metadata.ScanTypes)
	if allFailed && len(result.Resources) == 0 {
		first := result.Errors[0]
		code := errs.Code(first.Code)
		switch code {
		case errs.CodeClusterUnreachable, errs.CodeForbidden, errs.CodeAuthRequired, errs.CodeTimeout:
		default:
			code = errs.CodeInternal
		}
		e := errs.New(code, first.Message, first.Err)
		e.Retryable = first.Retryable
		e.RetryAfter = time.Duration(first.RetryAfterSeconds) * time.Second
		return e
	}
	codes := map[string]bool{}
	var list []string
	for _, e := range result.Errors {
		if !codes[e.Code] {
			codes[e.Code] = true
			list = append(list, e.Code)
		}
	}
	sort.Strings(list)
	e := errs.New(errs.CodePartialResult, fmt.Sprintf(
		"%d scanner error(s) (%s); results are incomplete", len(result.Errors), strings.Join(list, ", ")), nil)
	e.Retryable = true
	return e
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}
