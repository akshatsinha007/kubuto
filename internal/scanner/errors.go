package scanner

import (
	"errors"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/akshatsinha007/kubuto/internal/errs"
	"github.com/akshatsinha007/kubuto/pkg/types"
)

// ListError records that a scanner could not list one kind of object in
// one namespace ("" = cluster-wide). Scanners keep going after a ListError
// and return what they did find, joined with every ListError they hit
// (errors.Join), so the coordinator can report partial results with a
// precise code per failure.
type ListError struct {
	Namespace string
	Resource  string // e.g. "secrets", "applications.argoproj.io"
	Err       error
}

func (e *ListError) Error() string {
	return fmt.Sprintf("list %s in %s: %v", e.Resource, scopeForLog(e.Namespace), e.Err)
}

func (e *ListError) Unwrap() error { return e.Err }

// isNotInstalled reports whether a list error just means the CRD isn't
// installed in this cluster (the API answers 404 for an unknown resource).
// That's "nothing to scan", not a failure.
func isNotInstalled(err error) bool {
	return apierrors.IsNotFound(err)
}

// toScanErrors flattens an error returned by a scanner (possibly an
// errors.Join of ListErrors) into classified, redacted ScanErrors.
func toScanErrors(scannerName string, err error) []types.ScanError {
	if err == nil {
		return nil
	}
	var leaves []error
	var walk func(error)
	walk = func(e error) {
		if j, ok := e.(interface{ Unwrap() []error }); ok {
			for _, inner := range j.Unwrap() {
				walk(inner)
			}
			return
		}
		leaves = append(leaves, e)
	}
	walk(err)

	out := make([]types.ScanError, 0, len(leaves))
	for _, leaf := range leaves {
		se := types.ScanError{Scanner: scannerName, Err: leaf}
		var le *ListError
		if errors.As(leaf, &le) {
			se.Namespace = le.Namespace
			se.Resource = le.Resource
		}
		classified := errs.FromKube(leaf)
		se.Code = string(classified.Code)
		se.Retryable = classified.Retryable
		se.RetryAfterSeconds = int(classified.RetryAfter.Seconds())
		se.Message = errs.Redact(fmt.Sprintf("scanner %s failed: %v", scannerName, leaf))
		out = append(out, se)
	}
	return out
}
