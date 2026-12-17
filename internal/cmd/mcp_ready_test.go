package cmd

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// readyz serves h's /readyz handler once and returns the status and body.
func readyz(t *testing.T, h *fleetHealth) (int, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.serveReadyz(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	return rec.Code, rec.Body.String()
}

func healthFleet(t *testing.T, expired ...string) (*fleetMCP, map[string]*fakeCluster) {
	t.Helper()
	clusters := map[string]*fakeCluster{}
	var ctxs []fakeContext
	for _, name := range []string{"a", "b"} {
		c := &fakeCluster{pods: []fakePod{{"default", "web"}}, nodes: 1}
		clusters[name] = c
		ctxs = append(ctxs, fakeContext{name: name, server: c.start(t)})
	}
	for _, name := range expired {
		clusters[name].unauthorized = map[string]bool{"/api/v1/nodes": true}
	}
	return testMCP(t, writeFakeKubeconfig(t, ctxs...)), clusters
}

// TestReadyzTracksUsableContexts: the server is not ready before the first
// check, ready while any context answers an authenticated request, and not
// ready once every context rejects its credential.
func TestReadyzTracksUsableContexts(t *testing.T) {
	f, clusters := healthFleet(t)
	var log bytes.Buffer
	h := newFleetHealth(f, &log)

	if code, body := readyz(t, h); code != http.StatusServiceUnavailable || !strings.Contains(body, "checking") {
		t.Errorf("before the first check: %d %q", code, body)
	}
	h.refresh(context.Background())
	if code, body := readyz(t, h); code != http.StatusOK || !strings.Contains(body, "2 of 2") {
		t.Errorf("all usable: %d %q", code, body)
	}
	if log.Len() != 0 {
		t.Errorf("a healthy fleet logs nothing: %q", &log)
	}

	clusters["a"].unauthorized = map[string]bool{"/api/v1/nodes": true}
	h.refresh(context.Background())
	if code, body := readyz(t, h); code != http.StatusOK || !strings.Contains(body, "1 of 2") {
		t.Errorf("one expired: %d %q, one bad cluster must not make the server unready", code, body)
	}
	if got := log.String(); !strings.Contains(got, `"a"`) || !strings.Contains(got, "unauthorized") || strings.Contains(got, `"b"`) {
		t.Errorf("log should name context a and its cause: %q", got)
	}
	logged := log.Len()
	h.refresh(context.Background())
	if log.Len() != logged {
		t.Errorf("an unchanged state is logged once, not on every check: %q", &log)
	}

	clusters["b"].unauthorized = map[string]bool{"/api/v1/nodes": true}
	h.refresh(context.Background())
	code, body := readyz(t, h)
	if code != http.StatusServiceUnavailable || !strings.Contains(body, "0 of 2") {
		t.Errorf("all expired: %d %q", code, body)
	}
	if strings.Contains(body, "unauthorized") {
		t.Errorf("the unauthenticated body must not carry causes: %q", body)
	}
	if got := log.String(); !strings.Contains(got, "no usable fleet context") {
		t.Errorf("log should say no context is usable: %q", got)
	}

	clusters["a"].unauthorized, clusters["b"].unauthorized = nil, nil
	h.refresh(context.Background())
	if code, _ := readyz(t, h); code != http.StatusOK {
		t.Errorf("rotated credentials: ready = %d", code)
	}
	if got := log.String(); !strings.Contains(got, "usable again") {
		t.Errorf("log should say a context recovered: %q", got)
	}
}

// TestReadyzNeedsAContext: a kubeconfig the server cannot read, or one with
// no matching context, is not ready.
func TestReadyzNeedsAContext(t *testing.T) {
	f := testMCP(t, tmpKubeconfig(t))
	f.exclude = ".*"
	h := newFleetHealth(f, io.Discard)
	h.refresh(context.Background())
	if code, body := readyz(t, h); code != http.StatusServiceUnavailable || !strings.Contains(body, "0 of 0") {
		t.Errorf("no contexts: %d %q", code, body)
	}
}

// TestHealthzStaysGreen: liveness does not depend on any cluster, while
// readiness does.
func TestHealthzStaysGreen(t *testing.T) {
	f, _ := healthFleet(t, "a", "b")
	h := newFleetHealth(f, io.Discard)
	h.refresh(context.Background())
	base := startHTTPWith(t, f, h, func(next http.Handler) http.Handler { return next })

	get := func(path string) int {
		resp, err := http.Get(base + path)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	if got := get("/healthz"); got != http.StatusOK {
		t.Errorf("/healthz = %d, want 200 with every credential expired", got)
	}
	if got := get("/readyz"); got != http.StatusServiceUnavailable {
		t.Errorf("/readyz = %d, want 503 with every credential expired", got)
	}
}
