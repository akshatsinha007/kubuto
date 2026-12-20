package client

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestGetChartVersionsWithAuth(t *testing.T) {
	var anonymous, authed int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != "ci-bot" || pass != "s3cret" {
			anonymous++
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		authed++
		_, _ = w.Write([]byte("apiVersion: v1\nentries:\n  api:\n  - version: 2.3.0\n  - version: 2.1.0\n"))
	}))
	defer srv.Close()

	c := NewHelmClient()
	ctx := context.Background()

	// An anonymous lookup fails and is cached...
	_, err := c.GetChartVersions(ctx, srv.URL, "api")
	var statusErr *HTTPStatusError
	if !errors.As(err, &statusErr) || statusErr.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous lookup: want 401, got %v", err)
	}
	// ...but that cached 401 must not be served to a caller with credentials.
	versions, err := c.GetChartVersionsWithAuth(ctx, srv.URL, "api", BasicAuth{Username: "ci-bot", Password: "s3cret"})
	if err != nil || len(versions) != 2 {
		t.Fatalf("authenticated lookup: got %v, %v", versions, err)
	}
	// Repeat lookups with the same credentials come from the cache.
	if _, err := c.GetChartVersionsWithAuth(ctx, srv.URL, "api", BasicAuth{Username: "ci-bot", Password: "s3cret"}); err != nil {
		t.Fatal(err)
	}
	// Wrong credentials are a different cache entry too.
	if _, err := c.GetChartVersionsWithAuth(ctx, srv.URL, "api", BasicAuth{Username: "ci-bot", Password: "wrong"}); err == nil {
		t.Fatal("wrong password: want an error")
	}
	if anonymous != 2 || authed != 1 {
		t.Fatalf("requests: anonymous=%d authed=%d, want 2 and 1", anonymous, authed)
	}
}

func TestBasicAuthCacheKeyHidesPassword(t *testing.T) {
	key := BasicAuth{Username: "u", Password: "hunter2"}.cacheKey("https://charts.example.com")
	if want := "https://charts.example.com"; key == want {
		t.Fatal("credentialed key must differ from the anonymous key")
	}
	for i := 0; i+7 <= len(key); i++ {
		if key[i:i+7] == "hunter2" {
			t.Fatal("cache key contains the plain password")
		}
	}
}
