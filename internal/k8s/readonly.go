package k8s

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"k8s.io/client-go/rest"
)

// ErrNotReadOnly is returned, without a request being sent, for any call a
// read-only client refuses.
var ErrNotReadOnly = errors.New("blocked by read-only guard")

// Allow names one non-GET request a guarded client may still send: an exact
// method and URL path.
type Allow struct {
	Method string
	Path   string
}

// streamingSubresources run commands in, or tunnel traffic to, a pod, node
// or service. kubectl reaches some of them with a GET (WebSocket exec and
// the proxy subresources), so the method alone does not make them safe.
var streamingSubresources = map[string]bool{"exec": true, "attach": true, "portforward": true, "proxy": true}

// ReadOnly wraps cfg's transport so that only plain GET requests (get, list
// and watch) leave the process: any other method, a connection upgrade, and
// the exec, attach, portforward and proxy subresources fail with
// ErrNotReadOnly before anything is sent. allow lists the exceptions, such
// as the one TokenReview create an authenticating server needs. cfg is
// changed in place and returned.
func ReadOnly(cfg *rest.Config, allow ...Allow) *rest.Config {
	cfg.Wrap(func(rt http.RoundTripper) http.RoundTripper {
		return &readOnly{next: rt, allow: allow}
	})
	return cfg
}

type readOnly struct {
	next  http.RoundTripper
	allow []Allow
}

func (g *readOnly) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := g.check(req); err != nil {
		// A RoundTripper must close the body it was given, even on error.
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, err
	}
	return g.next.RoundTrip(req)
}

// CancelRequest passes cancellation to the wrapped transport, as
// client-go expects of a wrapping RoundTripper.
func (g *readOnly) CancelRequest(req *http.Request) {
	if c, ok := g.next.(interface{ CancelRequest(*http.Request) }); ok {
		c.CancelRequest(req)
	}
}

// WrappedRoundTripper exposes the wrapped transport to client-go's
// transport inspection.
func (g *readOnly) WrappedRoundTripper() http.RoundTripper { return g.next }

func (g *readOnly) check(req *http.Request) error {
	for _, a := range g.allow {
		if req.Method == a.Method && req.URL.Path == a.Path {
			return nil
		}
	}
	if req.Method != http.MethodGet {
		return fmt.Errorf("%s %s: %w", req.Method, req.URL.Path, ErrNotReadOnly)
	}
	if req.Header.Get("Upgrade") != "" || strings.EqualFold(req.Header.Get("Connection"), "upgrade") {
		return fmt.Errorf("upgrade %s: %w", req.URL.Path, ErrNotReadOnly)
	}
	sub := subresource(req.URL.Path)
	if streamingSubresources[sub] {
		return fmt.Errorf("%s subresource %s: %w", sub, req.URL.Path, ErrNotReadOnly)
	}
	// A followed log never ends on its own; every read must be bounded.
	if sub == "log" && req.URL.Query().Get("follow") != "" && req.URL.Query().Get("follow") != "false" {
		return fmt.Errorf("follow on %s: %w", req.URL.Path, ErrNotReadOnly)
	}
	return nil
}

// subresource returns the subresource of an API path, or for the legacy
// /api/v1/proxy/... form, "proxy". It is "" for anything else, so a
// namespace or object that happens to be named "exec" is not mistaken for
// one.
func subresource(path string) string {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	var rest []string
	switch {
	case len(parts) >= 2 && parts[0] == "api":
		rest = parts[2:]
	case len(parts) >= 3 && parts[0] == "apis":
		rest = parts[3:]
	default:
		return ""
	}
	if len(rest) > 0 && rest[0] == "proxy" {
		return "proxy"
	}
	if len(rest) >= 3 && rest[0] == "namespaces" {
		rest = rest[2:]
	}
	if len(rest) >= 3 {
		return rest[2]
	}
	return ""
}
