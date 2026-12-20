package engine

import (
	"errors"
	"strings"

	"github.com/akshatsinha007/kubuto/internal/errs"
)

// Classify maps an error from this package (constructor, transport or
// response handling) to a documented error code.
func Classify(err error) *errs.Error {
	if err == nil {
		return nil
	}
	if e, ok := errs.As(err); ok {
		return e
	}
	var rl *RateLimitError
	if errors.As(err, &rl) {
		e := errs.New(errs.CodeRateLimited, err.Error(), err)
		e.RetryAfter = rl.RetryAfter
		return e
	}
	msg := err.Error()
	switch {
	case strings.Contains(msg, "apiKey is required"), strings.Contains(msg, "unauthorized"):
		return errs.New(errs.CodeAuthRequired,
			"compat engine needs an API key: set engine.api_key in the config file or KUBUTO_ENGINE_API_KEY ("+msg+")", err)
	case strings.Contains(msg, "baseURL is required"):
		return errs.New(errs.CodeEngineUnavailable, "compat engine URL is not configured (engine.url)", err)
	case errs.IsNetworkError(err), strings.Contains(msg, "unexpected status: 5"):
		return errs.New(errs.CodeEngineUnavailable, "compat engine unavailable: "+msg, err)
	}
	return errs.New(errs.CodeInternal, msg, err)
}
