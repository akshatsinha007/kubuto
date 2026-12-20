package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/go-logr/logr"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/akshatsinha007/kubuto/internal/client"
	"github.com/akshatsinha007/kubuto/internal/compat"
	"github.com/akshatsinha007/kubuto/internal/config"
	"github.com/akshatsinha007/kubuto/internal/engine"
	"github.com/akshatsinha007/kubuto/internal/errs"
	"github.com/akshatsinha007/kubuto/internal/version"
	"github.com/akshatsinha007/kubuto/pkg/api"
	"github.com/akshatsinha007/kubuto/pkg/types"
)

// DefaultToolTimeout bounds one tool call when the config sets no
// scanning.timeout.
const DefaultToolTimeout = 5 * time.Minute

// Options configures the kubuto MCP server. Cluster access (kubeconfig,
// context) and git / engine credentials come only from here — i.e. from
// the command line, environment and config file the user set up — never
// from tool arguments, so a prompt can't point the agent at another
// cluster or pull a token into the conversation.
type Options struct {
	// LoadConfig returns a fresh config for each call (the scan mutates
	// it). Required.
	LoadConfig func() (*config.Config, error)
	// Version is kubuto's build version.
	Version string
	Logger  logr.Logger
	// HTTPClient is used by get_latest_chart_version (nil = default).
	HTTPClient *http.Client
	// AllowLocalRepoURLs lets get_latest_chart_version fetch loopback,
	// private and link-local chart repositories. Off by default so an
	// agent cannot use the tool to probe internal services. Intended for
	// local test/development repositories.
	AllowLocalRepoURLs bool
}

const instructions = `Kubuto reports what Helm charts (and optionally container images) are deployed in the Kubernetes cluster this server was started against, and which newer versions exist.

Use scan_cluster first. Every row has update_status; rows that are "unknown" carry status_reason saying why (e.g. repo_unreachable, oci_not_supported). statistics.updates_available counts only rows with a known newer version. If errors is non-empty the result is partial: say so instead of treating missing rows as absent.

latest_version is the exact string the chart repository publishes; use it verbatim when editing Chart.yaml, an ArgoCD Application or a Flux HelmRelease. Use the row's chart field (not name) as the chart name.

All tools are read-only. The cluster and credentials are fixed by the server's configuration and cannot be changed through tool arguments.`

// NewServer builds the kubuto MCP server with its tools and resources.
// check_compat and compat_cluster are registered only when the config
// has an engine URL and API key, so an agent never sees a tool that
// can't work.
func NewServer(opts Options) (*Server, error) {
	if opts.LoadConfig == nil {
		return nil, errors.New("mcp: LoadConfig is required")
	}
	if opts.Logger.GetSink() == nil {
		opts.Logger = logr.Discard()
	}
	cfg, err := opts.LoadConfig()
	if err != nil {
		return nil, err
	}

	s := &Server{sdk: sdk.NewServer(
		&sdk.Implementation{Name: "kubuto", Title: "Kubuto", Version: opts.Version},
		&sdk.ServerOptions{Instructions: instructions, Logger: slog.New(logr.ToSlogHandler(opts.Logger))},
	)}
	k := &kubutoTools{opts: opts}

	tools := []Tool{{
		Name:  "scan_cluster",
		Title: "Scan cluster for chart and image updates",
		Description: "Discover Helm releases, ArgoCD Applications and Flux HelmReleases (and optionally container images) " +
			"in the configured Kubernetes cluster and report current vs latest available versions. " +
			"Returns the full scan result (see resource " + api.ScanResultSchemaURI + ") plus a short summary.",
		InputSchema:  json.RawMessage(scanInputSchema),
		OutputSchema: json.RawMessage(api.ScanResultSchema),
		Handler:      k.scanCluster,
	}, {
		Name:  "get_latest_chart_version",
		Title: "Latest version of a Helm chart",
		Description: "Look up the latest stable version of a chart in an HTTP(S) Helm chart repository (reads its index.yaml). " +
			"Needs no cluster access. OCI registries are not supported yet.",
		InputSchema:  json.RawMessage(latestInputSchema),
		OutputSchema: json.RawMessage(latestOutputSchema),
		Handler:      k.latestChartVersion,
	}}
	if cfg.Engine.URL != "" && cfg.Engine.APIKey != "" {
		tools = append(tools, Tool{
			Name:         "check_compat",
			Title:        "Is a chart version compatible with a Kubernetes version?",
			Description:  "Ask the Kubuto compatibility engine whether a chart version works on a target Kubernetes version, and which chart version is recommended for it.",
			InputSchema:  json.RawMessage(checkCompatInputSchema),
			OutputSchema: json.RawMessage(checkCompatOutputSchema),
			Handler:      k.checkCompat,
		}, Tool{
			Name:  "compat_cluster",
			Title: "Check deployed charts against a Kubernetes version",
			Description: "Scan the cluster's Helm, ArgoCD and Flux charts and check each one against a target Kubernetes version " +
				"with the compatibility engine. compat_status is unknown when the engine has no data for a chart.",
			InputSchema:  json.RawMessage(compatClusterInputSchema),
			OutputSchema: json.RawMessage(api.ScanResultSchema),
			Handler:      k.compatCluster,
		})
	}
	for _, t := range tools {
		if err := s.addTool(t); err != nil {
			return nil, err
		}
	}

	s.addResource(Resource{
		URI:         api.ScanResultSchemaURI,
		Name:        "scan-result-schema",
		Description: "JSON Schema of a kubuto scan result (scan_cluster / compat_cluster output and `kubuto scan -o json`).",
		MIMEType:    "application/schema+json",
		Content:     api.ScanResultSchema,
	})
	return s, nil
}

type kubutoTools struct{ opts Options }

// --- scan_cluster ---------------------------------------------------------

const scanInputSchema = `{
  "type": "object",
  "properties": {
    "namespaces": {"type": "array", "items": {"type": "string"}, "description": "Namespaces to scan. Omit for the whole cluster."},
    "gitops": {"type": "string", "enum": ["none", "argocd", "flux", "all"], "default": "all", "description": "GitOps sources to include alongside Helm releases."},
    "include_images": {"type": "boolean", "default": false, "description": "Also check container image tags of Deployments, DaemonSets, StatefulSets, CronJobs, Jobs and standalone Pods (slower; queries image registries)."},
    "status": {"type": "array", "items": {"type": "string", "enum": ["current", "patch", "minor", "major", "deprecated", "unknown", "digest-update", "pinned-digest"]}, "description": "Only return rows with these update statuses."},
    "destination_cluster": {"type": "string", "description": "Only ArgoCD rows deployed to this destination (server URL, cluster name or namespace)."}
  },
  "additionalProperties": false
}`

type scanArgs struct {
	Namespaces         []string `json:"namespaces"`
	GitOps             *string  `json:"gitops"`
	IncludeImages      bool     `json:"include_images"`
	Status             []string `json:"status"`
	DestinationCluster string   `json:"destination_cluster"`
}

func (k *kubutoTools) scanCluster(ctx context.Context, raw json.RawMessage) ToolResult {
	var a scanArgs
	if err := strictUnmarshal(raw, &a); err != nil {
		return errorResult(errs.InvalidInput("invalid arguments: %v", err))
	}
	gitops := api.GitOpsAll
	if a.GitOps != nil {
		gitops = *a.GitOps
	}
	scanTypes := []string{"helm"}
	if a.IncludeImages {
		scanTypes = append(scanTypes, "image")
	}

	result, e := k.runScan(ctx, api.Options{
		ScanTypes:          scanTypes,
		GitOpsProvider:     gitops,
		Namespaces:         a.Namespaces,
		Filters:            a.Status,
		DestinationCluster: a.DestinationCluster,
	})
	if e != nil {
		return errorResult(e)
	}
	return ToolResult{Text: Summarize(result), Structured: result}
}

// runScan loads a fresh config and runs api.Scan with a per-call timeout.
// It returns an error only when the scan produced nothing usable.
func (k *kubutoTools) runScan(ctx context.Context, o api.Options) (*types.ScanResult, *errs.Error) {
	cfg, err := k.opts.LoadConfig()
	if err != nil {
		return nil, errs.New(errs.CodeInvalidInput, fmt.Sprintf("failed to load config: %v", err), err)
	}
	o.Config = cfg
	o.Concurrency = cfg.Scanning.Concurrency
	o.Timeout = cfg.Scanning.Timeout
	if o.Timeout <= 0 {
		o.Timeout = DefaultToolTimeout
	}
	o.Logger = k.opts.Logger
	o.Version = k.opts.Version

	result, err := api.Scan(ctx, o)
	if err != nil {
		if e, ok := errs.As(err); ok {
			return nil, e
		}
		return nil, errs.FromKube(err)
	}
	if outcome := api.Assess(result); outcome != nil && outcome.Code != errs.CodePartialResult {
		return nil, outcome
	}
	return result, nil
}

// Summarize writes the one-paragraph text that accompanies a scan result.
func Summarize(r *types.ScanResult) string {
	st := r.Statistics
	var b strings.Builder
	cluster := r.Metadata.ClusterName
	if cluster == "" {
		cluster = "the cluster"
	} else {
		cluster = fmt.Sprintf("cluster %q", cluster)
	}
	scope := "all namespaces"
	if len(r.Metadata.Namespaces) > 0 {
		scope = "namespaces " + strings.Join(r.Metadata.Namespaces, ", ")
	}
	fmt.Fprintf(&b, "Scanned %s (%s; %s): %d row(s).", cluster, strings.Join(r.Metadata.ScanTypes, ", "), scope, st.TotalResources)

	byStatus := map[types.UpdateStatus]int{}
	reasons := map[types.StatusReason]int{}
	prereleaseOnly := 0
	for _, res := range r.Resources {
		byStatus[res.UpdateStatus]++
		if res.StatusReason != "" {
			reasons[res.StatusReason]++
		}
		if res.LatestPrerelease != "" && res.LatestVersion == "" {
			prereleaseOnly++
		}
	}
	if st.UpdatesAvailable > 0 {
		var parts []string
		for _, s := range []types.UpdateStatus{types.UpdateStatusMajor, types.UpdateStatusMinor, types.UpdateStatusPatch,
			types.UpdateStatusDeprecated, types.UpdateStatusDigestUpdateAvailable} {
			if n := byStatus[s]; n > 0 {
				parts = append(parts, fmt.Sprintf("%d %s", n, strings.TrimSuffix(string(s), "-available")))
			}
		}
		verb := "have"
		if st.UpdatesAvailable == 1 {
			verb = "has"
		}
		fmt.Fprintf(&b, " %d %s a newer version (%s).", st.UpdatesAvailable, verb, strings.Join(parts, ", "))
	}
	fmt.Fprintf(&b, " %d current.", st.CurrentResources)
	if prereleaseOnly > 0 {
		verb := "have"
		if prereleaseOnly == 1 {
			verb = "has"
		}
		fmt.Fprintf(&b, " %d %s a newer pre-release only.", prereleaseOnly, verb)
	}
	if st.UnknownResources > 0 {
		keys := make([]string, 0, len(reasons))
		for k := range reasons {
			keys = append(keys, string(k))
		}
		sort.Strings(keys)
		var parts []string
		for _, k := range keys {
			parts = append(parts, fmt.Sprintf("%s ×%d", k, reasons[types.StatusReason(k)]))
		}
		fmt.Fprintf(&b, " %d unknown", st.UnknownResources)
		if len(parts) > 0 {
			fmt.Fprintf(&b, " (%s)", strings.Join(parts, ", "))
		}
		b.WriteString(".")
	}
	if len(r.Errors) > 0 {
		var parts []string
		for _, e := range r.Errors {
			p := e.Code
			if e.Scanner != "" {
				p += " in " + strings.ToLower(e.Scanner)
			}
			parts = append(parts, p)
		}
		fmt.Fprintf(&b, " PARTIAL RESULT: %d scanner error(s) (%s); rows from those sources may be missing.", len(r.Errors), strings.Join(parts, "; "))
	}
	return b.String()
}

// --- get_latest_chart_version --------------------------------------------

const latestInputSchema = `{
  "type": "object",
  "properties": {
    "repo_url": {"type": "string", "description": "HTTP(S) Helm chart repository URL, e.g. https://charts.jetstack.io"},
    "chart": {"type": "string", "description": "Chart name, e.g. cert-manager"}
  },
  "required": ["repo_url", "chart"],
  "additionalProperties": false
}`

const latestOutputSchema = `{
  "type": "object",
  "required": ["chart", "repository", "latest_version"],
  "properties": {
    "chart": {"type": "string"},
    "repository": {"type": "string"},
    "latest_version": {"type": "string", "description": "Highest stable version, exactly as published."},
    "latest_prerelease": {"type": "string", "description": "Highest pre-release version, if newer than latest_version."},
    "versions_found": {"type": "integer"}
  }
}`

type latestArgs struct {
	RepoURL string `json:"repo_url"`
	Chart   string `json:"chart"`
}

type latestResult struct {
	Chart            string `json:"chart"`
	Repository       string `json:"repository"`
	LatestVersion    string `json:"latest_version"`
	LatestPrerelease string `json:"latest_prerelease,omitempty"`
	VersionsFound    int    `json:"versions_found"`
}

func (k *kubutoTools) latestChartVersion(ctx context.Context, raw json.RawMessage) ToolResult {
	var a latestArgs
	if err := strictUnmarshal(raw, &a); err != nil {
		return errorResult(errs.InvalidInput("invalid arguments: %v", err))
	}
	a.RepoURL = strings.TrimSpace(a.RepoURL)
	a.Chart = strings.TrimSpace(a.Chart)
	switch {
	case a.Chart == "" || a.RepoURL == "":
		return errorResult(errs.InvalidInput("repo_url and chart are required"))
	case strings.HasPrefix(a.RepoURL, "oci://"):
		return errorResult(errs.InvalidInput("OCI registries are not supported yet; give an HTTP(S) chart repository"))
	case !strings.HasPrefix(a.RepoURL, "https://") && !strings.HasPrefix(a.RepoURL, "http://"):
		return errorResult(errs.InvalidInput("repo_url must be an http:// or https:// chart repository URL"))
	}

	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	if !k.opts.AllowLocalRepoURLs {
		if err := validateRepoURL(ctx, a.RepoURL); err != nil {
			return errorResult(errs.InvalidInput("%v", err))
		}
	}
	hc := client.NewHelmClient()
	if k.opts.HTTPClient != nil {
		hc.HTTPClient = k.opts.HTTPClient
	}
	if !k.opts.AllowLocalRepoURLs {
		hc.HTTPClient = safeHTTPClient(hc.HTTPClient)
	}
	versions, err := hc.GetChartVersions(ctx, a.RepoURL, a.Chart)
	if err != nil {
		return errorResult(classifyRepoError(err))
	}
	parsed := version.StringsToVersions(versions)
	latest, _, _ := version.Resolve(nil, parsed)
	if latest == nil {
		return errorResult(errs.New(errs.CodeInvalidInput, fmt.Sprintf("chart %q has no semantic versions in %s", a.Chart, a.RepoURL), nil))
	}
	out := latestResult{Chart: a.Chart, Repository: a.RepoURL, LatestVersion: latest.Original(), VersionsFound: len(versions)}
	if pre := version.LatestPrerelease(latest, parsed); pre != nil {
		out.LatestPrerelease = pre.Original()
	}
	text := fmt.Sprintf("Latest stable version of %s in %s is %s (%d versions listed).", a.Chart, a.RepoURL, out.LatestVersion, len(versions))
	if out.LatestPrerelease != "" {
		text += fmt.Sprintf(" A newer pre-release exists: %s.", out.LatestPrerelease)
	}
	return ToolResult{Text: text, Structured: out}
}

func classifyRepoError(err error) *errs.Error {
	var statusErr *client.HTTPStatusError
	switch {
	case errors.Is(err, client.ErrChartNotFound):
		return errs.New(errs.CodeInvalidInput, err.Error(), err)
	case errors.As(err, &statusErr) && (statusErr.StatusCode == http.StatusUnauthorized || statusErr.StatusCode == http.StatusForbidden):
		return errs.New(errs.CodeAuthRequired, "chart repository needs credentials: "+err.Error(), err)
	case errors.Is(err, context.DeadlineExceeded):
		return errs.New(errs.CodeTimeout, err.Error(), err)
	}
	return errs.New(errs.CodeRepoUnreachable, err.Error(), err)
}

// --- check_compat / compat_cluster ---------------------------------------

const checkCompatInputSchema = `{
  "type": "object",
  "properties": {
    "chart": {"type": "string", "description": "Chart name (not the release name)."},
    "version": {"type": "string", "description": "Chart version."},
    "target_k8s": {"type": "string", "description": "Target Kubernetes version, e.g. 1.33"}
  },
  "required": ["chart", "version", "target_k8s"],
  "additionalProperties": false
}`

const checkCompatOutputSchema = `{
  "type": "object",
  "required": ["chart", "version", "target_k8s", "compat_status"],
  "properties": {
    "chart": {"type": "string"},
    "version": {"type": "string"},
    "target_k8s": {"type": "string"},
    "compat_status": {"type": "string", "enum": ["compatible", "incompatible", "unknown"]},
    "engine_status": {"type": "string", "description": "found, no_data or not_tracked"},
    "stale": {"type": "boolean"},
    "source": {"type": "string"},
    "recommended_version": {"type": "string"}
  }
}`

type checkCompatArgs struct {
	Chart     string `json:"chart"`
	Version   string `json:"version"`
	TargetK8s string `json:"target_k8s"`
}

type checkCompatResult struct {
	Chart              string `json:"chart"`
	Version            string `json:"version"`
	TargetK8s          string `json:"target_k8s"`
	CompatStatus       string `json:"compat_status"`
	EngineStatus       string `json:"engine_status,omitempty"`
	Stale              bool   `json:"stale,omitempty"`
	Source             string `json:"source,omitempty"`
	RecommendedVersion string `json:"recommended_version,omitempty"`
}

func (k *kubutoTools) engineClient() (*engine.Client, *errs.Error) {
	cfg, err := k.opts.LoadConfig()
	if err != nil {
		return nil, errs.New(errs.CodeInvalidInput, fmt.Sprintf("failed to load config: %v", err), err)
	}
	ec, err := engine.New(cfg.Engine.URL, cfg.Engine.APIKey, cfg.Engine.Timeout)
	if err != nil {
		return nil, engine.Classify(err)
	}
	return ec, nil
}

func (k *kubutoTools) checkCompat(ctx context.Context, raw json.RawMessage) ToolResult {
	var a checkCompatArgs
	if err := strictUnmarshal(raw, &a); err != nil {
		return errorResult(errs.InvalidInput("invalid arguments: %v", err))
	}
	if a.Chart == "" || a.Version == "" || a.TargetK8s == "" {
		return errorResult(errs.InvalidInput("chart, version and target_k8s are required"))
	}
	ec, e := k.engineClient()
	if e != nil {
		return errorResult(e)
	}
	resp, err := ec.CheckCompat(ctx, a.Chart, a.Version, a.TargetK8s)
	if err != nil {
		return errorResult(engine.Classify(err))
	}
	res := types.Resource{Name: a.Chart, Chart: a.Chart, CurrentVersion: a.Version}
	compat.ApplyResult(&res, resp, a.TargetK8s)
	out := checkCompatResult{
		Chart: a.Chart, Version: a.Version, TargetK8s: a.TargetK8s,
		CompatStatus: string(res.CompatStatus), EngineStatus: resp.Status,
		Stale: resp.IsStale, Source: resp.Source,
	}
	if res.CompatStatus != types.CompatStatusCompatible {
		if rec, err := ec.GetRecommendedVersion(ctx, a.Chart, a.TargetK8s); err == nil && rec.RecommendedVersion != "" {
			out.RecommendedVersion = rec.RecommendedVersion
		}
	}
	text := fmt.Sprintf("%s %s on Kubernetes %s: %s (%s).", a.Chart, a.Version, a.TargetK8s, out.CompatStatus, res.MigrationAction)
	if out.RecommendedVersion != "" {
		text += fmt.Sprintf(" Recommended version for Kubernetes %s: %s.", a.TargetK8s, out.RecommendedVersion)
	}
	if out.Stale {
		text += " The engine's data for this chart is stale."
	}
	return ToolResult{Text: text, Structured: out}
}

const compatClusterInputSchema = `{
  "type": "object",
  "properties": {
    "target_k8s": {"type": "string", "description": "Target Kubernetes version, e.g. 1.33"},
    "namespaces": {"type": "array", "items": {"type": "string"}, "description": "Namespaces to scan. Omit for the whole cluster."},
    "gitops": {"type": "string", "enum": ["none", "argocd", "flux", "all"], "default": "all"},
    "destination_cluster": {"type": "string"}
  },
  "required": ["target_k8s"],
  "additionalProperties": false
}`

type compatClusterArgs struct {
	TargetK8s          string   `json:"target_k8s"`
	Namespaces         []string `json:"namespaces"`
	GitOps             *string  `json:"gitops"`
	DestinationCluster string   `json:"destination_cluster"`
}

func (k *kubutoTools) compatCluster(ctx context.Context, raw json.RawMessage) ToolResult {
	var a compatClusterArgs
	if err := strictUnmarshal(raw, &a); err != nil {
		return errorResult(errs.InvalidInput("invalid arguments: %v", err))
	}
	if a.TargetK8s == "" {
		return errorResult(errs.InvalidInput("target_k8s is required"))
	}
	ec, e := k.engineClient()
	if e != nil {
		return errorResult(e)
	}
	gitops := api.GitOpsAll
	if a.GitOps != nil {
		gitops = *a.GitOps
	}
	start := time.Now()
	o := api.Options{ScanTypes: []string{"helm"}, GitOpsProvider: gitops, Namespaces: a.Namespaces, DestinationCluster: a.DestinationCluster}
	result, se := k.runScan(ctx, o)
	if se != nil {
		return errorResult(se)
	}
	breaking := compat.CheckResources(ctx, ec, result.Resources, a.TargetK8s)
	api.Finalize(result, o, start)

	unknown := 0
	for _, r := range result.Resources {
		if r.CompatStatus == types.CompatStatusUnknown {
			unknown++
		}
	}
	text := fmt.Sprintf("Checked %d chart row(s) against Kubernetes %s: %d known to break, %d unknown to the engine. %s",
		len(result.Resources), a.TargetK8s, breaking, unknown, Summarize(result))
	return ToolResult{Text: text, Structured: result}
}

// --- helpers --------------------------------------------------------------

// strictUnmarshal rejects unknown argument names, so a typo surfaces as
// INVALID_INPUT instead of being silently ignored.
func strictUnmarshal(raw json.RawMessage, v any) error {
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}

// errorResult renders a classified error as an MCP tool error: the text
// is the same {"error": {...}} object `kubuto -o json` prints.
func errorResult(e *errs.Error) ToolResult {
	body := map[string]any{
		"code":      string(e.Code),
		"message":   e.Error(),
		"retryable": e.Retryable,
	}
	if e.RetryAfter > 0 {
		body["retry_after_seconds"] = int(e.RetryAfter.Seconds())
	}
	data, _ := json.Marshal(map[string]any{"error": body})
	return ToolResult{Text: string(data), IsError: true}
}
