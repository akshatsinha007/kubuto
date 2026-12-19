package cmd

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/akshatsinha007/kubuto/internal/client"
	"github.com/akshatsinha007/kubuto/internal/config"
	"github.com/akshatsinha007/kubuto/internal/engine"
	"github.com/akshatsinha007/kubuto/internal/errs"
	"github.com/akshatsinha007/kubuto/internal/output"
	"github.com/akshatsinha007/kubuto/internal/utils"
	"github.com/akshatsinha007/kubuto/pkg/api"
	"github.com/akshatsinha007/kubuto/pkg/types"
)

var compatClusterCmd = &cobra.Command{
	Use:   "cluster",
	Short: "Check all deployed charts against a target Kubernetes version (coming in v2)",
	Long: `Scan the cluster for deployed Helm charts and check each one's compatibility
with a target Kubernetes version. This is the "pre-upgrade" command — it tells
you which charts will break when you upgrade K8s. Coming in v2 — not yet
usable out of the box.

If --target-k8s-version is not provided, the current cluster's K8s version will be
auto-detected and used for compatibility checks.

Examples:
  # Auto-detect current cluster K8s version
  kubuto compat cluster

  # Check compatibility with a target version
  kubuto compat cluster --target-k8s-version 1.31

  # Include ArgoCD-deployed charts
  kubuto compat cluster --target-k8s-version 1.31 --gitops argocd

  # Include both ArgoCD- and Flux-deployed charts alongside plain Helm
  # releases, all in one compatibility check
  kubuto compat cluster --target-k8s-version 1.31 --gitops all

  # Export results to JSON
  kubuto compat cluster --target-k8s-version 1.32 --export results.json`,
	RunE: runCompatCluster,
}

func runCompatCluster(cmd *cobra.Command, args []string) error {
	flags := cmd.Flags()
	outputFormat, _ := flags.GetString("output")
	if err := validateOutputFormat(outputFormat); err != nil {
		return err
	}
	jsonErrors = outputFormat == "json"

	k8sVersion, _ := flags.GetString("target-k8s-version")

	cfg, err := config.LoadConfig(cfgFile)
	if err != nil {
		return errs.New(errs.CodeInvalidInput, fmt.Sprintf("failed to load config: %v", err), err)
	}

	if url, _ := flags.GetString("engine-url"); url != "" {
		cfg.Engine.URL = url
	}

	engineClient, err := engine.New(cfg.Engine.URL, cfg.Engine.APIKey, cfg.Engine.Timeout)
	if err != nil {
		return engine.Classify(err)
	}

	if err := engineClient.HealthCheck(cmd.Context()); err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "⚠️  Warning: Engine health check failed: %v\n\n", errs.Redact(err.Error()))
		// Continue anyway — user might be offline but have cached data.
	}

	verbose, _ := flags.GetBool("verbose")
	logger := utils.NewLogger(&cfg.Logging, verbose)
	if kubeconfig != "" {
		cfg.Cluster.Kubeconfig = kubeconfig
	}

	// Auto-detect K8s version if not provided
	if k8sVersion == "" {
		kubeClient, err := client.NewKubeClient(&cfg.Cluster)
		if err != nil {
			return errs.New(errs.CodeInvalidInput, fmt.Sprintf("failed to create kubernetes client: %v", err), err)
		}
		k8sVersion, err = client.GetClusterK8sVersion(kubeClient)
		if err != nil {
			e := errs.FromKube(err)
			e.Message = fmt.Sprintf("failed to detect cluster K8s version (use --target-k8s-version to override): %s", e.Error())
			return e
		}
		fmt.Fprintf(cmd.ErrOrStderr(), "Detected cluster Kubernetes version: %s\n\n", k8sVersion)
	}

	gitopsProvider, _ := flags.GetString("gitops")
	gitopsNamespace, _ := flags.GetString("gitops-namespace")
	filters, _ := flags.GetStringSlice("filter")
	securityOnly, _ := flags.GetBool("security-only")
	sortBy, _ := flags.GetString("sort-by")
	// Destination is applied inside the scan (before the compat loop) so
	// a scoped run doesn't spend engine calls on other clusters' rows.
	destCluster, _ := flags.GetString("destination-cluster")

	start := time.Now()
	scanOpts := api.Options{
		Config:             cfg,
		ScanTypes:          []string{"helm"},
		GitOpsProvider:     gitopsProvider,
		GitOpsNamespace:    gitopsNamespace,
		K8sVersion:         k8sVersion,
		Filters:            filters,
		SecurityOnly:       securityOnly,
		DestinationCluster: destCluster,
		SortBy:             sortBy,
		Concurrency:        cfg.Scanning.Concurrency,
		Timeout:            cfg.Scanning.Timeout,
		Logger:             logger,
		Version:            Version,
	}
	result, err := api.Scan(cmd.Context(), scanOpts)
	if err != nil {
		return err
	}
	if outcome := api.Assess(result); outcome != nil && outcome.Code != errs.CodePartialResult {
		return outcome
	}

	breaking := checkClusterCompat(cmd.Context(), engineClient, result.Resources, k8sVersion)
	api.Finalize(result, scanOpts, start)

	exportPath, _ := flags.GetString("export")
	if err := output.FormatTo(result, outputFormat, exportPath); err != nil {
		return errs.New(errs.CodeInternal, fmt.Sprintf("failed to format output: %v", err), err)
	}

	// Summary message for table output
	if outputFormat == "table" && exportPath == "" {
		output.PrintTransparencyNotes(cmd.ErrOrStderr(), result.Resources)
		if breaking > 0 {
			fmt.Printf("\n⚠️  %d chart(s) will break on K8s %s\n", breaking, k8sVersion)
		} else {
			fmt.Printf("\n✅ No chart is known to break on K8s %s\n", k8sVersion)
		}
	}

	if api.Assess(result) != nil {
		printScanErrors(cmd.ErrOrStderr(), result.Errors)
		return &exitStatus{code: errs.ExitPartial}
	}
	return nil
}

// checkClusterCompat asks the engine about each row's chart (not its
// release / Application name) and returns how many are known to break.
// Rows without a usable chart version, and charts the engine doesn't
// track, are reported as unknown — never as incompatible.
func checkClusterCompat(ctx context.Context, ec *engine.Client, resources []types.Resource, k8sVersion string) int {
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

		if applyClusterCompatResult(r, resp, k8sVersion) {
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

func init() {
	compatCmd.AddCommand(compatClusterCmd)

	compatClusterCmd.Flags().String("target-k8s-version", "", "Target Kubernetes version (auto-detected from cluster if not provided)")
	compatClusterCmd.Flags().String("gitops", "", "GitOps provider (argocd, flux, all, none) — 'all' includes helm releases too, same as 'kubuto scan --all'")
	compatClusterCmd.Flags().String("gitops-namespace", "", "Override default namespace for GitOps provider")
	compatClusterCmd.Flags().String("engine-url", "", "Override engine URL from config")
	compatClusterCmd.Flags().StringP("output", "o", "table", "Output format (table, json, yaml)")
	compatClusterCmd.Flags().String("export", "", "Export results to file")
	compatClusterCmd.Flags().String("sort-by", "name", "Sort results by field (name,namespace,status,risk,destination)")
	compatClusterCmd.Flags().StringSlice("filter", []string{}, "Filter results (current,patch,minor,major,deprecated)")
	compatClusterCmd.Flags().Bool("security-only", false, "Show only resources with security updates")
	_ = compatClusterCmd.Flags().MarkDeprecated("security-only", "security risk is not computed yet, so this currently returns no rows")
	compatClusterCmd.Flags().BoolP("verbose", "v", false, "Verbose output with debug information")
	compatClusterCmd.Flags().String("destination-cluster", "", "Restrict ArgoCD-sourced rows to one destination cluster (matches spec.destination.server/.name or .namespace)")
}

// applyClusterCompatResult writes a successful engine compat response
// onto a resource, mirroring what `compat chart`/`compat release` already
// show via displayCompatResult (including staleness and source, which
// this command previously dropped). Returns true if the resource is
// incompatible, so the caller can track a running "breaking" count.
func applyClusterCompatResult(res *types.Resource, resp *engine.CompatResponse, k8sVersion string) bool {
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
