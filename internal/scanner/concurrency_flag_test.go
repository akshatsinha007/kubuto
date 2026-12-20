package scanner

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"

	"github.com/akshatsinha007/kubuto/internal/client"
	"github.com/akshatsinha007/kubuto/pkg/types"
)

// TestScanOptionsConcurrencyBoundsLookups proves --concurrency /
// scanning.concurrency reaches the per-resource lookups: with
// Concurrency=1 no two index.yaml fetches overlap, with a larger value
// they do.
func TestScanOptionsConcurrencyBoundsLookups(t *testing.T) {
	var inFlight, maxInFlight int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&inFlight, 1)
		for {
			m := atomic.LoadInt32(&maxInFlight)
			if n <= m || atomic.CompareAndSwapInt32(&maxInFlight, m, n) {
				break
			}
		}
		time.Sleep(40 * time.Millisecond)
		atomic.AddInt32(&inFlight, -1)
		fmt.Fprint(w, "apiVersion: v1\nentries:\n  c:\n  - {name: c, version: 1.0.0}\n")
	}))
	defer srv.Close()

	run := func(concurrency int) int32 {
		atomic.StoreInt32(&maxInFlight, 0)
		hc := client.NewHelmClient() // fresh cache each run
		opts := ScanOptions{Concurrency: concurrency}
		items := []int{0, 1, 2, 3, 4, 5}
		parallelMap(items, opts.concurrency(), func(i int) types.Resource {
			var res types.Resource
			// distinct repo paths so the per-repo index cache doesn't collapse them
			ResolveLatestFromIndex(context.Background(), hc, logr.Discard(), &res,
				fmt.Sprintf("%s/r%d", srv.URL, i), "c", "1.0.0")
			return res
		})
		return atomic.LoadInt32(&maxInFlight)
	}

	assert.Equal(t, int32(1), run(1), "concurrency 1 must serialise lookups")
	assert.Greater(t, run(6), int32(1), "higher concurrency must overlap lookups")
	assert.Equal(t, defaultScanConcurrency, ScanOptions{}.concurrency())
}
