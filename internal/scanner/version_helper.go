// Package scanner — version_helper.go
//
// `kubuto scan` is the "what's deployed and what's newer" command. It must
// answer that question for **every** scanner output (helm, flux, argocd)
// using only direct chart-repository fetches — never the Kubuto engine.
// The engine answers a *different* question ("is version X compatible
// with Kubernetes Y?"), which lives entirely in `kubuto compat ...`.
//
// This helper enforces that boundary: it ONLY does HTTP `index.yaml` reads
// against chart repositories the cluster already references, then applies
// the same `version.Resolve` + `version.Compare` math that `helm.go` has
// always used. Output columns end up identical across helm/flux/argocd.
package scanner

import (
	"context"
	"strings"

	"github.com/go-logr/logr"

	"github.com/akshatsinha007/kubuto/internal/client"
	"github.com/akshatsinha007/kubuto/internal/version"
	"github.com/akshatsinha007/kubuto/pkg/types"
)

// ResolveLatestFromIndex fetches `${repoURL}/index.yaml`, picks the
// highest semver matching `chartName`, and writes the resolved
// LatestVersion / LatestMinor / LatestPatch / UpdateStatus onto `res`.
//
// When it cannot resolve a latest version it leaves UpdateStatus as it
// was (normally `unknown`) and records why in res.StatusReason:
//
//   - `repoURL` is empty → repo_unknown.
//   - `repoURL` starts with `oci://` → oci_not_supported (OCI registries
//     don't expose an `index.yaml`).
//   - `repoURL` is a git URL or not http(s) → not_a_chart_repo.
//   - `currentVersion` fails semver parsing → version_range for a
//     constraint like `>=1.0.0 <2.0.0`, otherwise version_unparseable.
//   - the index fetch fails → private_repo (401/403), chart_not_in_repo
//     (index read but chart absent) or repo_unreachable (anything else).
//
// Failures are logged at V(1) only — `scan` must keep running for every
// other row even when one repo is broken.
//
// This function never imports nor calls `internal/engine`. It does not
// consume rate-limit quota and does not need an API key.
func ResolveLatestFromIndex(
	ctx context.Context,
	hc *client.HelmClient,
	logger logr.Logger,
	res *types.Resource,
	repoURL, chartName, currentVersion string,
) {
	ResolveLatestFromIndexWithAuth(ctx, hc, logger, res, repoURL, chartName, currentVersion, client.BasicAuth{})
}

// ResolveLatestFromIndexWithAuth is ResolveLatestFromIndex for a private
// chart repository: `auth` is sent as HTTP basic auth on the index.yaml
// fetch. Callers only pass credentials that were stored for exactly this
// repository (see helmRepoAuth).
func ResolveLatestFromIndexWithAuth(
	ctx context.Context,
	hc *client.HelmClient,
	logger logr.Logger,
	res *types.Resource,
	repoURL, chartName, currentVersion string,
	auth client.BasicAuth,
) {
	if hc == nil || res == nil {
		return
	}
	if res.Chart == "" {
		res.Chart = chartName
	}
	if chartName == "" || currentVersion == "" {
		return
	}
	switch {
	case repoURL == "":
		setReason(res, types.StatusReasonRepoUnknown)
		return
	case strings.HasPrefix(repoURL, "oci://"):
		setReason(res, types.StatusReasonOCINotSupported)
		return
	case !isHelmIndexableRepo(repoURL):
		setReason(res, types.StatusReasonNotAChartRepo)
		return
	}

	currentVer, err := version.Parse(currentVersion)
	if err != nil {
		logger.V(1).Info("scan: cannot parse current version, skipping latest resolution",
			"chart", chartName, "version", currentVersion, "error", err)
		setReason(res, unparseableVersionReason(currentVersion))
		return
	}

	versions, err := hc.GetChartVersionsWithAuth(ctx, repoURL, chartName, auth)
	if err != nil {
		logger.V(1).Info("scan: failed to fetch index.yaml; LatestVersion left blank",
			"repo", repoURL, "chart", chartName, "error", err)
		setReason(res, reasonFromLookupError(err))
		return
	}

	parsed := version.StringsToVersions(versions)
	latest, latestMinor, latestPatch := version.Resolve(currentVer, parsed)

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
	if pre := version.LatestPrerelease(floor, parsed); pre != nil {
		res.LatestPrerelease = pre.Original()
	}
	res.StatusReason = ""
}

// setReason records why a row stayed unresolved, without overwriting a
// more specific reason set earlier (e.g. by a scanner that already knows
// the source object is missing).
func setReason(res *types.Resource, reason types.StatusReason) {
	if res.StatusReason == "" {
		res.StatusReason = reason
	}
}

// isHelmIndexableRepo returns true only for repository URLs that we can
// expect to serve `/index.yaml`. We deliberately exclude OCI registries
// and git URLs — both are real source types that Flux and Argo can wire
// up, but neither responds to a Helm-style index fetch. Returning false
// here is what makes `ResolveLatestFromIndex` a graceful no-op for those
// scanner rows rather than producing spurious 404 log lines.
func isHelmIndexableRepo(u string) bool {
	if u == "" {
		return false
	}
	switch {
	case strings.HasPrefix(u, "oci://"):
		return false
	case strings.HasPrefix(u, "git@"):
		return false
	case strings.HasPrefix(u, "ssh://"):
		return false
	}
	// HelmRepository / Argo `repoURL` for charts is always http(s).
	return strings.HasPrefix(u, "http://") || strings.HasPrefix(u, "https://")
}
