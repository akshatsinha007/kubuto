package errs

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

func TestRedact(t *testing.T) {
	cases := map[string]string{
		"clone https://user:ghp_secret123@github.com/org/repo failed": "clone https://***@github.com/org/repo failed",
		"header Authorization: Bearer abcdefghijklmnop rejected":      "header Authorization: Bearer *** rejected",
		"GET /x?token=s3cr3t&page=2":                                  "GET /x?token=***&page=2",
		`{"api_key":"k-123456"}`:                                      `{"api_key":"***"}`,
		"password: hunter2":                                           "password: ***",
		"invalid or missing API key (run auth validate)":              "invalid or missing API key (run auth validate)",
		"dial tcp 127.0.0.1:6443: connect: connection refused":        "dial tcp 127.0.0.1:6443: connect: connection refused",
	}
	for in, want := range cases {
		if got := Redact(in); got != want {
			t.Errorf("Redact(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFromKube(t *testing.T) {
	gr := schema.GroupResource{Group: "argoproj.io", Resource: "applications"}
	cases := []struct {
		name      string
		err       error
		code      Code
		retryable bool
	}{
		{"forbidden", apierrors.NewForbidden(gr, "", errors.New("no")), CodeForbidden, false},
		{"unauthorized", apierrors.NewUnauthorized("expired"), CodeAuthRequired, false},
		{"throttled", apierrors.NewTooManyRequests("slow down", 7), CodeRateLimited, true},
		{"deadline", fmt.Errorf("list: %w", context.DeadlineExceeded), CodeTimeout, true},
		{"refused", &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}, CodeClusterUnreachable, true},
		{"other", errors.New("boom"), CodeInternal, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := FromKube(c.err)
			if e.Code != c.code || e.Retryable != c.retryable {
				t.Fatalf("got %s retryable=%v, want %s retryable=%v", e.Code, e.Retryable, c.code, c.retryable)
			}
		})
	}
	if e := FromKube(apierrors.NewTooManyRequests("slow", 7)); e.RetryAfter != 7*time.Second {
		t.Errorf("RetryAfter = %v, want 7s", e.RetryAfter)
	}
}

func TestKubeClientErrorCode(t *testing.T) {
	if got := KubeClientErrorCode(fmt.Errorf("load: %w", fs.ErrNotExist)); got != CodeAuthRequired {
		t.Errorf("missing kubeconfig = %s, want %s", got, CodeAuthRequired)
	}
	if got := KubeClientErrorCode(errors.New("yaml: line 1: bad")); got != CodeInvalidInput {
		t.Errorf("malformed kubeconfig = %s, want %s", got, CodeInvalidInput)
	}
}

func TestExitCodes(t *testing.T) {
	want := map[Code]int{
		CodeInvalidInput:       ExitInvalid,
		CodeClusterUnreachable: ExitClusterFail,
		CodeForbidden:          ExitClusterFail,
		CodeAuthRequired:       ExitClusterFail,
		CodePartialResult:      ExitPartial,
		CodeInternal:           ExitUnexpected,
		CodeEngineUnavailable:  ExitUnexpected,
	}
	for c, w := range want {
		if got := ExitCodeFor(c); got != w {
			t.Errorf("ExitCodeFor(%s) = %d, want %d", c, got, w)
		}
	}
}
