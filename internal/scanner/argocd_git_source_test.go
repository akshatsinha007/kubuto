package scanner

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"

	"github.com/akshatsinha007/kubuto/internal/client"
	"github.com/akshatsinha007/kubuto/pkg/types"
)

func TestProcessGitSource_NoDependenciesReportsNotAChartRepo(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/org/repo/-/raw/main/git-chart/Chart.yaml" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte("name: git-chart\nversion: 1.0.0\n"))
	}))
	defer server.Close()

	s := NewArgoCDScanner(nil, nil, nil, "api", logr.Discard())
	s.gitClient = client.NewGitClient("")
	app := buildApp("git-app", "argocd", nil)
	source := map[string]interface{}{
		"repoURL":        server.URL + "/org/repo.git",
		"path":           "git-chart",
		"targetRevision": "main",
	}

	rows, err := s.processGitSource(context.Background(), app, source, ScanOptions{}, nil, appMeta{})
	assert.NoError(t, err)
	if assert.Len(t, rows, 1) {
		assert.Equal(t, "1.0.0", rows[0].CurrentVersion)
		assert.Equal(t, types.UpdateStatusUnknown, rows[0].UpdateStatus)
		assert.Equal(t, types.StatusReasonNotAChartRepo, rows[0].StatusReason)
		assert.Equal(t, types.CompatStatusNeedsGitOps, rows[0].CompatStatus)
	}
}
