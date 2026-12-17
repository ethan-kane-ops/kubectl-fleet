package cmd

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spf13/cobra"
	authnv1 "k8s.io/api/authentication/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/cli-runtime/pkg/genericclioptions"
	"k8s.io/client-go/kubernetes"
	authnclient "k8s.io/client-go/kubernetes/typed/authentication/v1"
	"k8s.io/client-go/rest"

	"github.com/ethan-kane-ops/kubectl-fleet/internal/k8s"
	"github.com/ethan-kane-ops/kubectl-fleet/internal/kubeconfig"
)

// Auth modes for the HTTP transport.
const (
	authTokenReview = "tokenreview"
	authNone        = "none"
)

// defaultAudience is the token audience the HTTP transport accepts by
// default, so a pod's ordinary service account token (audience: the API
// server) is not enough on its own.
const defaultAudience = "kubectl-fleet-mcp"

// tokenReviewPath is the one non-GET request the server ever sends, and
// only to the cluster it authenticates against.
const tokenReviewPath = "/apis/authentication.k8s.io/v1/tokenreviews"

type mcpOptions struct {
	contexts       []string
	exclude        string
	parallelism    int
	clusterTimeout time.Duration
	maxBytes       int
	allowKinds     []string

	httpAddr    string
	auth        string
	audiences   []string
	allowUsers  []string
	authContext string
}

func newMCPCmd(kubeFlags *genericclioptions.ConfigFlags) *cobra.Command {
	var o mcpOptions
	c := &cobra.Command{
		Use:     "mcp",
		Short:   "Serve read-only fleet tools to AI agents over the Model Context Protocol",
		Long:    mcpLong,
		Example: mcpExample,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := o.validate(); err != nil {
				return err
			}
			f, err := o.server(kubeFlags)
			if err != nil {
				return err
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			if o.httpAddr == "" {
				guardFleet(kubeFlags, o.clusterTimeout)
				return newFleetMCPServer(f).Run(ctx, &mcp.StdioTransport{})
			}
			// The authenticator's client is built before the fleet guard is
			// installed: it is the one client allowed a POST (TokenReview).
			authn, err := o.authenticator(kubeFlags, cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			guardFleet(kubeFlags, o.clusterTimeout)
			return serveMCPHTTP(ctx, o.httpAddr, newFleetMCPServer(f), newFleetHealth(f, cmd.ErrOrStderr()), authn, o.auth, cmd.ErrOrStderr())
		},
	}
	fl := c.Flags()
	fl.StringArrayVar(&o.contexts, "contexts", nil, "regex of the contexts the server exposes; repeatable, any may match (default: all)")
	fl.StringVar(&o.exclude, "exclude", "", "regex of context names the server never exposes")
	fl.IntVar(&o.parallelism, "parallelism", 16, "max contexts queried at once by one tool call (0=unbounded)")
	fl.DurationVar(&o.clusterTimeout, "cluster-timeout", 20*time.Second, "longest one cluster may take within a tool call; a slower cluster is reported as failed")
	fl.IntVar(&o.maxBytes, "max-bytes", 32*1024, "cap on one tool result's JSON, except errors and warnings; longer results are paged with a cursor")
	fl.StringArrayVar(&o.allowKinds, "allow-kind", nil, "also serve this kind through fleet_get, as resource.group (applications.argoproj.io); repeatable. Secrets are always refused")
	fl.StringVar(&o.httpAddr, "http", "", "serve streamable HTTP on this address (:8080, 127.0.0.1:8080) instead of stdio")
	fl.StringVar(&o.auth, "auth", authTokenReview, "HTTP auth: tokenreview (bearer token checked by a Kubernetes TokenReview) or none (loopback addresses only)")
	fl.StringArrayVar(&o.audiences, "audience", []string{defaultAudience}, "audience a bearer token must carry; repeatable, any may match; set to \"\" to accept the API server's own audience")
	fl.StringArrayVar(&o.allowUsers, "allow-user", nil, "only this authenticated user may call the server (system:serviceaccount:NS:NAME); repeatable (default: any user the token review accepts)")
	fl.StringVar(&o.authContext, "auth-context", "", "kubeconfig context whose API server reviews tokens (default: the in-cluster service account)")
	return c
}

func (o *mcpOptions) validate() error {
	switch {
	case o.parallelism < 0:
		return errors.New("--parallelism must be 0 or more")
	case o.clusterTimeout <= 0:
		return errors.New("--cluster-timeout must be more than 0")
	case o.maxBytes < 1024:
		return errors.New("--max-bytes must be at least 1024")
	}
	if o.httpAddr == "" {
		if o.auth != authTokenReview || o.authContext != "" || len(o.allowUsers) > 0 {
			return errors.New("--auth, --auth-context and --allow-user apply only with --http")
		}
		return nil
	}
	host, _, err := net.SplitHostPort(o.httpAddr)
	if err != nil {
		return fmt.Errorf("--http %q: %w", o.httpAddr, err)
	}
	switch o.auth {
	case authTokenReview:
	case authNone:
		if !loopbackHost(host) {
			return fmt.Errorf("--auth=none needs a loopback address (127.0.0.1:PORT, [::1]:PORT, localhost:PORT), not %q: anyone who can reach the port could read the fleet", o.httpAddr)
		}
	default:
		return fmt.Errorf("--auth must be %s or %s", authTokenReview, authNone)
	}
	return nil
}

func loopbackHost(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (o *mcpOptions) server(kubeFlags *genericclioptions.ConfigFlags) (*fleetMCP, error) {
	scope := fleetOptions{contexts: o.contexts}
	include, err := scope.include()
	if err != nil {
		return nil, err
	}
	allow, err := parseAllowKinds(o.allowKinds)
	if err != nil {
		return nil, err
	}
	return &fleetMCP{
		kubeFlags: kubeFlags, include: include, exclude: o.exclude,
		parallelism: o.parallelism, clusterTimeout: o.clusterTimeout, maxBytes: o.maxBytes,
		allowKinds: allow, now: time.Now,
	}, nil
}

// guardFleet makes every client built for a fleet context read-only
// (k8s.ReadOnly) and bounds each request by the cluster timeout. Every
// fleet client is built through kubeconfig.ForContext, which applies
// WrapConfigFn, so this is the single place the guarantee is made.
func guardFleet(kubeFlags *genericclioptions.ConfigFlags, clusterTimeout time.Duration) {
	prev := kubeFlags.WrapConfigFn
	kubeFlags.WrapConfigFn = func(rc *rest.Config) *rest.Config {
		if prev != nil {
			rc = prev(rc)
		}
		if rc.Timeout == 0 || rc.Timeout > clusterTimeout {
			rc.Timeout = clusterTimeout
		}
		return k8s.ReadOnly(rc)
	}
}

// authenticator returns the HTTP middleware for o.auth.
func (o *mcpOptions) authenticator(kubeFlags *genericclioptions.ConfigFlags, log io.Writer) (func(http.Handler) http.Handler, error) {
	if o.auth == authNone {
		return func(h http.Handler) http.Handler { return h }, nil
	}
	var (
		rc  *rest.Config
		err error
	)
	if o.authContext != "" {
		cfg, lerr := kubeconfig.Load(kubeFlags)
		if lerr != nil {
			return nil, lerr
		}
		if _, ok := cfg.Contexts[o.authContext]; !ok {
			return nil, fmt.Errorf("--auth-context %q not found in kubeconfig", o.authContext)
		}
		rc, err = kubeconfig.ForContext(kubeFlags, cfg, o.authContext).ToRESTConfig()
	} else {
		rc, err = rest.InClusterConfig()
		if err != nil {
			err = fmt.Errorf("token review needs an in-cluster service account or --auth-context: %w", err)
		}
	}
	if err != nil {
		return nil, err
	}
	rc.Timeout = 10 * time.Second
	cs, err := kubernetes.NewForConfig(k8s.ReadOnly(rc, k8s.Allow{Method: http.MethodPost, Path: tokenReviewPath}))
	if err != nil {
		return nil, fmt.Errorf("token review client: %w", err)
	}
	a := newTokenReviewAuth(cs.AuthenticationV1().TokenReviews(), o.audiences, o.allowUsers, log)
	return a.middleware, nil
}

// tokenReviewAuth authenticates bearer tokens with a Kubernetes
// TokenReview. Verdicts are cached briefly by token hash so a busy agent
// does not cost one review per request.
type tokenReviewAuth struct {
	reviews    authnclient.TokenReviewInterface
	audiences  []string
	allowUsers []string
	log        io.Writer
	ttl        time.Duration
	now        func() time.Time

	mu    sync.Mutex
	cache map[[sha256.Size]byte]verdict
}

type verdict struct {
	user    string
	status  int // 0 when allowed, else the HTTP status to answer
	expires time.Time
}

// maxCachedVerdicts bounds the cache; when full it is emptied, so a flood
// of junk tokens cannot grow it.
const maxCachedVerdicts = 4096

func newTokenReviewAuth(reviews authnclient.TokenReviewInterface, audiences, allowUsers []string, log io.Writer) *tokenReviewAuth {
	var auds []string
	for _, a := range audiences {
		if a != "" {
			auds = append(auds, a)
		}
	}
	return &tokenReviewAuth{reviews: reviews, audiences: auds, allowUsers: allowUsers, log: log,
		ttl: 30 * time.Second, now: time.Now, cache: map[[sha256.Size]byte]verdict{}}
}

func (a *tokenReviewAuth) middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, ok := bearerToken(r)
		if !ok {
			w.Header().Set("WWW-Authenticate", `Bearer realm="kubectl-fleet"`)
			http.Error(w, "missing bearer token", http.StatusUnauthorized)
			return
		}
		v := a.review(r.Context(), token)
		switch v.status {
		case 0:
			next.ServeHTTP(w, r)
		case http.StatusUnauthorized:
			w.Header().Set("WWW-Authenticate", `Bearer realm="kubectl-fleet", error="invalid_token"`)
			http.Error(w, "invalid token", v.status)
		case http.StatusForbidden:
			_, _ = fmt.Fprintf(a.log, "mcp: denied user %q: not in --allow-user\n", v.user)
			http.Error(w, "user is not allowed", v.status)
		default:
			http.Error(w, "token review unavailable", v.status)
		}
	})
}

func bearerToken(r *http.Request) (string, bool) {
	scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	token = strings.TrimSpace(token)
	if !ok || !strings.EqualFold(scheme, "bearer") || token == "" || len(token) > 16*1024 {
		return "", false
	}
	return token, true
}

func (a *tokenReviewAuth) review(ctx context.Context, token string) verdict {
	key := sha256.Sum256([]byte(token))
	now := a.now()
	a.mu.Lock()
	v, hit := a.cache[key]
	a.mu.Unlock()
	if hit && now.Before(v.expires) {
		return v
	}

	tr, err := a.reviews.Create(ctx, &authnv1.TokenReview{Spec: authnv1.TokenReviewSpec{Token: token, Audiences: a.audiences}}, metav1.CreateOptions{})
	if err != nil {
		// Not cached: the next request retries.
		_, _ = fmt.Fprintf(a.log, "mcp: token review failed: %v\n", err)
		return verdict{status: http.StatusServiceUnavailable}
	}
	v = verdict{user: tr.Status.User.Username, expires: now.Add(a.ttl)}
	switch {
	case !tr.Status.Authenticated:
		v.status = http.StatusUnauthorized
	case len(a.audiences) > 0 && !intersects(tr.Status.Audiences, a.audiences):
		v.status = http.StatusUnauthorized
	case len(a.allowUsers) > 0 && !slices.Contains(a.allowUsers, v.user):
		v.status = http.StatusForbidden
	}
	a.mu.Lock()
	if len(a.cache) >= maxCachedVerdicts {
		clear(a.cache)
	}
	a.cache[key] = v
	a.mu.Unlock()
	return v
}

func intersects(a, b []string) bool {
	for _, x := range a {
		if slices.Contains(b, x) {
			return true
		}
	}
	return false
}

// serveMCPHTTP serves the MCP streamable HTTP transport at /mcp, behind
// authn, and unauthenticated /healthz (liveness: the process is up) and
// /readyz (readiness: some fleet context is usable), until ctx ends.
func serveMCPHTTP(ctx context.Context, addr string, srv *mcp.Server, health *fleetHealth, authn func(http.Handler) http.Handler, authMode string, log io.Writer) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", addr, err)
	}
	return serveMCPListener(ctx, ln, srv, health, authn, authMode, log)
}

func serveMCPListener(ctx context.Context, ln net.Listener, srv *mcp.Server, health *fleetHealth, authn func(http.Handler) http.Handler, authMode string, log io.Writer) error {
	// Stateless: every request stands alone, so any replica can answer and
	// no session state grows with clients. The tools need nothing more.
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, &mcp.StreamableHTTPOptions{
		Stateless:           true,
		JSONResponse:        true,
		MaxRequestBodyBytes: 1 << 20,
	})
	mux := http.NewServeMux()
	mux.Handle("/mcp", authn(handler))
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok\n") })
	mux.HandleFunc("/readyz", health.serveReadyz)
	go health.run(ctx)
	hs := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute}

	_, _ = fmt.Fprintf(log, "kubectl fleet mcp: serving streamable HTTP on http://%s/mcp (auth: %s)\n", ln.Addr(), authMode)
	done := make(chan error, 1)
	go func() { done <- hs.Serve(ln) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := hs.Shutdown(shutdown)
	if serveErr := <-done; !errors.Is(serveErr, http.ErrServerClosed) && err == nil {
		err = serveErr
	}
	return err
}
