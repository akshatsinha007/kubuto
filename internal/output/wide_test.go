package output

import (
	"strings"
	"testing"

	"github.com/akshatsinha007/kubuto/pkg/types"
)

func TestWideTableShowsReasonAndPrerelease(t *testing.T) {
	result := &types.ScanResult{Resources: []types.Resource{
		{Name: "web", Namespace: "apps", Type: types.ResourceTypeHelmChart, CurrentVersion: "1.0.0",
			LatestVersion: "1.2.0", UpdateStatus: types.UpdateStatusMinor, LatestPrerelease: "2.0.0-rc.1"},
		{Name: "api", Namespace: "apps", Type: types.ResourceTypeHelmChart, CurrentVersion: "2.1.0",
			UpdateStatus: types.UpdateStatusUnknown, StatusReason: types.StatusReasonPrivateRepo},
	}}

	narrow := renderTableText(result, false)
	if strings.Contains(narrow, "REASON") || strings.Contains(narrow, "private_repo") {
		t.Fatalf("plain table should not have the wide columns:\n%s", narrow)
	}
	wide := renderTableText(result, true)
	for _, want := range []string{"REASON", "PRERELEASE", "private_repo", "2.0.0-rc.1"} {
		if !strings.Contains(wide, want) {
			t.Fatalf("wide table is missing %q:\n%s", want, wide)
		}
	}
}
