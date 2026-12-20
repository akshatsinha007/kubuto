// Package errs defines kubuto's machine-readable error codes, maps them
// to process exit codes, and classifies errors from the Kubernetes client
// and HTTP lookups into those codes.
//
// The codes are part of the public contract (README "Errors and exit
// codes", the JSON `errors[].code` field and MCP tool errors), so only
// add new ones; never rename or repurpose an existing code.
package errs

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/url"
	"regexp"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/client-go/tools/clientcmd"
)

// Code is a stable, machine-readable error identifier.
type Code string

const (
	// The Kubernetes API server could not be reached (DNS, connection
	// refused, TLS failure).
	CodeClusterUnreachable Code = "CLUSTER_UNREACHABLE"
	// The credentials in use are not allowed to read something the scan
	// needs (RBAC).
	CodeForbidden Code = "FORBIDDEN"
	// The request itself is wrong: a bad flag value, an unknown output
	// format, a missing required argument.
	CodeInvalidInput Code = "INVALID_INPUT"
	// A chart repository, registry or git host could not be reached.
	CodeRepoUnreachable Code = "REPO_UNREACHABLE"
	// Credentials are missing, invalid or expired (cluster or engine).
	CodeAuthRequired Code = "AUTH_REQUIRED"
	// The compat engine is not configured or not reachable.
	CodeEngineUnavailable Code = "ENGINE_UNAVAILABLE"
	// A server asked us to slow down. RetryAfter says how long, when known.
	CodeRateLimited Code = "RATE_LIMITED"
	// Some scanners failed; the result that was produced is incomplete.
	CodePartialResult Code = "PARTIAL_RESULT"
	// The operation ran out of time (--timeout or a server timeout).
	CodeTimeout Code = "TIMEOUT"
	// Anything else. A bug report is welcome.
	CodeInternal Code = "INTERNAL"
)

// Process exit codes. Documented in the README; keep them stable.
const (
	ExitOK          = 0
	ExitUnexpected  = 1
	ExitInvalid     = 2
	ExitClusterFail = 3
	ExitPartial     = 4
)

// Error is a classified error.
type Error struct {
	Code       Code
	Message    string
	Retryable  bool
	RetryAfter time.Duration
	Err        error
}

func (e *Error) Error() string {
	if e.Message != "" {
		return e.Message
	}
	if e.Err != nil {
		return Redact(e.Err.Error())
	}
	return string(e.Code)
}

func (e *Error) Unwrap() error { return e.Err }

// ExitCode maps the error's code to a process exit code.
func (e *Error) ExitCode() int {
	return ExitCodeFor(e.Code)
}

// ExitCodeFor maps a code to a process exit code.
func ExitCodeFor(c Code) int {
	switch c {
	case CodeInvalidInput:
		return ExitInvalid
	case CodeClusterUnreachable, CodeForbidden, CodeAuthRequired:
		return ExitClusterFail
	case CodePartialResult:
		return ExitPartial
	default:
		return ExitUnexpected
	}
}

// New builds a classified error. msg is redacted before being stored.
func New(code Code, msg string, err error) *Error {
	return &Error{Code: code, Message: Redact(msg), Err: err, Retryable: defaultRetryable(code)}
}

// InvalidInput builds an INVALID_INPUT error from a format string.
func InvalidInput(format string, args ...any) *Error {
	return New(CodeInvalidInput, fmt.Sprintf(format, args...), nil)
}

func defaultRetryable(c Code) bool {
	switch c {
	case CodeClusterUnreachable, CodeRepoUnreachable, CodeEngineUnavailable, CodeRateLimited, CodeTimeout:
		return true
	}
	return false
}

// As returns err as an *Error if it is (or wraps) one.
func As(err error) (*Error, bool) {
	var e *Error
	if errors.As(err, &e) {
		return e, true
	}
	return nil, false
}

// FromKube classifies an error returned by the Kubernetes client (typed
// or dynamic) or by building one. Already-classified errors pass through.
func FromKube(err error) *Error {
	if err == nil {
		return nil
	}
	if e, ok := As(err); ok {
		return e
	}
	msg := Redact(err.Error())
	switch {
	case apierrors.IsForbidden(err):
		return &Error{Code: CodeForbidden, Message: msg, Err: err}
	case apierrors.IsUnauthorized(err):
		return &Error{Code: CodeAuthRequired, Message: msg, Err: err}
	case apierrors.IsTooManyRequests(err):
		e := &Error{Code: CodeRateLimited, Message: msg, Err: err, Retryable: true}
		if secs, ok := apierrors.SuggestsClientDelay(err); ok {
			e.RetryAfter = time.Duration(secs) * time.Second
		}
		return e
	case errors.Is(err, context.DeadlineExceeded), apierrors.IsTimeout(err), apierrors.IsServerTimeout(err):
		return &Error{Code: CodeTimeout, Message: msg, Err: err, Retryable: true}
	case errors.Is(err, context.Canceled):
		return &Error{Code: CodeTimeout, Message: msg, Err: err, Retryable: true}
	case isNetworkError(err):
		return &Error{Code: CodeClusterUnreachable, Message: msg, Err: err, Retryable: true}
	}
	return &Error{Code: CodeInternal, Message: msg, Err: err}
}

// KubeClientErrorCode classifies an error from building a Kubernetes
// client out of kubeconfig. A missing kubeconfig file or an empty /
// unconfigured kubeconfig is a credentials problem (exit 3,
// AUTH_REQUIRED); a malformed kubeconfig is invalid input (exit 2).
func KubeClientErrorCode(err error) Code {
	if err != nil && (errors.Is(err, fs.ErrNotExist) || clientcmd.IsEmptyConfig(err)) {
		return CodeAuthRequired
	}
	return CodeInvalidInput
}

// IsNetworkError reports whether err looks like a transport failure
// (DNS, refused connection, TLS, reset) rather than an HTTP answer.
func IsNetworkError(err error) bool { return isNetworkError(err) }

func isNetworkError(err error) bool {
	if err == nil {
		return false
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return true
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) {
		return true
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return true
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return true
	}
	s := strings.ToLower(err.Error())
	for _, needle := range []string{
		"connection refused", "no such host", "connection reset", "i/o timeout",
		"tls:", "x509:", "network is unreachable", "unexpected eof",
	} {
		if strings.Contains(s, needle) {
			return true
		}
	}
	return false
}

var (
	// scheme://user:secret@host → scheme://***@host
	reURLUserinfo = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://)[^/\s@:]+(:[^/\s@]*)?@`)
	// Bearer xxx / Basic xxx
	reAuthScheme = regexp.MustCompile(`(?i)\b(bearer|basic)\s+[A-Za-z0-9._~+/=-]{8,}`)
	// token=xxx, password: xxx, api_key=xxx, "token":"xxx" ...
	reSecretKV = regexp.MustCompile(`(?i)\b(token|access_token|password|passwd|secret|api[_-]?key|x-api-key|private_key)("?\s*[=:]\s*"?)[^\s"&,;]+`)
)

// Redact strips credentials from a message: userinfo in URLs and the
// values of token / password / api key / bearer style fields.
func Redact(s string) string {
	s = reURLUserinfo.ReplaceAllString(s, "${1}***@")
	s = reAuthScheme.ReplaceAllString(s, "${1} ***")
	s = reSecretKV.ReplaceAllString(s, "${1}${2}***")
	return s
}
