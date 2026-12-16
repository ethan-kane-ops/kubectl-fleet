package cmd

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	authnv1 "k8s.io/api/authentication/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

// fakeReviews answers TokenReviews: "good" and "other" authenticate with
// the kubectl-fleet-mcp audience, "wrong-aud" authenticates without it,
// "broken" makes the review fail, anything else is rejected.
func fakeReviews(t *testing.T) (*fake.Clientset, *atomic.Int32) {
	t.Helper()
	var n atomic.Int32
	cs := fake.NewSimpleClientset()
	cs.PrependReactor("create", "tokenreviews", func(a k8stesting.Action) (bool, runtime.Object, error) {
		n.Add(1)
		tr := a.(k8stesting.CreateAction).GetObject().(*authnv1.TokenReview)
		if !slices.Equal(tr.Spec.Audiences, []string{defaultAudience}) {
			t.Errorf("review asked for audiences %v", tr.Spec.Audiences)
		}
		out := tr.DeepCopy()
		switch tr.Spec.Token {
		case "good":
			out.Status = authnv1.TokenReviewStatus{Authenticated: true, Audiences: []string{defaultAudience},
				User: authnv1.UserInfo{Username: "system:serviceaccount:agents:sre-agent"}}
		case "other":
			out.Status = authnv1.TokenReviewStatus{Authenticated: true, Audiences: []string{defaultAudience},
				User: authnv1.UserInfo{Username: "system:serviceaccount:default:default"}}
		case "wrong-aud":
			out.Status = authnv1.TokenReviewStatus{Authenticated: true, User: authnv1.UserInfo{Username: "alice"}}
		case "broken":
			return true, nil, errors.New("apiserver unavailable")
		}
		return true, out, nil
	})
	return cs, &n
}

// startHTTP serves f over HTTP on a loopback port behind authn and returns
// the base URL; the server stops when the test ends.
func startHTTP(t *testing.T, f *fleetMCP, authn func(http.Handler) http.Handler) string {
	t.Helper()
	return startHTTPWith(t, f, newFleetHealth(f, io.Discard), authn)
}

// startHTTPWith is startHTTP with the fleet health the server reports on
// /readyz.
func startHTTPWith(t *testing.T, f *fleetMCP, h *fleetHealth, authn func(http.Handler) http.Handler) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- serveMCPListener(ctx, ln, newFleetMCPServer(f), h, authn, "test", io.Discard) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("serve: %v", err)
		}
	})
	return "http://" + ln.Addr().String()
}

type bearer struct {
	token string
	next  http.RoundTripper
}

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return b.next.RoundTrip(r)
}

func httpSession(t *testing.T, base, token string) (*mcp.ClientSession, error) {
	t.Helper()
	tr := &http.Transport{}
	t.Cleanup(tr.CloseIdleConnections)
	transport := &mcp.StreamableClientTransport{Endpoint: base + "/mcp", HTTPClient: &http.Client{Transport: bearer{token, tr}}, MaxRetries: -1}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(context.Background(), transport, nil)
	if err == nil {
		t.Cleanup(func() { _ = cs.Close() })
	}
	return cs, err
}

func post(t *testing.T, url, token string) int {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, url, bytes.NewBufferString(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	tr := &http.Transport{}
	defer tr.CloseIdleConnections()
	resp, err := (&http.Client{Transport: tr}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

func TestMCPHTTPTokenReview(t *testing.T) {
	path, _, _ := mcpFleet(t)
	cs, reviews := fakeReviews(t)
	auth := newTokenReviewAuth(cs.AuthenticationV1().TokenReviews(), []string{defaultAudience}, []string{"system:serviceaccount:agents:sre-agent"}, io.Discard)
	base := startHTTP(t, testMCP(t, path), auth.middleware)

	for _, tc := range []struct {
		token string
		want  int
	}{
		{"", http.StatusUnauthorized},
		{"junk", http.StatusUnauthorized},
		{"wrong-aud", http.StatusUnauthorized},
		{"other", http.StatusForbidden},
		{"broken", http.StatusServiceUnavailable},
	} {
		if got := post(t, base+"/mcp", tc.token); got != tc.want {
			t.Errorf("token %q: status %d, want %d", tc.token, got, tc.want)
		}
	}
	if got := post(t, base+"/healthz", ""); got != http.StatusOK {
		t.Errorf("/healthz: %d", got)
	}

	before := reviews.Load()
	session, err := httpSession(t, base, "good")
	if err != nil {
		t.Fatalf("connect with a good token: %v", err)
	}
	got, err := call[StatusResult](t, session, toolStatus, map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Items) != 2 || len(got.Errors) != 1 {
		t.Errorf("status over HTTP: %+v", got)
	}
	if n := reviews.Load() - before; n != 1 {
		t.Errorf("%d token reviews for one token, want 1 (cached)", n)
	}
	if _, err := httpSession(t, base, "junk"); err == nil {
		t.Error("connect with a bad token must fail")
	}
}

func TestTokenReviewCacheExpires(t *testing.T) {
	cs, reviews := fakeReviews(t)
	auth := newTokenReviewAuth(cs.AuthenticationV1().TokenReviews(), []string{defaultAudience}, nil, io.Discard)
	now := time.Unix(1000, 0)
	auth.now = func() time.Time { return now }
	ctx := context.Background()
	if v := auth.review(ctx, "good"); v.status != 0 {
		t.Fatalf("good: %+v", v)
	}
	auth.review(ctx, "good")
	if reviews.Load() != 1 {
		t.Fatalf("reviews = %d, want 1 within the ttl", reviews.Load())
	}
	now = now.Add(auth.ttl + time.Second)
	auth.review(ctx, "good")
	if reviews.Load() != 2 {
		t.Fatalf("reviews = %d, want a fresh review after the ttl", reviews.Load())
	}
	// A failed review is not cached.
	auth.review(ctx, "broken")
	auth.review(ctx, "broken")
	if reviews.Load() != 4 {
		t.Fatalf("reviews = %d, want both failures retried", reviews.Load())
	}
}

func TestBearerToken(t *testing.T) {
	for header, want := range map[string]string{
		"Bearer abc":                             "abc",
		"bearer abc":                             "abc",
		"Bearer  abc ":                           "abc",
		"Basic abc":                              "",
		"Bearer":                                 "",
		"Bearer ":                                "",
		"":                                       "",
		"Bearer " + strings.Repeat("x", 17*1024): "",
	} {
		r, _ := http.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set("Authorization", header)
		got, ok := bearerToken(r)
		if got != want || ok != (want != "") {
			t.Errorf("%.20q: got %q %v, want %q", header, got, ok, want)
		}
	}
}

func TestMCPHTTPAuthNone(t *testing.T) {
	path, _, _ := mcpFleet(t)
	base := startHTTP(t, testMCP(t, path), func(h http.Handler) http.Handler { return h })
	session, err := httpSession(t, base, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := call[ContextsResult](t, session, toolContexts, map[string]any{}); err != nil {
		t.Fatal(err)
	}
}
