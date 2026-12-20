// Package compat runs Kubernetes-version compatibility checks for scanned
// rows against the Kubuto engine. It is shared by `kubuto compat cluster`
// and the MCP server. Scanners never import this package (or the engine):
// compat runs after a scan, on its rows.
package compat

import (
	"context"
	"fmt"
	"strings"

	"github.com/akshatsinha007/kubuto/internal/engine"
	"github.com/akshatsinha007/kubuto/pkg/types"
)

// CheckResources asks the engine about each row's chart (not its
// release / Application name) and returns how many are known to break.
// Rows without a usable chart version, and charts the engine doesn't
// track, are reported as unknown — never as incompatible.
func CheckResources(ctx context.Context, ec *engine.Client, resources []types.Resource, k8sVersion string) int {
	breaking := 0
	for i := range resources {
		r := &resources[i]
		r.TargetVersion = k8sVersion
		chart := r.Chart
		if chart == "" {
			chart = r.Name
		}
		if strings.HasPrefix(r.CurrentVersion, "git@") || r.StatusReason == types.StatusReasonVersionRange ||
			r.StatusReason == types.StatusReasonVersionUnparseable || r.CurrentVersion == "" {
			r.CompatStatus = types.CompatStatusUnknown
			r.MigrationAction = "no single chart version to check"
			continue
		}

		resp, err := ec.CheckCompat(ctx, chart, r.CurrentVersion, k8sVersion)
		if err != nil {
			classified := engine.Classify(err)
			r.CompatStatus = types.CompatStatusUnknown
			r.CompatError = fmt.Sprintf("%s: %s", classified.Code, classified.Error())
			r.MigrationAction = "engine error"
			continue
		}

		if ApplyResult(r, resp, k8sVersion) {
			breaking++
		}
		if resp.Status == "not_tracked" {
			// Best-effort discovery telemetry: tells the engine which
			// charts people run that it doesn't track yet.
			_ = ec.LogDiscovered(ctx, engine.DiscoveredRequest{
				ChartName:      chart,
				Repository:     r.Repository,
				CurrentVersion: r.CurrentVersion,
				Status:         "discovered",
			})
		}
	}
	return breaking
}

// ApplyResult writes a successful engine compat response
// onto a resource, mirroring what `compat chart`/`compat release` already
// show via displayCompatResult (including staleness and source, which
// this command previously dropped). Returns true if the resource is
// incompatible, so the caller can track a running "breaking" count.
func ApplyResult(res *types.Resource, resp *engine.CompatResponse, k8sVersion string) bool {
	chart := res.Chart
	if chart == "" {
		chart = res.Name
	}
	// Only a "found" answer is a verdict. no_data / not_tracked mean the
	// engine doesn't know, which must not read as "incompatible".
	known := resp.Compatible || resp.Status == "" || resp.Status == "found"
	switch {
	case resp.Compatible:
		res.CompatStatus = types.CompatStatusCompatible
	case known:
		res.CompatStatus = types.CompatStatusIncompatible
	default:
		res.CompatStatus = types.CompatStatusUnknown
	}
	res.TargetVersion = k8sVersion
	res.CompatStale = resp.IsStale
	res.CompatSource = resp.Source

	switch {
	case resp.Compatible:
		res.MigrationAction = "compatible"
	case resp.Status == "no_data":
		res.MigrationAction = fmt.Sprintf("no compatibility data for %s %s", chart, res.CurrentVersion)
	case resp.Status == "not_tracked":
		res.MigrationAction = fmt.Sprintf("chart %s not tracked by engine", chart)
	default:
		res.MigrationAction = fmt.Sprintf("incompatible with K8s %s", k8sVersion)
	}

	return res.CompatStatus == types.CompatStatusIncompatible
}
