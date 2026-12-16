package cmd

import (
	"context"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"sync"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/ethan-kane-ops/kubectl-fleet/internal/fleet"
	"github.com/ethan-kane-ops/kubectl-fleet/internal/k8s"
	"github.com/ethan-kane-ops/kubectl-fleet/internal/kubeconfig"
)

// readinessInterval is how often the server re-checks its fleet contexts.
// /readyz answers from the last check, so a probe never waits on a cluster.
const readinessInterval = 10 * time.Second

// readinessTimeout bounds one context's check.
const readinessTimeout = 5 * time.Second

// fleetHealth tracks whether the server can read any cluster at all. A
// ServiceAccount token in the fleet kubeconfig that has expired makes every
// tool answer "unauthorized" while the process stays up; this is what
// notices, for /readyz and the log.
//
// A context is usable when a read of the node list succeeds. An expired
// token gets 401 on any request, /version included; the node list is
// chosen because it also catches 403, a credential the cluster no longer
// authorises.
type fleetHealth struct {
	f   *fleetMCP
	log io.Writer

	mu      sync.Mutex
	checked bool
	usable  int
	total   int
	// bad is the cause per unusable context, kept to log changes only.
	bad     map[string]string
	lastErr string
}

func newFleetHealth(f *fleetMCP, log io.Writer) *fleetHealth {
	return &fleetHealth{f: f, log: log}
}

// run checks the fleet now and then every readinessInterval until ctx ends.
func (h *fleetHealth) run(ctx context.Context) {
	t := time.NewTicker(readinessInterval)
	defer t.Stop()
	for {
		h.refresh(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// refresh reads one object from every context the server exposes, records
// how many answered, and logs each context whose state changed.
func (h *fleetHealth) refresh(ctx context.Context) {
	bad := map[string]string{}
	usable, total := 0, 0
	cfg, refs, err := h.f.selectRefs(scopeArgs{})
	if err == nil {
		var results []fleet.ClusterResult[struct{}]
		results, err = runEach(ctx, h.f, cfg, refs, func(ctx context.Context, kc *kubeconfig.Context) (struct{}, error) {
			ctx, cancel := context.WithTimeout(ctx, readinessTimeout)
			defer cancel()
			clients, err := k8s.New(kc)
			if err != nil {
				return struct{}{}, err
			}
			_, err = clients.Typed.CoreV1().Nodes().List(ctx, metav1.ListOptions{Limit: 1})
			return struct{}{}, err
		})
		total = len(refs)
		for _, r := range results {
			if r.Err != nil {
				bad[r.Context] = fleet.Cause(r.Err)
			} else {
				usable++
			}
		}
	}
	if ctx.Err() != nil {
		return
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	prev, prevUsable, first := h.bad, h.usable, !h.checked
	h.checked, h.usable, h.total, h.bad = true, usable, total, bad
	if msg := errText(err); msg != h.lastErr {
		h.lastErr = msg
		if err != nil {
			_, _ = fmt.Fprintf(h.log, "mcp: cannot check fleet contexts: %v\n", err)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(bad)) {
		if prev[name] != bad[name] {
			_, _ = fmt.Fprintf(h.log, "mcp: fleet context %q unusable: %s\n", name, bad[name])
		}
	}
	for _, name := range slices.Sorted(maps.Keys(prev)) {
		if _, still := bad[name]; !still {
			_, _ = fmt.Fprintf(h.log, "mcp: fleet context %q usable again\n", name)
		}
	}
	if usable == 0 && total > 0 && (first || prevUsable > 0) {
		_, _ = fmt.Fprintf(h.log, "mcp: no usable fleet context (0 of %d): not ready until a credential is renewed\n", total)
	}
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// serveReadyz answers 200 while at least one context is usable and 503
// otherwise. One bad cluster must not take the server out of rotation, so
// only a fleet with nothing usable is not ready. The body carries counts,
// never names or causes: the endpoint is unauthenticated. The log has the
// detail.
func (h *fleetHealth) serveReadyz(w http.ResponseWriter, _ *http.Request) {
	h.mu.Lock()
	checked, usable, total := h.checked, h.usable, h.total
	h.mu.Unlock()
	switch {
	case !checked:
		http.Error(w, "not ready: checking fleet contexts", http.StatusServiceUnavailable)
	case usable == 0:
		http.Error(w, fmt.Sprintf("not ready: %d of %d fleet contexts usable", usable, total), http.StatusServiceUnavailable)
	default:
		_, _ = fmt.Fprintf(w, "ok: %d of %d fleet contexts usable\n", usable, total)
	}
}
