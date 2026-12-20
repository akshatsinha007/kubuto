package scanner

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/Masterminds/semver/v3"
	release "github.com/akshatsinha007/kubuto/internal/helmrelease"
	"github.com/go-logr/logr"
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/akshatsinha007/kubuto/internal/client"
	"github.com/akshatsinha007/kubuto/internal/version"
	"github.com/akshatsinha007/kubuto/pkg/types"
)

const (
	// artifactHubRepoAnnotation is a common annotation key used by Helm to store the repository name.
	artifactHubRepoAnnotation = "artifacthub.io/repository-name"
)

// HelmScanner is a scanner for Helm releases.
type HelmScanner struct {
	kubeClient        kubernetes.Interface
	artifactHubClient *client.ArtifactHubClient
	helmClient        *client.HelmClient
	logger            logr.Logger
}

// NewHelmScanner creates a new Helm scanner with its dependencies.
func NewHelmScanner(kc kubernetes.Interface, ahc *client.ArtifactHubClient, hc *client.HelmClient, logger logr.Logger) *HelmScanner {
	return &HelmScanner{
		kubeClient:        kc,
		artifactHubClient: ahc,
		helmClient:        hc,
		logger:            logger,
	}
}

// Name returns the name of the scanner.
func (s *HelmScanner) Name() string {
	return "Helm"
}

// Scan discovers Helm releases in the cluster and checks for updates.
func (s *HelmScanner) Scan(ctx context.Context, opts ScanOptions) ([]types.Resource, error) {
	var resources []types.Resource

	namespaces := opts.Namespaces
	if len(namespaces) == 0 {
		namespaces = []string{v1.NamespaceAll}
	}

	var listErrs []error
	for _, ns := range namespaces {
		secrets, err := paginatedSecretList(ctx, s.kubeClient.CoreV1().Secrets(ns).List, metav1.ListOptions{
			LabelSelector: "owner=helm",
		})
		if err != nil {
			// Keep scanning the other namespaces; the coordinator reports
			// this as a classified error alongside whatever we found.
			listErrs = append(listErrs, &ListError{Namespace: ns, Resource: "secrets", Err: err})
			continue
		}

		var deployed []*release.Release
		for _, secret := range secrets {
			rel, err := s.decodeRelease(secret.Data["release"])
			if err != nil {
				s.logger.V(1).Info("Error decoding release from secret", "namespace", secret.Namespace, "name", secret.Name, "error", err)
				continue
			}

			if rel.Info.Status != release.StatusDeployed {
				continue
			}

			deployed = append(deployed, rel)
		}

		// processRelease does real network lookups (ArtifactHub, chart
		// repo index.yaml) — run up to opts.concurrency() of them at once
		// instead of one release at a time. Decoding/status-filtering
		// above stays sequential since it's cheap and purely local.
		resources = append(resources, parallelMap(deployed, opts.concurrency(), func(rel *release.Release) types.Resource {
			return s.processRelease(ctx, rel, opts)
		})...)
	}

	return resources, errors.Join(listErrs...)
}

// processRelease takes a single Helm release and returns a populated Resource.
func (s *HelmScanner) processRelease(ctx context.Context, rel *release.Release, opts ScanOptions) types.Resource {
	chartName := rel.Chart.Metadata.Name
	currentVersionStr := rel.Chart.Metadata.Version

	res := types.Resource{
		Name:           rel.Name,
		Namespace:      rel.Namespace,
		Type:           types.ResourceTypeHelmChart,
		CurrentVersion: currentVersionStr,
		Chart:          chartName,
		UpdateStatus:   types.UpdateStatusUnknown, // Default status
	}

	currentVersion, err := version.Parse(currentVersionStr)
	if err != nil {
		s.logger.V(1).Info("Error parsing current version for release", "release", res.Name, "version", currentVersionStr, "error", err)
		res.StatusReason = unparseableVersionReason(currentVersionStr)
		return res
	}

	// Strategy 1: Check for Artifact Hub annotation for the repository name.
	if repoName, ok := rel.Chart.Metadata.Annotations[artifactHubRepoAnnotation]; ok {
		s.logger.V(1).Info("Strategy 1: Found chart in Artifact Hub via annotation", "release", res.Name, "repo", repoName)
		res.Repository = fmt.Sprintf("artifacthub://%s", repoName)
		pkg, err := s.artifactHubClient.GetChart(ctx, repoName, chartName)
		if err != nil {
			s.logger.V(1).Info("Error getting versions from Artifact Hub", "repo", repoName, "chart", chartName, "error", err)
			res.StatusReason = reasonFromLookupError(err)
			return res // Return with unknown status
		}
		res.Repository = artifactHubRepoDisplay(repoName, pkg.RepoURL)
		s.analyzeVersions(&res, currentVersion, pkg.Versions)
		return res
	}

	// Strategy 2: Check the 'sources' field in Chart.yaml.
	s.logger.V(1).Info("Strategy 2: Checking 'sources' field in Chart.yaml", "release", res.Name)
	var failedRepo string
	var failedReason types.StatusReason
	recordFailure := func(repoURL string, err error) {
		reason := reasonFromLookupError(err)
		if reasonPriority(reason) > reasonPriority(failedReason) {
			failedRepo = repoURL
			failedReason = reason
		}
	}
	for _, sourceURL := range rel.Chart.Metadata.Sources {
		repoURL := sourceURL
		// Handle index.yaml URLs
		if strings.HasSuffix(repoURL, "/index.yaml") {
			repoURL = strings.TrimSuffix(repoURL, "/index.yaml")
		}

		// Handle GitHub URLs -> GitHub Pages
		if strings.HasPrefix(repoURL, "https://github.com/") {
			parts := strings.Split(strings.TrimPrefix(repoURL, "https://github.com/"), "/")
			if len(parts) >= 2 {
				repoURL = fmt.Sprintf("https://%s.github.io/%s", parts[0], parts[1])
			}
		}

		s.logger.V(1).Info("Attempting to find chart in source repository", "originalSource", sourceURL, "derivedRepoURL", repoURL, "chart", chartName)
		versions, err := s.helmClient.GetChartVersions(ctx, repoURL, chartName)
		if err == nil {
			s.logger.V(1).Info("Found chart in source repository", "repoURL", repoURL)
			res.Repository = repoURL
			s.analyzeVersions(&res, currentVersion, versions)
			return res
		}
		s.logger.V(1).Info("Error reading source repository", "repoURL", repoURL, "chart", chartName, "error", err)
		recordFailure(repoURL, err)
	}

	// Strategy 3: Check configured custom repositories by URL.
	s.logger.V(1).Info("Strategy 3: Checking configured custom repositories", "release", res.Name)
	if opts.Config != nil && opts.Config.Scanning.Helm.CustomRepos != nil {
		for _, customRepo := range opts.Config.Scanning.Helm.CustomRepos {
			s.logger.V(1).Info("Attempting to find chart in custom repository", "repoURL", customRepo.URL, "chart", chartName)
			versions, err := s.helmClient.GetChartVersions(ctx, customRepo.URL, chartName)
			if err == nil {
				// Found it!
				res.Repository = customRepo.URL
				s.analyzeVersions(&res, currentVersion, versions)
				return res // Stop after finding the first match.
			}
			s.logger.V(1).Info("Error reading custom repository", "repoURL", customRepo.URL, "chart", chartName, "error", err)
			recordFailure(customRepo.URL, err)
		}
	}

	// Strategy 4: Fallback to Artifact Hub search
	s.logger.V(1).Info("Strategy 4: Falling back to Artifact Hub search", "release", res.Name, "chart", chartName)
	repoName, officialChartName, err := s.artifactHubClient.SearchChart(ctx, chartName)
	if err == nil {
		s.logger.V(1).Info("Found chart on Artifact Hub", "chart", chartName, "repo", repoName)
		pkg, verr := s.artifactHubClient.GetChart(ctx, repoName, officialChartName)
		if verr == nil {
			res.Repository = artifactHubRepoDisplay(repoName, pkg.RepoURL)
			s.analyzeVersions(&res, currentVersion, pkg.Versions)
			return res
		}
		s.logger.V(1).Info("Error getting versions from Artifact Hub after successful search", "repo", repoName, "chart", officialChartName, "error", verr)
		if failedReason != "" {
			// The chart's own source failed earlier; that is the more
			// actionable reason than a secondary Artifact Hub error.
			res.Repository = failedRepo
			res.StatusReason = failedReason
		} else {
			res.StatusReason = reasonFromLookupError(verr)
		}
		return res
	}

	s.logger.V(1).Info("Could not determine repository for chart", "chart", chartName, "release", res.Name)
	switch {
	case failedReason != "":
		// Keep the reason and repository URL from the explicit source
		// lookup (e.g. private_repo on a 401) instead of downgrading it to
		// repo_unknown when the Artifact Hub fallback also misses.
		res.Repository = failedRepo
		res.StatusReason = failedReason
	case err != nil && !errors.Is(err, client.ErrChartNotFound):
		// The last resort (Artifact Hub search) itself failed — we don't
		// know whether the chart exists anywhere.
		res.StatusReason = reasonFromLookupError(err)
	default:
		res.StatusReason = types.StatusReasonRepoUnknown
	}
	return res
}

// analyzeVersions performs the version comparison and populates the resource.
func (s *HelmScanner) analyzeVersions(res *types.Resource, currentVer *semver.Version, availableStr []string) {
	s.logger.V(1).Info("Analyzing versions", "release", res.Name, "availableVersions", availableStr)
	availableVers := version.StringsToVersions(availableStr)
	latest, latestMinor, latestPatch := version.Resolve(currentVer, availableVers)

	if latest != nil {
		res.LatestVersion = latest.Original()
		res.UpdateStatus = version.Compare(currentVer, latest)
	} else {
		res.UpdateStatus = types.UpdateStatusCurrent
	}

	if latestMinor != nil {
		res.LatestMinor = latestMinor.Original()
	}
	if latestPatch != nil {
		res.LatestPatch = latestPatch.Original()
	}
	floor := currentVer
	if latest != nil {
		floor = latest
	}
	if pre := version.LatestPrerelease(floor, availableVers); pre != nil {
		res.LatestPrerelease = pre.Original()
	}
}

// Validate checks if the scanner can run.
func (s *HelmScanner) Validate(ctx context.Context) error {
	if s.kubeClient == nil {
		return fmt.Errorf("kubernetes client is not initialized")
	}
	if s.artifactHubClient == nil {
		return fmt.Errorf("artifact hub client is not initialized")
	}
	if s.helmClient == nil {
		return fmt.Errorf("helm client is not initialized")
	}
	return nil
}

// Cleanup performs any cleanup actions.
func (s *HelmScanner) Cleanup() error {
	return nil
}

// decodeRelease decodes the gzipped, base64-encoded release data from a secret.
func (s *HelmScanner) decodeRelease(data []byte) (*release.Release, error) {
	b, err := base64.StdEncoding.DecodeString(string(data))
	if err != nil {
		return nil, fmt.Errorf("failed to base64 decode release data: %w", err)
	}

	r, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		return nil, fmt.Errorf("failed to create gzip reader: %w", err)
	}
	defer r.Close()

	d, err := io.ReadAll(r)
	if err != nil {
		return nil, fmt.Errorf("failed to decompress release data: %w", err)
	}

	var rel release.Release
	if err := json.Unmarshal(d, &rel); err != nil {
		return nil, fmt.Errorf("failed to unmarshal release JSON: %w", err)
	}
	return &rel, nil
}

// artifactHubRepoDisplay is the repository to report for a chart found
// through Artifact Hub: the chart repository's own URL when Artifact Hub
// lists one (so it can be used with helm repo add or in a HelmRepository
// or ArgoCD source), otherwise artifacthub://<repo>.
func artifactHubRepoDisplay(repoName, repoURL string) string {
	switch {
	case strings.HasPrefix(repoURL, "https://"), strings.HasPrefix(repoURL, "http://"), strings.HasPrefix(repoURL, "oci://"):
		return repoURL
	}
	return fmt.Sprintf("artifacthub://%s", repoName)
}
