package cmd

import (
	"fmt"
	"io"
	"time"

	"github.com/go-logr/logr"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/akshatsinha007/kubuto/internal/client"
	"github.com/akshatsinha007/kubuto/internal/config"
	"github.com/akshatsinha007/kubuto/internal/errs"
	"github.com/akshatsinha007/kubuto/internal/output"
	"github.com/akshatsinha007/kubuto/internal/scanner"
	"github.com/akshatsinha007/kubuto/internal/utils"
	"github.com/akshatsinha007/kubuto/pkg/api"
	"github.com/akshatsinha007/kubuto/pkg/types"
)

var scanCmd = &cobra.Command{
	Use:   "scan",
	Short: "Scan cluster resources for version updates",
	Long: `Discover deployed resources and report current vs latest available versions.

This command answers "what is deployed and what newer versions exist?".
It NEVER calls the Kubuto engine — every lookup is a direct
` + "`index.yaml`" + ` fetch against the chart repository each resource was
installed from. No API key, no quota burn, no network egress to Kubuto.

For Kubernetes-version compatibility ("will my chart still work after I
upgrade K8s?") use ` + "`kubuto compat ...`" + ` instead.

Examples:
  kubuto scan                                # helm releases (cluster-wide)
  kubuto scan --type helm,image              # helm + container images
  kubuto scan --all                          # helm + flux + argocd (NO images)
  kubuto scan --gitops argocd                # ONLY argocd applications
  kubuto scan --gitops flux                  # ONLY flux helmreleases
  kubuto scan -n devtroncd,default           # restrict to two namespaces
  kubuto scan --gitops argocd -n devtroncd   # argocd apps in devtroncd only
  kubuto scan --type helm --gitops argocd    # both helm + argocd (explicit opt-in)`,
	RunE: runScan,
}

// resolveScanSelection turns --type / --gitops / --all into the scan
// types and GitOps provider to run. Kept separate from runScan so the
// combinations can be table-tested without a cluster.
func resolveScanSelection(flags *pflag.FlagSet) ([]string, string, error) {
	scanTypes, _ := flags.GetStringSlice("type")
	typeFlagSet := flags.Changed("type")
	gitopsProvider, _ := flags.GetString("gitops")
	allFlag, _ := flags.GetBool("all")

	// `--all` is a convenience for the dominant use case
	// "tell me everything that has a current↔latest mapping". It is
	// strictly a *superset* in the chart dimension (helm + flux +
	// argocd) and a strict *subset* in the type dimension (it
	// excludes images, which is a different lookup pipeline against
	// container registries). Mutually exclusive with explicit
	// --gitops because mixing them is always either redundant
	// (--all --gitops argocd) or contradictory (--all --gitops none).
	if allFlag {
		if gitopsProvider != "" && gitopsProvider != scanner.GitOpsProviderAll {
			return nil, "", errs.InvalidInput("--all and --gitops are mutually exclusive (use --gitops alone if you want a single provider)")
		}
		scanTypes = []string{"helm"}
		gitopsProvider = scanner.GitOpsProviderAll
	}

	// `--gitops X` (without --all and without an explicit --type)
	// is a pure GitOps mode, not "helm + GitOps". The doc string on
	// the flag has always promised "only argocd applications" /
	// "only flux helmreleases"; previously the default --type=helm
	// silently appended a 200+ row helm scan on top, drowning the
	// GitOps rows. If a user wants the additive shape they can
	// pass --type explicitly (`--type helm --gitops argocd`) or
	// use --all.
	if gitopsProvider != "" && gitopsProvider != "none" &&
		gitopsProvider != scanner.GitOpsProviderAll && !typeFlagSet {
		scanTypes = nil
	}
	return scanTypes, gitopsProvider, nil
}

// applyScanFlagOverrides copies tuning flags onto the config, but only
// the ones the user actually set: an unset flag's default must never
// overwrite a value from the config file (it used to, which made
// scanning.batch_size impossible to set).
func applyScanFlagOverrides(flags *pflag.FlagSet, cfg *config.Config) error {
	if flags.Changed("batch-size") {
		cfg.Scanning.BatchSize, _ = flags.GetInt("batch-size")
	}
	if flags.Changed("concurrency") {
		cfg.Scanning.Concurrency, _ = flags.GetInt("concurrency")
	}
	if flags.Changed("timeout") {
		cfg.Scanning.Timeout, _ = flags.GetDuration("timeout")
	}
	if cfg.Scanning.BatchSize < 0 || cfg.Scanning.Concurrency < 0 || cfg.Scanning.Timeout < 0 {
		return errs.InvalidInput("--batch-size, --concurrency and --timeout must not be negative")
	}
	return nil
}

func runScan(cmd *cobra.Command, args []string) error {
	flags := cmd.Flags()
	outputFormat, _ := flags.GetString("output")
	if err := validateOutputFormat(outputFormat); err != nil {
		return err
	}
	jsonErrors = outputFormat == "json"

	cfg, err := config.LoadConfig(cfgFile)
	if err != nil {
		return errs.New(errs.CodeInvalidInput, fmt.Sprintf("failed to load config: %v", err), err)
	}

	verbose, _ := flags.GetBool("verbose")
	quiet, _ := flags.GetBool("quiet")
	logger := utils.NewLogger(&cfg.Logging, verbose)
	if quiet && !verbose {
		logger = logr.Discard()
	}
	logger.Info("Starting scan")

	scanTypes, gitopsProvider, err := resolveScanSelection(flags)
	if err != nil {
		return err
	}

	if err := applyScanFlagOverrides(flags, cfg); err != nil {
		return err
	}
	if kubeContext, _ := flags.GetString("context"); kubeContext != "" {
		cfg.Cluster.Context = kubeContext
	}

	// Global git credential fallback — used only when a git source's
	// repo has no matching ArgoCD secret and no per-repo/per-prefix
	// `scanning.argocd.gitops` entry either. Covers the common case
	// of one PAT/token that's valid for every repo under a git host
	// or group (e.g. a whole GitLab group of GitOps-generated repos)
	// without requiring one config entry per repo.
	gitToken, _ := flags.GetString("git-token")
	gitUsername, _ := flags.GetString("git-username")
	gitPassword, _ := flags.GetString("git-password")

	gitopsNamespace, _ := flags.GetString("gitops-namespace")
	namespaces, _ := flags.GetStringSlice("namespace")
	k8sVersion, _ := flags.GetString("k8s-version")
	filters, _ := flags.GetStringSlice("filter")
	securityOnly, _ := flags.GetBool("security-only")
	destCluster, _ := flags.GetString("destination-cluster")
	sortBy, _ := flags.GetString("sort-by")

	result, err := api.Scan(cmd.Context(), api.Options{
		Config:             cfg,
		Kubeconfig:         kubeconfig,
		ScanTypes:          scanTypes,
		GitOpsProvider:     gitopsProvider,
		GitOpsNamespace:    gitopsNamespace,
		Namespaces:         namespaces,
		K8sVersion:         k8sVersion,
		Filters:            filters,
		SecurityOnly:       securityOnly,
		DestinationCluster: destCluster,
		SortBy:             sortBy,
		Concurrency:        cfg.Scanning.Concurrency,
		Timeout:            cfg.Scanning.Timeout,
		DefaultGitAuth:     client.GitAuth{Token: gitToken, Username: gitUsername, Password: gitPassword},
		Logger:             logger,
		Version:            Version,
	})
	if err != nil {
		return err
	}

	outcome := api.Assess(result)
	if outcome != nil && outcome.Code != errs.CodePartialResult {
		// Nothing usable was read (cluster unreachable, forbidden, ...):
		// report the error instead of an empty table.
		return outcome
	}

	exportPath, _ := flags.GetString("export")
	if err := output.FormatTo(result, outputFormat, exportPath); err != nil {
		return errs.New(errs.CodeInternal, fmt.Sprintf("failed to format output: %v", err), err)
	}

	if (outputFormat == "table" || outputFormat == "wide") && exportPath == "" && !quiet {
		output.PrintTransparencyNotes(cmd.ErrOrStderr(), result.Resources)
	}

	logger.Info("Scan finished")

	if outcome != nil {
		// Output was written; warn on stderr and exit 4 so scripts and
		// agents can tell the rows are incomplete.
		printScanErrors(cmd.ErrOrStderr(), result.Errors)
		return &exitStatus{code: errs.ExitPartial}
	}
	return nil
}

// printScanErrors writes one human-readable line per scan error.
func printScanErrors(w io.Writer, scanErrs []types.ScanError) {
	fmt.Fprintf(w, "Warning: results are incomplete (%d error(s)):\n", len(scanErrs))
	for _, e := range scanErrs {
		fmt.Fprintf(w, "  [%s] %s\n", e.Code, e.Message)
	}
}

func init() {
	rootCmd.AddCommand(scanCmd)

	scanCmd.Flags().String("context", "", "kubeconfig context to scan (default: current context)")
	scanCmd.Flags().StringSlice("type", []string{"helm"}, "Resource types to scan (helm, image)")
	scanCmd.Flags().Bool("all", false, "Scan helm + flux + argocd in one pass (excludes images; mutually exclusive with --gitops)")
	scanCmd.Flags().StringP("output", "o", "table", "Output format (table, wide, json, yaml); wide adds the reason and pre-release columns")
	scanCmd.Flags().StringSlice("filter", []string{}, "Filter results (current,patch,minor,major,deprecated,unknown,digest-update,pinned-digest)")
	scanCmd.Flags().String("sort-by", "name", "Sort results by field (name,namespace,status,risk,destination)")
	scanCmd.Flags().Bool("security-only", false, "Show only resources with security updates")
	_ = scanCmd.Flags().MarkDeprecated("security-only", "security risk is not computed yet, so this currently returns no rows")
	scanCmd.Flags().String("export", "", "Export results to file")
	scanCmd.Flags().Duration("timeout", 5*time.Minute, "Timeout for the whole scan (overrides scanning.timeout)")
	scanCmd.Flags().Int("concurrency", 10, "Maximum concurrent chart-repo lookups per scanner (overrides scanning.concurrency)")
	scanCmd.Flags().Int("batch-size", 5, "Number of scanners to run in each batch (overrides scanning.batch_size)")
	scanCmd.Flags().BoolP("quiet", "q", false, "Suppress log lines and table notes (errors are still printed)")
	scanCmd.Flags().BoolP("verbose", "v", false, "Verbose output with debug information")
	scanCmd.Flags().StringSliceP("namespace", "n", nil, "Restrict scan to specific namespaces (comma-separated or repeated). Defaults to cluster-wide.")
	scanCmd.Flags().String("gitops", "", "Scan a single GitOps source exclusively (argocd, flux, none). Implies --type=''; pass --type explicitly to combine.")
	scanCmd.Flags().String("gitops-namespace", "", "Constrain GitOps scan to a single namespace (overrides --namespace for the GitOps scanner only)")
	scanCmd.Flags().String("k8s-version", "", "Override auto-detected K8s version")
	scanCmd.Flags().String("destination-cluster", "", "Restrict ArgoCD-sourced rows to one destination cluster (matches spec.destination.server/.name or .namespace)")
	scanCmd.Flags().String("git-token", "", "Fallback git credential (bearer/PAT) for git-source repos with no matching ArgoCD secret or scanning.argocd.gitops entry")
	scanCmd.Flags().String("git-username", "", "Fallback git username, paired with --git-password (used only if --git-token is empty)")
	scanCmd.Flags().String("git-password", "", "Fallback git password/PAT, paired with --git-username (used only if --git-token is empty)")
}
