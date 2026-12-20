package scanner

import (
	"errors"
	"net/http"
	"strings"

	"github.com/akshatsinha007/kubuto/internal/client"
	"github.com/akshatsinha007/kubuto/pkg/types"
)

// reasonFromLookupError maps an error from a chart-repo / Artifact Hub /
// registry lookup to the StatusReason reported on the row.
func reasonFromLookupError(err error) types.StatusReason {
	if err == nil {
		return ""
	}
	if errors.Is(err, client.ErrChartNotFound) {
		return types.StatusReasonChartNotInRepo
	}
	var statusErr *client.HTTPStatusError
	if errors.As(err, &statusErr) {
		switch statusErr.StatusCode {
		case http.StatusUnauthorized, http.StatusForbidden:
			return types.StatusReasonPrivateRepo
		}
	}
	return types.StatusReasonRepoUnreachable
}

// reasonPriority ranks failure reasons when several candidate sources
// failed, so the most actionable explanation (credentials needed) wins
// over a generic one (unreachable).
func reasonPriority(r types.StatusReason) int {
	switch r {
	case types.StatusReasonPrivateRepo:
		return 4
	case types.StatusReasonChartNotInRepo:
		return 3
	case types.StatusReasonRepoUnreachable:
		return 2
	case "":
		return 0
	default:
		return 1
	}
}

// looksLikeVersionRange reports whether v is a semver constraint (as Flux
// allows in spec.chart.spec.version) rather than a single version.
func looksLikeVersionRange(v string) bool {
	v = strings.TrimSpace(v)
	if v == "" || v == "*" {
		return v == "*"
	}
	if strings.ContainsAny(v, "<>=~^,| ") {
		return true
	}
	return strings.Contains(v, ".x") || strings.Contains(v, ".*")
}

// unparseableVersionReason picks the reason for a current version that
// version.Parse rejected.
func unparseableVersionReason(v string) types.StatusReason {
	if looksLikeVersionRange(v) {
		return types.StatusReasonVersionRange
	}
	return types.StatusReasonVersionUnparseable
}
