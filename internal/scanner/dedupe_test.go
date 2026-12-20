package scanner

import (
	"testing"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"

	"github.com/akshatsinha007/kubuto/pkg/types"
)

func TestFluxHelmReleaseKey(t *testing.T) {
	s := NewFluxScanner(nil, newFluxDynamicClient(), nil, logr.Discard())
	cases := []struct {
		name string
		mut  func(spec map[string]interface{})
		want string
	}{
		{"own name in own namespace", func(map[string]interface{}) {}, "flux-system/podinfo"},
		{"target namespace prefixes the name", func(spec map[string]interface{}) { spec["targetNamespace"] = "web" }, "web/web-podinfo"},
		{"releaseName wins", func(spec map[string]interface{}) {
			spec["targetNamespace"] = "web"
			spec["releaseName"] = "frontend"
		}, "web/frontend"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rel := buildHelmRelease("podinfo", "flux-system", "", nil)
			tc.mut(rel.Object["spec"].(map[string]interface{}))
			res := s.processHelmRelease(t.Context(), rel, ScanOptions{}, "")
			assert.Equal(t, tc.want, res.ManagedRelease)
		})
	}

	rel := withHistory(buildHelmRelease("podinfo", "flux-system", "web", nil),
		snapshot("web-podinfo-1a2b3c", "web", "test-chart", "1.0.0", "deployed"))
	res := s.processHelmRelease(t.Context(), rel, ScanOptions{}, "")
	assert.Equal(t, "web/web-podinfo-1a2b3c", res.ManagedRelease, "the deployed record names the release exactly")

	remote := buildHelmRelease("podinfo", "flux-system", "", map[string]interface{}{"secretRef": map[string]interface{}{"name": "spoke"}})
	res = s.processHelmRelease(t.Context(), remote, ScanOptions{}, "")
	assert.Empty(t, res.ManagedRelease, "a release on a remote cluster has no local Helm record")
}

func TestDropManagedHelmDuplicates(t *testing.T) {
	in := []types.Resource{
		{Type: types.ResourceTypeFluxRelease, Name: "podinfo", Namespace: "web", Chart: "podinfo", CurrentVersion: "6.5.0",
			ManagedRelease: "web/web-podinfo", StatusReason: types.StatusReasonOCINotSupported, UpdateStatus: types.UpdateStatusUnknown},
		{Type: types.ResourceTypeHelmChart, Name: "web-podinfo", Namespace: "web", Chart: "podinfo", CurrentVersion: "6.5.0",
			LatestVersion: "6.7.1", LatestMinor: "6.7.1", UpdateStatus: types.UpdateStatusMinor},
		{Type: types.ResourceTypeHelmChart, Name: "podinfo", Namespace: "apps", Chart: "podinfo", CurrentVersion: "6.7.1"},
		{Type: types.ResourceTypeArgoApp, Name: "web-podinfo", Namespace: "web"},
	}
	out := dropManagedHelmDuplicates(in)
	if assert.Len(t, out, 3) {
		assert.Equal(t, types.ResourceTypeFluxRelease, out[0].Type)
		assert.Equal(t, "6.7.1", out[0].LatestVersion, "the Flux row takes the answer the Helm row found")
		assert.Empty(t, out[0].StatusReason)
		assert.Equal(t, "apps", out[1].Namespace, "unrelated Helm releases stay")
		assert.Equal(t, types.ResourceTypeArgoApp, out[2].Type)
	}

	// A Flux row that resolved on its own keeps its own answer.
	in[0].LatestVersion, in[0].StatusReason = "6.6.0", ""
	out = dropManagedHelmDuplicates(in)
	assert.Equal(t, "6.6.0", out[0].LatestVersion)
}
