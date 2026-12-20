package api

import (
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/akshatsinha007/kubuto/internal/config"
	"github.com/akshatsinha007/kubuto/internal/errs"
	"github.com/akshatsinha007/kubuto/pkg/types"
)

var update = flag.Bool("update", false, "rewrite golden files")

func sampleResult() *types.ScanResult {
	return &types.ScanResult{
		Metadata: types.ScanMetadata{
			ClusterName:   "prod",
			KubutoVersion: "test",
			ScanTypes:     []string{"helm", "argocd"},
		},
		Resources: []types.Resource{
			{Name: "podinfo", Namespace: "apps", Type: types.ResourceTypeHelmChart, Chart: "podinfo",
				CurrentVersion: "6.7.1", Repository: "https://stefanprodan.github.io/podinfo", UpdateStatus: types.UpdateStatusCurrent},
			{Name: "cert-manager", Namespace: "cert-manager", Type: types.ResourceTypeHelmChart, Chart: "cert-manager",
				CurrentVersion: "v1.13.0", LatestVersion: "1.16.2", LatestMinor: "1.16.2", LatestPatch: "1.13.6",
				Repository: "https://charts.jetstack.io", UpdateStatus: types.UpdateStatusMinor},
			{Name: "app", Namespace: "argocd", Type: types.ResourceTypeArgoApp, Chart: "thing",
				CurrentVersion: "1.0.0", Repository: "oci://registry.example.com/charts", UpdateStatus: types.UpdateStatusUnknown,
				StatusReason: types.StatusReasonOCINotSupported, DestinationServer: "https://kubernetes.default.svc", DestinationNamespace: "thing"},
		},
		Statistics: types.ScanStats{FailedScans: 1},
		Errors: []types.ScanError{{Code: "FORBIDDEN", Message: "scanner Flux failed: forbidden",
			Scanner: "Flux", Resource: "helmreleases.helm.toolkit.fluxcd.io"}},
	}
}

// TestScanResultJSONGolden locks the JSON shape of a scan result — the
// contract agents and scripts parse. A diff here is a contract change:
// make it additive (new omitempty fields), then run
// `go test ./pkg/api -run Golden -update` and review the golden file.
func TestScanResultJSONGolden(t *testing.T) {
	result := sampleResult()
	Finalize(result, Options{}, time.Time{})
	got, err := json.MarshalIndent(result, "", "  ")
	require.NoError(t, err)
	got = append(got, '\n')

	golden := filepath.Join("testdata", "scan_result.golden.json")
	if *update {
		require.NoError(t, os.WriteFile(golden, got, 0o644))
	}
	want, err := os.ReadFile(golden)
	require.NoError(t, err)
	assert.Equal(t, string(want), string(got))
}

func TestFinalizeStatisticsAndIDs(t *testing.T) {
	result := sampleResult()
	Finalize(result, Options{}, time.Now().Add(-time.Second))
	st := result.Statistics
	assert.Equal(t, 3, st.TotalResources)
	assert.Equal(t, 1, st.CurrentResources)
	assert.Equal(t, 1, st.UpdatesAvailable, "unknown rows must not count as updates")
	assert.Equal(t, 1, st.UnknownResources)
	assert.Equal(t, 1, st.FailedScans, "scanner failures are preserved")
	assert.Equal(t, "argocd-application/argocd/app", result.Resources[0].ID)
	assert.NotEmpty(t, result.Metadata.Duration)
	assert.False(t, result.Metadata.Timestamp.IsZero())

	// duplicate rows get unique ids
	rs := []types.Resource{{Name: "a", Type: "x"}, {Name: "a", Type: "x"}}
	assignIDs(rs)
	assert.NotEqual(t, rs[0].ID, rs[1].ID)
}

func TestAssess(t *testing.T) {
	assert.Nil(t, Assess(&types.ScanResult{}))

	partial := sampleResult()
	e := Assess(partial)
	require.NotNil(t, e)
	assert.Equal(t, errs.CodePartialResult, e.Code)
	assert.Equal(t, errs.ExitPartial, e.ExitCode())

	dead := &types.ScanResult{
		Metadata:   types.ScanMetadata{ScanTypes: []string{"helm"}},
		Statistics: types.ScanStats{FailedScans: 1},
		Errors:     []types.ScanError{{Code: "CLUSTER_UNREACHABLE", Message: "refused", Retryable: true}},
	}
	e = Assess(dead)
	require.NotNil(t, e)
	assert.Equal(t, errs.CodeClusterUnreachable, e.Code)
	assert.Equal(t, errs.ExitClusterFail, e.ExitCode())
	assert.True(t, e.Retryable)
}

func TestOptionsValidate(t *testing.T) {
	cfg := config.GetDefaultConfig()
	ok := Options{Config: cfg, ScanTypes: []string{"helm", "image"}, GitOpsProvider: "all", SortBy: "status",
		Filters: []string{"major", "minor-available", "unknown"}}
	assert.NoError(t, ok.Validate())

	for name, o := range map[string]Options{
		"no config":   {},
		"bad type":    {Config: cfg, ScanTypes: []string{"gitops"}},
		"bad gitops":  {Config: cfg, GitOpsProvider: "jenkins"},
		"bad sort":    {Config: cfg, SortBy: "size"},
		"bad filter":  {Config: cfg, Filters: []string{"huge"}},
		"neg conc":    {Config: cfg, Concurrency: -1},
		"neg timeout": {Config: cfg, Timeout: -time.Second},
	} {
		err := o.Validate()
		e, isE := errs.As(err)
		if assert.True(t, isE, name) {
			assert.Equal(t, errs.CodeInvalidInput, e.Code, name)
		}
	}
}
