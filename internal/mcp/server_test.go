package mcp

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/akshatsinha007/kubuto/internal/config"
)

// testClient drives a Server over in-memory pipes, like an MCP host would.
type testClient struct {
	t      *testing.T
	in     *io.PipeWriter
	out    *bufio.Scanner
	nextID int
	done   chan error
}

func startServer(t *testing.T, s *Server) *testClient {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	c := &testClient{t: t, in: inW, out: bufio.NewScanner(outR), done: make(chan error, 1)}
	c.out.Buffer(make([]byte, 0, 1024*1024), 16*1024*1024)
	go func() {
		c.done <- s.Serve(context.Background(), inR, outW)
		_ = outW.Close()
	}()
	t.Cleanup(func() { _ = inW.Close() })
	return c
}

func (c *testClient) send(v any) {
	data, _ := json.Marshal(v)
	_, err := c.in.Write(append(data, '\n'))
	require.NoError(c.t, err)
}

// call sends a request and returns its response (responses to other ids
// are not expected in these sequential tests).
func (c *testClient) call(method string, params any) map[string]any {
	c.nextID++
	c.send(map[string]any{"jsonrpc": "2.0", "id": c.nextID, "method": method, "params": params})
	require.True(c.t, c.out.Scan(), "no response to %s", method)
	var resp map[string]any
	require.NoError(c.t, json.Unmarshal(c.out.Bytes(), &resp))
	assert.Equal(c.t, float64(c.nextID), resp["id"])
	return resp
}

func result(t *testing.T, resp map[string]any) map[string]any {
	t.Helper()
	require.Nil(t, resp["error"], "unexpected RPC error: %v", resp["error"])
	return resp["result"].(map[string]any)
}

// fakeEnv starts a fake Kubernetes API server (Helm release secrets) and
// chart repository, and returns a LoadConfig pointing at them.
func fakeEnv(t *testing.T, engineURL, apiKey string) func() (*config.Config, error) {
	t.Helper()
	repo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "apiVersion: v1\nentries:\n  cert-manager:\n  - {name: cert-manager, version: v1.16.2}\n  - {name: cert-manager, version: v1.17.0-rc.1}\n  - {name: cert-manager, version: v1.13.0}\n")
	}))
	t.Cleanup(repo.Close)

	rel, _ := json.Marshal(map[string]any{
		"name": "certs", "namespace": "cert-manager", "version": 1,
		"info":  map[string]any{"status": "deployed"},
		"chart": map[string]any{"metadata": map[string]any{"name": "cert-manager", "version": "v1.13.0", "sources": []string{repo.URL}}},
	})
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	_, _ = zw.Write(rel)
	_ = zw.Close()
	data := base64.StdEncoding.EncodeToString([]byte(base64.StdEncoding.EncodeToString(gz.Bytes())))

	kube := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/version":
			fmt.Fprint(w, `{"major":"1","minor":"33","gitVersion":"v1.33.1"}`)
		case "/api/v1/secrets":
			fmt.Fprintf(w, `{"kind":"SecretList","apiVersion":"v1","metadata":{},"items":[{"metadata":{"name":"sh.helm.release.v1.certs.v1","namespace":"cert-manager","labels":{"owner":"helm"}},"type":"helm.sh/release.v1","data":{"release":%q}}]}`, data)
		default: // ArgoCD / Flux CRDs not installed
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"NotFound","code":404}`)
		}
	}))
	t.Cleanup(kube.Close)

	kc := filepath.Join(t.TempDir(), "kubeconfig")
	require.NoError(t, os.WriteFile(kc, []byte(fmt.Sprintf(`apiVersion: v1
kind: Config
clusters: [{name: test-cluster, cluster: {server: %q}}]
contexts: [{name: c, context: {cluster: test-cluster, user: u}}]
current-context: c
users: [{name: u, user: {token: t}}]
`, kube.URL)), 0o600))

	return func() (*config.Config, error) {
		cfg := config.GetDefaultConfig()
		cfg.Cluster.Kubeconfig = kc
		cfg.Engine.URL = engineURL
		cfg.Engine.APIKey = apiKey
		cfg.Scanning.Timeout = 30 * time.Second
		return cfg, nil
	}
}

func TestMCP_InitializeAndListTools(t *testing.T) {
	s, err := NewServer(Options{LoadConfig: fakeEnv(t, "", ""), Version: "test"})
	require.NoError(t, err)
	c := startServer(t, s)

	init := result(t, c.call("initialize", map[string]any{"protocolVersion": "2025-06-18"}))
	assert.Equal(t, "2025-06-18", init["protocolVersion"])
	assert.Contains(t, init["instructions"], "status_reason")

	// unknown revision → newest supported
	init = result(t, c.call("initialize", map[string]any{"protocolVersion": "1999-01-01"}))
	assert.Equal(t, SupportedProtocolVersions[0], init["protocolVersion"])

	c.send(map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"})

	tools := result(t, c.call("tools/list", nil))["tools"].([]any)
	var names []string
	for _, raw := range tools {
		tool := raw.(map[string]any)
		names = append(names, tool["name"].(string))
		ann := tool["annotations"].(map[string]any)
		assert.Equal(t, true, ann["readOnlyHint"], tool["name"])
		assert.Equal(t, true, ann["idempotentHint"], tool["name"])
		assert.Equal(t, false, ann["destructiveHint"], tool["name"])
		assert.NotNil(t, tool["inputSchema"])
	}
	// No engine configured → compat tools are not offered.
	assert.Equal(t, []string{"scan_cluster", "get_latest_chart_version"}, names)

	resp := c.call("nope/method", nil)
	assert.Equal(t, float64(codeMethodNotFound), resp["error"].(map[string]any)["code"])
}

func TestMCP_CompatToolsOnlyWithEngineKey(t *testing.T) {
	s, err := NewServer(Options{LoadConfig: fakeEnv(t, "http://127.0.0.1:1", "key")})
	require.NoError(t, err)
	assert.Equal(t, []string{"scan_cluster", "get_latest_chart_version", "check_compat", "compat_cluster"}, s.Tools())
}

func TestMCP_ScanCluster(t *testing.T) {
	s, err := NewServer(Options{LoadConfig: fakeEnv(t, "", ""), Version: "test"})
	require.NoError(t, err)
	c := startServer(t, s)

	res := result(t, c.call("tools/call", map[string]any{"name": "scan_cluster", "arguments": map[string]any{}}))
	require.Equal(t, false, res["isError"], "%v", res["content"])
	text := res["content"].([]any)[0].(map[string]any)["text"].(string)
	assert.Contains(t, text, `cluster "test-cluster"`)
	assert.Contains(t, text, "1 have a newer version")

	sc := res["structuredContent"].(map[string]any)
	rows := sc["resources"].([]any)
	require.Len(t, rows, 1)
	row := rows[0].(map[string]any)
	assert.Equal(t, "cert-manager", row["chart"])
	assert.Equal(t, "certs", row["name"])
	assert.Equal(t, "v1.16.2", row["latest_version"], "exact published version")
	assert.Nil(t, sc["errors"], "missing ArgoCD/Flux CRDs are not errors")
	assert.Equal(t, []any{"helm", "argocd", "flux"}, sc["metadata"].(map[string]any)["scan_types"])
}

func TestMCP_ToolArgumentsCannotChangeCluster(t *testing.T) {
	s, err := NewServer(Options{LoadConfig: fakeEnv(t, "", "")})
	require.NoError(t, err)
	c := startServer(t, s)
	for _, args := range []map[string]any{
		{"kubeconfig": "/etc/kubernetes/admin.conf"},
		{"context": "prod"},
		{"gitops": "jenkins"},
	} {
		res := result(t, c.call("tools/call", map[string]any{"name": "scan_cluster", "arguments": args}))
		assert.Equal(t, true, res["isError"], "args %v", args)
		text := res["content"].([]any)[0].(map[string]any)["text"].(string)
		assert.Contains(t, text, `"code":"INVALID_INPUT"`, "args %v", args)
	}
}

func TestMCP_ScanClusterUnreachableIsToolError(t *testing.T) {
	load := func() (*config.Config, error) {
		kc := filepath.Join(t.TempDir(), "kubeconfig")
		_ = os.WriteFile(kc, []byte("apiVersion: v1\nkind: Config\nclusters: [{name: x, cluster: {server: \"https://127.0.0.1:1\"}}]\ncontexts: [{name: x, context: {cluster: x, user: u}}]\ncurrent-context: x\nusers: [{name: u, user: {token: secret-value}}]\n"), 0o600)
		cfg := config.GetDefaultConfig()
		cfg.Cluster.Kubeconfig = kc
		cfg.Cluster.Timeout = 2 * time.Second
		return cfg, nil
	}
	s, err := NewServer(Options{LoadConfig: load})
	require.NoError(t, err)
	c := startServer(t, s)
	res := result(t, c.call("tools/call", map[string]any{"name": "scan_cluster", "arguments": map[string]any{"gitops": "none"}}))
	assert.Equal(t, true, res["isError"])
	text := res["content"].([]any)[0].(map[string]any)["text"].(string)
	var body struct {
		Error struct {
			Code      string `json:"code"`
			Retryable bool   `json:"retryable"`
		} `json:"error"`
	}
	require.NoError(t, json.Unmarshal([]byte(text), &body))
	assert.Equal(t, "CLUSTER_UNREACHABLE", body.Error.Code)
	assert.True(t, body.Error.Retryable)
	assert.NotContains(t, text, "secret-value")
}

func TestMCP_GetLatestChartVersion(t *testing.T) {
	s, err := NewServer(Options{LoadConfig: fakeEnv(t, "", "")})
	require.NoError(t, err)
	c := startServer(t, s)

	repo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/public/index.yaml":
			fmt.Fprint(w, "apiVersion: v1\nentries:\n  app:\n  - {name: app, version: v2.0.0-beta.1}\n  - {name: app, version: v1.4.0}\n")
		case "/private/index.yaml":
			w.WriteHeader(http.StatusUnauthorized)
		default:
			http.NotFound(w, r)
		}
	}))
	defer repo.Close()

	call := func(args map[string]any) (bool, string, map[string]any) {
		res := result(t, c.call("tools/call", map[string]any{"name": "get_latest_chart_version", "arguments": args}))
		text := res["content"].([]any)[0].(map[string]any)["text"].(string)
		sc, _ := res["structuredContent"].(map[string]any)
		return res["isError"].(bool), text, sc
	}

	isErr, _, sc := call(map[string]any{"repo_url": repo.URL + "/public", "chart": "app"})
	require.False(t, isErr)
	assert.Equal(t, "v1.4.0", sc["latest_version"])
	assert.Equal(t, "v2.0.0-beta.1", sc["latest_prerelease"])

	for args, code := range map[string]string{
		`{"repo_url":"` + repo.URL + `/private","chart":"app"}`: "AUTH_REQUIRED",
		`{"repo_url":"` + repo.URL + `/public","chart":"nope"}`: "INVALID_INPUT",
		`{"repo_url":"oci://ghcr.io/x","chart":"app"}`:          "INVALID_INPUT",
		`{"repo_url":"file:///etc/passwd","chart":"app"}`:       "INVALID_INPUT",
		`{"repo_url":"http://127.0.0.1:1","chart":"app"}`:       "REPO_UNREACHABLE",
	} {
		var a map[string]any
		require.NoError(t, json.Unmarshal([]byte(args), &a))
		isErr, text, _ := call(a)
		assert.True(t, isErr, args)
		assert.True(t, strings.Contains(text, `"code":"`+code+`"`), "%s → %s", args, text)
	}
}

func TestMCP_ResourcesAndCancellation(t *testing.T) {
	s, err := NewServer(Options{LoadConfig: fakeEnv(t, "", "")})
	require.NoError(t, err)

	block := make(chan struct{})
	s.AddTool(Tool{Name: "slow", InputSchema: json.RawMessage(`{"type":"object"}`),
		Handler: func(ctx context.Context, _ json.RawMessage) ToolResult {
			select {
			case <-ctx.Done():
			case <-block:
			}
			return ToolResult{Text: "done"}
		}})
	c := startServer(t, s)

	list := result(t, c.call("resources/list", nil))["resources"].([]any)
	require.Len(t, list, 1)
	read := result(t, c.call("resources/read", map[string]any{"uri": "kubuto://schema/scan-result"}))
	content := read["contents"].([]any)[0].(map[string]any)
	assert.Equal(t, "application/schema+json", content["mimeType"])
	assert.Contains(t, content["text"], `"status_reason"`)

	// A cancelled call gets no response; the next request still works.
	c.nextID++
	slowID := c.nextID
	c.send(map[string]any{"jsonrpc": "2.0", "id": slowID, "method": "tools/call", "params": map[string]any{"name": "slow"}})
	c.send(map[string]any{"jsonrpc": "2.0", "method": "notifications/cancelled", "params": map[string]any{"requestId": slowID}})
	resp := c.call("ping", nil)
	assert.NotNil(t, resp["result"])
	close(block)
}
