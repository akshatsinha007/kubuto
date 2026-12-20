package cmd

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/akshatsinha007/kubuto/internal/config"
	"github.com/akshatsinha007/kubuto/internal/errs"
)

// These tests run the real `kubuto scan` command end to end against a
// fake Kubernetes API server and a fake chart repository (httptest), so
// flag handling, exit codes and the stdout/stderr split are checked the
// way a script or an agent sees them.

type fakeCluster struct {
	mode string // "ok", "forbidden", "slow"
	repo string // chart repo URL put in each release's Chart.yaml sources
}

func (f *fakeCluster) handler(t *testing.T) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/version":
			fmt.Fprint(w, `{"major":"1","minor":"33","gitVersion":"v1.33.1"}`)
		case r.URL.Path == "/api/v1/secrets":
			switch f.mode {
			case "forbidden":
				w.WriteHeader(http.StatusForbidden)
				fmt.Fprint(w, `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Forbidden","code":403,`+
					`"message":"secrets is forbidden: User \"test\" cannot list resource \"secrets\""}`)
				return
			case "slow":
				select {
				case <-time.After(5 * time.Second):
				case <-r.Context().Done():
					return
				}
			}
			fmt.Fprint(w, f.secretList(t))
		default:
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"NotFound","code":404}`)
		}
	})
}

func (f *fakeCluster) secretList(t *testing.T) string {
	type rel struct{ name, ns, chart, version string }
	rels := []rel{
		{"cert-manager", "cert-manager", "cert-manager", "v1.13.0"},
		{"podinfo", "apps", "podinfo", "6.7.1"},
		{"weird", "apps", "weird-chart", "latest"},
	}
	var items []string
	for _, r := range rels {
		payload, _ := json.Marshal(map[string]any{
			"name": r.name, "namespace": r.ns, "version": 1,
			"info":  map[string]any{"status": "deployed"},
			"chart": map[string]any{"metadata": map[string]any{"name": r.chart, "version": r.version, "sources": []string{f.repo}}},
		})
		var gz bytes.Buffer
		zw := gzip.NewWriter(&gz)
		_, _ = zw.Write(payload)
		_ = zw.Close()
		helmEncoded := base64.StdEncoding.EncodeToString(gz.Bytes())
		data := base64.StdEncoding.EncodeToString([]byte(helmEncoded))
		items = append(items, fmt.Sprintf(`{"metadata":{"name":"sh.helm.release.v1.%s.v1","namespace":"%s","labels":{"owner":"helm"}},"type":"helm.sh/release.v1","data":{"release":"%s"}}`,
			r.name, r.ns, data))
	}
	return `{"kind":"SecretList","apiVersion":"v1","metadata":{},"items":[` + strings.Join(items, ",") + `]}`
}

const fakeIndex = `apiVersion: v1
entries:
  cert-manager:
  - {name: cert-manager, version: v1.16.2}
  - {name: cert-manager, version: v1.13.6}
  - {name: cert-manager, version: v1.13.0}
  podinfo:
  - {name: podinfo, version: 6.7.1}
`

// setupScanEnv starts the fakes and returns the args every scan run needs
// (--kubeconfig, --config).
func setupScanEnv(t *testing.T, mode string) []string {
	t.Helper()
	repo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/index.yaml" {
			fmt.Fprint(w, fakeIndex)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(repo.Close)

	fc := &fakeCluster{mode: mode, repo: repo.URL}
	api := httptest.NewServer(fc.handler(t))
	t.Cleanup(api.Close)

	dir := t.TempDir()
	kc := filepath.Join(dir, "kubeconfig")
	require.NoError(t, os.WriteFile(kc, []byte(fmt.Sprintf(`apiVersion: v1
kind: Config
clusters: [{name: fake, cluster: {server: %q}}]
contexts: [{name: fake, context: {cluster: fake, user: u}}]
current-context: fake
users: [{name: u, user: {token: test-token}}]
`, api.URL)), 0o600))
	cfg := filepath.Join(dir, "config.yaml")
	require.NoError(t, os.WriteFile(cfg, []byte("logging:\n  level: info\n"), 0o600))
	return []string{"--kubeconfig", kc, "--config", cfg}
}

var runMu sync.Mutex

// runKubuto executes the root command in-process with args and returns
// the exit code and what was written to stdout and stderr.
func runKubuto(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	runMu.Lock()
	defer runMu.Unlock()

	resetFlags(rootCmd)
	jsonErrors = false

	oldOut, oldErr := os.Stdout, os.Stderr
	outR, outW, _ := os.Pipe()
	errR, errW, _ := os.Pipe()
	os.Stdout, os.Stderr = outW, errW
	rootCmd.SetOut(outW)
	rootCmd.SetErr(errW)

	var outBuf, errBuf bytes.Buffer
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); _, _ = io.Copy(&outBuf, outR) }()
	go func() { defer wg.Done(); _, _ = io.Copy(&errBuf, errR) }()

	rootCmd.SetArgs(args)
	code := execute(outW, errW)

	_ = outW.Close()
	_ = errW.Close()
	wg.Wait()
	os.Stdout, os.Stderr = oldOut, oldErr
	rootCmd.SetOut(nil)
	rootCmd.SetErr(nil)
	return code, outBuf.String(), errBuf.String()
}

// resetFlags puts every flag of cmd and its children back to its default
// and clears Changed, since cobra keeps flag state between in-process runs.
func resetFlags(cmd *cobra.Command) {
	reset := func(f *pflag.Flag) {
		if sv, ok := f.Value.(pflag.SliceValue); ok {
			def := strings.Trim(f.DefValue, "[]")
			var vals []string
			if def != "" {
				vals = strings.Split(def, ",")
			}
			_ = sv.Replace(vals)
		} else {
			_ = f.Value.Set(f.DefValue)
		}
		f.Changed = false
	}
	cmd.Flags().VisitAll(reset)
	cmd.PersistentFlags().VisitAll(reset)
	for _, c := range cmd.Commands() {
		resetFlags(c)
	}
}

func TestScanIntegration_JSONResult(t *testing.T) {
	base := setupScanEnv(t, "ok")
	code, stdout, stderr := runKubuto(t, append([]string{"scan", "-o", "json"}, base...)...)
	require.Equal(t, errs.ExitOK, code, "stderr: %s", stderr)

	var got struct {
		Metadata struct {
			Timestamp   string   `json:"timestamp"`
			ClusterName string   `json:"cluster_name"`
			ScanTypes   []string `json:"scan_types"`
		} `json:"metadata"`
		Resources []struct {
			ID           string `json:"id"`
			Chart        string `json:"chart"`
			Status       string `json:"update_status"`
			StatusReason string `json:"status_reason"`
			Latest       string `json:"latest_version"`
		} `json:"resources"`
		Statistics map[string]int `json:"statistics"`
	}
	require.NoError(t, json.Unmarshal([]byte(stdout), &got), "stdout must be pure JSON: %q", stdout)
	assert.NotEqual(t, "0001-01-01T00:00:00Z", got.Metadata.Timestamp)
	assert.Equal(t, "fake", got.Metadata.ClusterName)
	assert.Equal(t, []string{"helm"}, got.Metadata.ScanTypes)
	require.Len(t, got.Resources, 3)
	assert.Equal(t, "helm-chart/cert-manager/cert-manager", got.Resources[0].ID)
	assert.Equal(t, "minor-available", got.Resources[0].Status)
	assert.Equal(t, "current", got.Resources[1].Status)
	assert.Equal(t, "version_unparseable", got.Resources[2].StatusReason)
	// unknown rows are not counted as updates
	assert.Equal(t, 1, got.Statistics["updates_available"])
	assert.Equal(t, 1, got.Statistics["unknown_resources"])
	assert.Equal(t, 1, got.Statistics["current_resources"])
}

func TestScanIntegration_ForbiddenExit3WithJSONError(t *testing.T) {
	base := setupScanEnv(t, "forbidden")
	code, stdout, stderr := runKubuto(t, append([]string{"scan", "-o", "json"}, base...)...)
	assert.Equal(t, errs.ExitClusterFail, code)
	var body struct {
		Error struct {
			Code      string `json:"code"`
			Retryable bool   `json:"retryable"`
		} `json:"error"`
	}
	require.NoError(t, json.Unmarshal([]byte(stdout), &body), "stdout: %q", stdout)
	assert.Equal(t, "FORBIDDEN", body.Error.Code)
	assert.False(t, body.Error.Retryable)
	assert.Contains(t, stderr, "Error [FORBIDDEN]")
	assert.NotContains(t, stderr, "Usage:", "usage text must not follow runtime errors")
}

func TestScanIntegration_TableErrorGoesToStderrOnly(t *testing.T) {
	base := setupScanEnv(t, "forbidden")
	code, stdout, stderr := runKubuto(t, append([]string{"scan"}, base...)...)
	assert.Equal(t, errs.ExitClusterFail, code)
	assert.Empty(t, stdout, "no empty table on a failed scan")
	assert.Contains(t, stderr, "forbidden")
}

func TestScanIntegration_TimeoutFlag(t *testing.T) {
	base := setupScanEnv(t, "slow")
	start := time.Now()
	code, stdout, _ := runKubuto(t, append([]string{"scan", "-o", "json", "--timeout", "300ms"}, base...)...)
	assert.Less(t, time.Since(start), 4*time.Second, "--timeout must stop the scan")
	assert.Equal(t, errs.ExitUnexpected, code)
	assert.Contains(t, stdout, `"code": "TIMEOUT"`)
}

func TestScanIntegration_QuietFlag(t *testing.T) {
	base := setupScanEnv(t, "ok")
	code, _, stderr := runKubuto(t, append([]string{"scan"}, base...)...)
	require.Equal(t, errs.ExitOK, code)
	assert.Contains(t, stderr, "Starting scan")
	assert.Contains(t, stderr, "version_unparseable", "table notes go to stderr")

	code, stdout, stderr := runKubuto(t, append([]string{"scan", "-q"}, base...)...)
	require.Equal(t, errs.ExitOK, code)
	assert.NotContains(t, stderr, "Starting scan")
	assert.NotContains(t, stderr, "version_unparseable")
	assert.Contains(t, stdout, "cert-manager")
}

func TestScanIntegration_InvalidInputExit2(t *testing.T) {
	base := setupScanEnv(t, "ok")
	for _, args := range [][]string{
		{"scan", "-o", "xml"},
		{"scan", "--type", "gitops"},
		{"scan", "--filter", "nope"},
		{"scan", "--watch"},
		{"scan", "--dry-run"},
		{"scan", "--no-cache"},
		{"scan", "--all", "--gitops", "argocd"},
	} {
		code, _, stderr := runKubuto(t, append(args, base...)...)
		assert.Equal(t, errs.ExitInvalid, code, "args %v: stderr %s", args, stderr)
		assert.Contains(t, stderr, "INVALID_INPUT", "args %v", args)
	}
}

func TestScanIntegration_MissingKubeconfigExit3(t *testing.T) {
	cfg := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(cfg, []byte("logging:\n  level: info\n"), 0o600))

	missing := filepath.Join(t.TempDir(), "does-not-exist")
	code, stdout, stderr := runKubuto(t, "scan", "-o", "json", "--config", cfg, "--kubeconfig", missing)
	assert.Equal(t, errs.ExitClusterFail, code, stderr)
	assert.Contains(t, stdout, `"code": "AUTH_REQUIRED"`)

	bad := filepath.Join(t.TempDir(), "bad-kubeconfig")
	require.NoError(t, os.WriteFile(bad, []byte("not: [valid"), 0o600))
	code, stdout, stderr = runKubuto(t, "scan", "-o", "json", "--config", cfg, "--kubeconfig", bad)
	assert.Equal(t, errs.ExitInvalid, code, stderr)
	assert.Contains(t, stdout, `"code": "INVALID_INPUT"`)
}

func TestApplyScanFlagOverrides_ConfigWinsUnlessFlagSet(t *testing.T) {
	newFlags := func() *pflag.FlagSet {
		fs := pflag.NewFlagSet("scan", pflag.ContinueOnError)
		fs.Int("batch-size", 5, "")
		fs.Int("concurrency", 10, "")
		fs.Duration("timeout", 5*time.Minute, "")
		return fs
	}
	cfg := loadTestConfig(t, "scanning:\n  batch_size: 2\n  concurrency: 3\n  timeout: 45s\n")

	fs := newFlags()
	require.NoError(t, fs.Parse(nil))
	require.NoError(t, applyScanFlagOverrides(fs, cfg))
	assert.Equal(t, 2, cfg.Scanning.BatchSize, "unset --batch-size must not overwrite config")
	assert.Equal(t, 3, cfg.Scanning.Concurrency)
	assert.Equal(t, 45*time.Second, cfg.Scanning.Timeout)

	fs = newFlags()
	require.NoError(t, fs.Parse([]string{"--batch-size", "7", "--concurrency", "1", "--timeout", "10s"}))
	require.NoError(t, applyScanFlagOverrides(fs, cfg))
	assert.Equal(t, 7, cfg.Scanning.BatchSize)
	assert.Equal(t, 1, cfg.Scanning.Concurrency)
	assert.Equal(t, 10*time.Second, cfg.Scanning.Timeout)

	fs = newFlags()
	require.NoError(t, fs.Parse([]string{"--concurrency", "-1"}))
	err := applyScanFlagOverrides(fs, cfg)
	e, ok := errs.As(err)
	require.True(t, ok)
	assert.Equal(t, errs.CodeInvalidInput, e.Code)
}

func loadTestConfig(t *testing.T, body string) *config.Config {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(p, []byte(body), 0o600))
	cfg, err := config.LoadConfig(p)
	require.NoError(t, err)
	return cfg
}

func TestScanIntegration_ContextFlag(t *testing.T) {
	base := setupScanEnv(t, "ok")
	kc := base[1]
	raw, err := os.ReadFile(kc)
	require.NoError(t, err)
	// Make the current context a dead cluster; "fake" still works.
	multi := strings.Replace(string(raw), "current-context: fake", "current-context: dead", 1)
	multi = strings.Replace(multi, "clusters: [", "clusters: [{name: dead, cluster: {server: \"https://127.0.0.1:1\"}}, ", 1)
	multi = strings.Replace(multi, "contexts: [", "contexts: [{name: dead, context: {cluster: dead, user: u}}, ", 1)
	require.NoError(t, os.WriteFile(kc, []byte(multi), 0o600))

	code, _, _ := runKubuto(t, append([]string{"scan", "-o", "json"}, base...)...)
	assert.Equal(t, errs.ExitClusterFail, code, "current context is the dead cluster")

	code, stdout, stderr := runKubuto(t, append([]string{"scan", "-o", "json", "--context", "fake"}, base...)...)
	require.Equal(t, errs.ExitOK, code, "stderr: %s", stderr)
	assert.Contains(t, stdout, `"cluster_name": "fake"`)
}

func TestBareKubutoExitsInvalidInput(t *testing.T) {
	code, stdout, stderr := runKubuto(t)
	assert.Equal(t, errs.ExitInvalid, code)
	assert.Empty(t, stdout)
	assert.Contains(t, stderr, "Usage:")
	assert.Contains(t, stderr, "no command given")

	code, _, _ = runKubuto(t, "--help")
	assert.Equal(t, errs.ExitOK, code, "--help still succeeds")

	code, _, stderr = runKubuto(t, "no-such-command")
	assert.Equal(t, errs.ExitInvalid, code, "stderr: %s", stderr)
}
