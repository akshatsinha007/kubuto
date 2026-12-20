package scanner

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/akshatsinha007/kubuto/internal/client"
	"github.com/akshatsinha007/kubuto/pkg/types"
)

func TestResolvedHelmVersion(t *testing.T) {
	cases := []struct{ target, synced, want string }{
		{"6.5.0", "6.4.0", "6.5.0"}, // exact pins are reported as written
		{"18.*", "18.0.0", "18.0.0"},
		{">=1.2.0 <2.0.0", "1.4.1", "1.4.1"},
		{"*", "3.1.0", "3.1.0"},
		{"18.*", "", "18.*"},        // nothing resolved yet: keep the range
		{"18.*", "a1b2c3d", "18.*"}, // not a chart version
		{"", "4.0.0", "4.0.0"},      // empty targetRevision means latest
	}
	for _, tc := range cases {
		assert.Equal(t, tc.want, resolvedHelmVersion(tc.target, tc.synced), "target=%q synced=%q", tc.target, tc.synced)
	}
}

func TestHelmSourceURL(t *testing.T) {
	assert.Equal(t, "oci://registry-1.docker.io/bitnamicharts", helmSourceURL("registry-1.docker.io/bitnamicharts"))
	assert.Equal(t, "oci://ghcr.io/x", helmSourceURL("oci://ghcr.io/x"))
	assert.Equal(t, "https://charts.example.com", helmSourceURL("https://charts.example.com"))
	assert.Equal(t, "", helmSourceURL(""))
}

func chartIndexServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("apiVersion: v1\nentries:\n  redis:\n  - version: 20.1.0\n  - version: 18.0.0\n"))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestArgoRangeUsesSyncedRevision(t *testing.T) {
	srv := chartIndexServer(t)
	s := NewArgoCDScanner(nil, nil, client.NewHelmClient(), "api", logr.Discard())
	app := unstructured.Unstructured{Object: map[string]interface{}{
		"metadata": map[string]interface{}{"name": "redis", "namespace": "argocd"},
		"spec": map[string]interface{}{"source": map[string]interface{}{
			"repoURL": srv.URL, "chart": "redis", "targetRevision": "18.*",
		}},
		"status": map[string]interface{}{"sync": map[string]interface{}{"status": "Synced", "revision": "18.0.0"}},
	}}
	rows, err := s.processApplication(context.Background(), app, ScanOptions{}, nil)
	assert.NoError(t, err)
	assert.Equal(t, "18.0.0", rows[0].CurrentVersion)
	assert.Equal(t, "20.1.0", rows[0].LatestVersion)
	assert.Equal(t, types.UpdateStatusMajor, rows[0].UpdateStatus)
}

func TestArgoMultiSourceUsesMatchingRevision(t *testing.T) {
	srv := chartIndexServer(t)
	s := NewArgoCDScanner(nil, nil, client.NewHelmClient(), "api", logr.Discard())
	app := buildMultiSourceApp("cache", "argocd", []interface{}{
		map[string]interface{}{"repoURL": "https://git.example.com/values", "ref": "values"},
		map[string]interface{}{"repoURL": srv.URL, "chart": "redis", "targetRevision": "18.x"},
	}, nil)
	app.Object["status"] = map[string]interface{}{"sync": map[string]interface{}{
		"revisions": []interface{}{"0123abcd", "18.0.0"},
	}}
	rows, err := s.processApplication(context.Background(), app, ScanOptions{}, nil)
	assert.NoError(t, err)
	if assert.Len(t, rows, 1) {
		assert.Equal(t, "18.0.0", rows[0].CurrentVersion)
		assert.Equal(t, "20.1.0", rows[0].LatestVersion)
	}
}

func TestArgoSchemelessOCIChartSource(t *testing.T) {
	s := NewArgoCDScanner(nil, nil, client.NewHelmClient(), "api", logr.Discard())
	app := buildApp("nginx", "argocd", nil)
	app.Object["spec"].(map[string]interface{})["source"] = map[string]interface{}{
		"repoURL": "registry-1.docker.io/bitnamicharts", "chart": "nginx", "targetRevision": "18.1.0",
	}
	rows, err := s.processApplication(context.Background(), app, ScanOptions{}, nil)
	assert.NoError(t, err)
	assert.Equal(t, types.StatusReasonOCINotSupported, rows[0].StatusReason)
	assert.Equal(t, "registry-1.docker.io/bitnamicharts", rows[0].Repository)
}
