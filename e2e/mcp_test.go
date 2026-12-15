//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	authnv1 "k8s.io/api/authentication/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/client-go/tools/clientcmd/api"

	"github.com/ethan-kane-ops/kubectl-fleet/internal/cmd"
)

const (
	contextDown  = "kind-kf-unreachable"
	mcpAudience  = "kubectl-fleet-mcp"
	leakedMarker = "hunter2"
)

// stdioSession starts `kubectl-fleet mcp` over stdio, as Claude Code does.
func stdioSession(t *testing.T, kubeconfigPath string, args ...string) *mcp.ClientSession {
	t.Helper()
	c := exec.Command(binary, append([]string{"mcp", "--kubeconfig", kubeconfigPath}, args...)...)
	c.Stderr = os.Stderr
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "e2e"}, nil).Connect(context.Background(), &mcp.CommandTransport{Command: c}, nil)
	if err != nil {
		t.Fatalf("connect over stdio: %v", err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

// startHTTPServer runs `kubectl-fleet mcp --http` on a free loopback port,
// reviewing tokens against kf-a, and returns its base URL.
func startHTTPServer(t *testing.T, kubeconfigPath string, args ...string) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	c := exec.Command(binary, append([]string{"mcp", "--kubeconfig", kubeconfigPath, "--http", addr, "--auth-context", contextA}, args...)...)
	c.Stderr = os.Stderr
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = c.Process.Signal(os.Interrupt)
		_ = c.Wait()
	})
	base := "http://" + addr
	if !eventually(15*time.Second, 100*time.Millisecond, func() bool {
		resp, err := http.Get(base + "/healthz")
		if err != nil {
			return false
		}
		_ = resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	}) {
		t.Fatalf("server on %s never became healthy", addr)
	}
	return base
}

type bearerTransport struct{ token string }

func (b bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(r)
}

func httpSession(t *testing.T, base, token string) (*mcp.ClientSession, error) {
	t.Helper()
	tr := &mcp.StreamableClientTransport{Endpoint: base + "/mcp", HTTPClient: &http.Client{Transport: bearerTransport{token}}, MaxRetries: -1}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "e2e"}, nil).Connect(context.Background(), tr, nil)
	if err == nil {
		t.Cleanup(func() { _ = cs.Close() })
	}
	return cs, err
}

// saToken mints a token for a service account on kf-a, with audiences.
func saToken(t *testing.T, ns, name string, audiences ...string) string {
	t.Helper()
	cs, err := clientFor(contextA)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	tr, err := cs.CoreV1().ServiceAccounts(ns).CreateToken(ctx, name,
		&authnv1.TokenRequest{Spec: authnv1.TokenRequestSpec{Audiences: audiences}}, metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("token for %s/%s: %v", ns, name, err)
	}
	return tr.Status.Token
}

// callTool calls a tool and decodes its structured result into T. A tool
// error fails the test unless wantErr is set, in which case its text is
// returned.
func callTool[T any](t *testing.T, cs *mcp.ClientSession, name string, args map[string]any) (T, string) {
	t.Helper()
	var out T
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s %v: %v", name, args, err)
	}
	b, _ := json.Marshal(res.StructuredContent)
	text := ""
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			text += tc.Text
		}
	}
	if strings.Contains(text, leakedMarker) || strings.Contains(string(b), leakedMarker) {
		t.Errorf("%s %v: a redacted value reached the result", name, args)
	}
	if res.IsError {
		return out, text
	}
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatalf("%s: decode %s: %v", name, b, err)
	}
	return out, ""
}

// TestE2E_MCP calls every tool over stdio and over HTTP against kf-a,
// kf-b and a third context that is down.
func TestE2E_MCP(t *testing.T) {
	mixed := mixedKubeconfig(t)
	base := startHTTPServer(t, mixed)
	httpCS, err := httpSession(t, base, saToken(t, "default", "mcp-client", mcpAudience))
	if err != nil {
		t.Fatalf("connect over HTTP: %v", err)
	}
	for name, cs := range map[string]*mcp.ClientSession{"stdio": stdioSession(t, mixed), "http": httpCS} {
		t.Run(name, func(t *testing.T) { exerciseTools(t, cs) })
	}
}

func exerciseTools(t *testing.T, cs *mcp.ClientSession) {
	all := map[string]any{"contexts": []string{"^kind-kf-"}}

	tools, err := cs.ListTools(context.Background(), nil)
	if err != nil || len(tools.Tools) != 7 {
		t.Fatalf("tools/list: %v, %d tools", err, len(tools.Tools))
	}

	ctxs, _ := callTool[cmd.ContextsResult](t, cs, "fleet_contexts", map[string]any{"contexts": all["contexts"], "check": true})
	reach := map[string]bool{}
	for _, it := range ctxs.Items {
		reach[it.Context] = it.Reachable != nil && *it.Reachable
	}
	if !reach[contextA] || !reach[contextB] || reach[contextDown] || len(ctxs.Items) != 3 {
		t.Errorf("fleet_contexts: %+v", ctxs.Items)
	}

	status, _ := callTool[cmd.StatusResult](t, cs, "fleet_status", all)
	if len(status.Items) != 2 || len(status.Errors) != 1 || status.Errors[0].Context != contextDown {
		t.Errorf("fleet_status: one context down must be a partial result: %+v", status)
	}

	// The crashloop cycles; poll until the problems view catches it.
	var problems cmd.ProblemsResult
	found := eventually(crashloopWaitTimeout, 5*time.Second, func() bool {
		problems, _ = callTool[cmd.ProblemsResult](t, cs, "fleet_problems", all)
		for _, it := range problems.Items {
			if it.Context == contextB && it.Kind == "crashLoop" {
				return true
			}
		}
		return false
	})
	if !found {
		t.Errorf("fleet_problems never reported %s crashlooping: %+v\n%s", contextB, problems.Items, describePods(contextB, "payments", "app=crashy"))
	}
	if len(problems.Items) == 0 || problems.Items[0].Kind != "failed" || problems.Items[0].Context != contextDown {
		t.Errorf("fleet_problems: the down context comes first: %+v", problems.Items)
	}

	versions, _ := callTool[cmd.VersionsResult](t, cs, "fleet_versions", all)
	if len(versions.Items) != 2 || versions.Items[0].Versions.ControlPlane == "" || len(versions.Items[0].Versions.Components) == 0 || len(versions.Errors) != 1 {
		t.Errorf("fleet_versions: %+v", versions)
	}

	rep, _ := callTool[cmd.ReportResult](t, cs, "fleet_report", all)
	if rep.Summary.Clusters != 3 || rep.Summary.Reachable != 2 || !rep.NeedsAttention || len(rep.Items) != 2 {
		t.Errorf("fleet_report: summary %+v, %d items", rep.Summary, len(rep.Items))
	}

	deploy, _ := callTool[cmd.GetResult](t, cs, "fleet_get", map[string]any{"contexts": all["contexts"], "kind": "deploy", "name": "api", "namespace": "payments"})
	if deploy.Resource != "deployments.apps" || len(deploy.Items) != 1 || deploy.Items[0].Context != contextA {
		t.Errorf("fleet_get deploy/api: %+v", deploy)
	}
	cm, _ := callTool[cmd.GetResult](t, cs, "fleet_get", map[string]any{"contexts": []string{"^" + contextA + "$"}, "kind": "configmaps", "name": "settings", "namespace": "payments"})
	if len(cm.Items) != 1 || !strings.Contains(strings.Join(cm.Items[0].Redacted, ","), "data") {
		t.Errorf("fleet_get configmap: %+v", cm)
	}
	cron, _ := callTool[cmd.GetResult](t, cs, "fleet_get", map[string]any{"contexts": []string{"^" + contextA + "$"}, "kind": "cronjobs", "namespace": "payments"})
	if len(cron.Items) != 1 || !strings.Contains(strings.Join(cron.Items[0].Redacted, ","), "env values") {
		t.Errorf("fleet_get cronjob: %+v", cron)
	}
	if _, msg := callTool[cmd.GetResult](t, cs, "fleet_get", map[string]any{"kind": "secrets", "namespace": "payments"}); !strings.Contains(msg, "never served") {
		t.Errorf("fleet_get secrets: %q, want a refusal", msg)
	}
}

// TestE2E_MCPPaging walks a pod list larger than a small cap, over stdio.
func TestE2E_MCPPaging(t *testing.T) {
	const maxBytes = 4096
	cs := stdioSession(t, kubeconfig, "--max-bytes", fmt.Sprint(maxBytes))
	args := map[string]any{"kind": "pods", "allNamespaces": true}
	seen, pages, total := map[string]bool{}, 0, -1
	for {
		res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "fleet_get", Arguments: args})
		if err != nil || res.IsError {
			t.Fatalf("page %d: %v", pages, err)
		}
		b, _ := json.Marshal(res.StructuredContent)
		var page cmd.GetResult
		if err := json.Unmarshal(b, &page); err != nil {
			t.Fatal(err)
		}
		if len(b) > maxBytes && len(page.Items) > 1 {
			t.Errorf("page %d: %d bytes over the %d cap", pages, len(b), maxBytes)
		}
		if total < 0 {
			total = page.Total
		}
		for _, it := range page.Items {
			meta := it.Object["metadata"].(map[string]any)
			seen[it.Context+"/"+meta["namespace"].(string)+"/"+meta["name"].(string)] = true
		}
		pages++
		if !page.Truncated {
			break
		}
		if pages > 200 {
			t.Fatal("paging does not end")
		}
		args["cursor"] = page.NextCursor
	}
	if pages < 2 || total < 10 {
		t.Fatalf("%d pods over %d pages; the cap should force several", total, pages)
	}
	// Pods can come and go between pages; most must be seen once.
	if len(seen) < total-2 {
		t.Errorf("saw %d of %d pods", len(seen), total)
	}
}

// TestE2E_MCPHTTPAuth: the HTTP transport refuses missing tokens, tokens
// without its audience and users outside --allow-user.
func TestE2E_MCPHTTPAuth(t *testing.T) {
	base := startHTTPServer(t, kubeconfig, "--allow-user", "system:serviceaccount:default:mcp-client")
	for name, tc := range map[string]struct {
		token string
		want  int
	}{
		"no token":    {"", http.StatusUnauthorized},
		"garbage":     {"not-a-token", http.StatusUnauthorized},
		"no audience": {saToken(t, "default", "mcp-client"), http.StatusUnauthorized},
		"other user":  {saToken(t, "kube-system", "kubectl-fleet-reader", mcpAudience), http.StatusForbidden},
		"allowed":     {saToken(t, "default", "mcp-client", mcpAudience), http.StatusOK},
	} {
		req, _ := http.NewRequest(http.MethodPost, base+"/mcp", bytes.NewBufferString(
			`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"e2e","version":"0"}}}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		if tc.token != "" {
			req.Header.Set("Authorization", "Bearer "+tc.token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != tc.want {
			t.Errorf("%s: status %d, want %d", name, resp.StatusCode, tc.want)
		}
	}
}

// TestE2E_MCPWithReaderRole runs the tools as the shipped kubectl-fleet-reader
// ClusterRole (deploy/fleet-reader) instead of cluster-admin, proving it
// grants everything the tools read.
func TestE2E_MCPWithReaderRole(t *testing.T) {
	cfg, err := clientcmd.LoadFromFile(kubeconfig)
	if err != nil {
		t.Fatal(err)
	}
	cluster := cfg.Contexts[contextA].Cluster
	reader := api.NewConfig()
	reader.Clusters[cluster] = cfg.Clusters[cluster]
	reader.AuthInfos["reader"] = &api.AuthInfo{Token: saToken(t, "kube-system", "kubectl-fleet-reader")}
	reader.Contexts["reader"] = &api.Context{Cluster: cluster, AuthInfo: "reader"}
	path := filepath.Join(t.TempDir(), "kubeconfig")
	if err := clientcmd.WriteToFile(*reader, path); err != nil {
		t.Fatal(err)
	}
	cs := stdioSession(t, path)

	rep, _ := callTool[cmd.ReportResult](t, cs, "fleet_report", nil)
	if rep.Summary.Reachable != 1 || len(rep.Errors) != 0 {
		t.Fatalf("fleet_report as reader: %+v errors %+v", rep.Summary, rep.Errors)
	}
	for _, it := range rep.Items[0].Attention {
		if it.Kind == "uninspected" || it.Kind == "partial" {
			t.Errorf("the reader role is missing a grant: %+v", it)
		}
	}
	versions, _ := callTool[cmd.VersionsResult](t, cs, "fleet_versions", nil)
	if len(versions.Warnings) != 0 || len(versions.Errors) != 0 {
		t.Errorf("fleet_versions as reader: warnings %v errors %+v", versions.Warnings, versions.Errors)
	}
	logs := waitForLogs(t, cs, map[string]any{"pod": "chatty", "namespace": "payments"}, 2)
	if len(logs.Errors) != 0 || len(logs.Items) != 2 {
		t.Errorf("fleet_logs as reader: %+v", logs)
	}
	for _, kind := range []string{"pods", "deployments", "configmaps", "cronjobs", "events", "nodes", "ingresses"} {
		got, msg := callTool[cmd.GetResult](t, cs, "fleet_get", map[string]any{"kind": kind, "allNamespaces": true, "limit": 5})
		if msg != "" || len(got.Errors) != 0 {
			t.Errorf("fleet_get %s as reader: %q %+v", kind, msg, got.Errors)
		}
	}
}
