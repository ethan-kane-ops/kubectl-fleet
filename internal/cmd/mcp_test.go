package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/ethan-kane-ops/kubectl-fleet/internal/k8s"
	"github.com/ethan-kane-ops/kubectl-fleet/internal/kubeconfig"
	"github.com/ethan-kane-ops/kubectl-fleet/internal/report"
)

// testMCP returns a fleetMCP over the kubeconfig at path, guarded as the
// real command guards it.
func testMCP(t testing.TB, path string) *fleetMCP {
	t.Helper()
	flags := newFlags(path)
	guardFleet(flags, 5*time.Second)
	allow, err := parseAllowKinds(nil)
	if err != nil {
		t.Fatal(err)
	}
	return &fleetMCP{kubeFlags: flags, parallelism: 4, clusterTimeout: 5 * time.Second, maxBytes: 32 * 1024,
		allowKinds: allow, now: time.Now}
}

// connect starts f's MCP server on an in-memory transport and returns a
// connected client session; both close when the test ends.
func connect(t *testing.T, f *fleetMCP) *mcp.ClientSession {
	t.Helper()
	ctx := context.Background()
	st, ct := mcp.NewInMemoryTransports()
	ss, err := newFleetMCPServer(f).Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cs.Close()
		_ = ss.Wait()
	})
	return cs
}

// call invokes a tool and decodes its structured result into T. A tool
// error is returned as err, with the result's text.
func call[T any](t *testing.T, cs *mcp.ClientSession, name string, args any) (T, error) {
	t.Helper()
	var out T
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: protocol error: %v", name, err)
	}
	if res.IsError {
		return out, errors.New(textOf(res))
	}
	b, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatalf("%s: decode %s: %v", name, b, err)
	}
	return out, nil
}

func textOf(res *mcp.CallToolResult) string {
	var parts []string
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			parts = append(parts, tc.Text)
		}
	}
	return strings.Join(parts, "\n")
}

// mcpFleet is two fake clusters, "up" (one crashlooping pod, a NotReady
// node, kubelet 1.31) and "up2" (healthy, kubelet 1.30), and "down", a
// context nothing listens behind.
func mcpFleet(t *testing.T) (path string, up, up2 *fakeCluster) {
	t.Helper()
	up = &fakeCluster{
		pods: []fakePod{{"default", "web"}, {"payments", "crashy"}}, podStatus: map[string]string{"crashy": "CrashLoopBackOff"},
		nodes: 2, notReadyNodes: 1, systemDeployments: map[string]string{"coredns": "registry.k8s.io/coredns/coredns:v1.11.3"},
	}
	up2 = &fakeCluster{pods: []fakePod{{"default", "web"}}, nodes: 1, gitVersion: "v1.30.4", kubelet: "v1.30.4",
		systemDeployments: map[string]string{"coredns": "registry.k8s.io/coredns/coredns:v1.11.1"}}
	path = writeFakeKubeconfig(t,
		fakeContext{name: "down", server: "http://127.0.0.1:1"},
		fakeContext{name: "up", server: up.start(t)},
		fakeContext{name: "up2", server: up2.start(t)},
	)
	return path, up, up2
}

func TestMCPListsReadOnlyTools(t *testing.T) {
	cs := connect(t, testMCP(t, tmpKubeconfig(t)))
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{toolContexts: true, toolStatus: true, toolProblems: true, toolVersions: true, toolReport: true, toolGet: true, toolLogs: true}
	for _, tool := range res.Tools {
		if !want[tool.Name] {
			t.Errorf("unexpected tool %q", tool.Name)
		}
		delete(want, tool.Name)
		a := tool.Annotations
		if a == nil || !a.ReadOnlyHint || a.DestructiveHint == nil || *a.DestructiveHint {
			t.Errorf("%s: annotations %+v, want read-only and not destructive", tool.Name, a)
		}
		if tool.InputSchema == nil || tool.OutputSchema == nil {
			t.Errorf("%s: missing input or output schema", tool.Name)
		}
	}
	if len(want) > 0 {
		t.Errorf("missing tools: %v", want)
	}
}

func TestMCPContexts(t *testing.T) {
	path, _, _ := mcpFleet(t)
	cs := connect(t, testMCP(t, path))

	plain, err := call[ContextsResult](t, cs, toolContexts, map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	if plain.Total != 3 || plain.Items[0].Reachable != nil {
		t.Fatalf("without check: %+v", plain)
	}

	got, err := call[ContextsResult](t, cs, toolContexts, map[string]any{"check": true, "exclude": "^up2$"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Items) != 2 {
		t.Fatalf("items = %+v, want down and up", got.Items)
	}
	down, up := got.Items[0], got.Items[1]
	if down.Context != "down" || *down.Reachable || down.Cause != "connection refused" || down.Error == "" {
		t.Errorf("down = %+v", down)
	}
	if up.Context != "up" || !*up.Reachable || up.Version != "v1.31.0" || up.LatencyMS == nil {
		t.Errorf("up = %+v", up)
	}
	if len(got.Errors) != 0 {
		t.Errorf("a probe failure is item data, not an error: %+v", got.Errors)
	}
}

// TestMCPStatusIsPartialWhenAClusterIsDown: one context down yields its
// error beside the others' data, not a failed call.
func TestMCPStatusIsPartialWhenAClusterIsDown(t *testing.T) {
	path, _, _ := mcpFleet(t)
	cs := connect(t, testMCP(t, path))
	got, err := call[StatusResult](t, cs, toolStatus, map[string]any{})
	if err != nil {
		t.Fatalf("one down context must not fail the call: %v", err)
	}
	if len(got.Items) != 2 || got.Items[0].Context != "up" || got.Items[1].Context != "up2" {
		t.Fatalf("items = %+v", got.Items)
	}
	s := got.Items[0].Status
	if s.ServerVersion != "v1.31.0" || s.NodesReady != 1 || s.NodesTotal != 2 || s.PodsCrashLoop != 1 {
		t.Errorf("up status = %+v", s)
	}
	if len(got.Errors) != 1 || got.Errors[0].Context != "down" || got.Errors[0].Cause != "connection refused" {
		t.Errorf("errors = %+v", got.Errors)
	}

	only, err := call[StatusResult](t, cs, toolStatus, map[string]any{"problemsOnly": true, "since": "1h"})
	if err != nil {
		t.Fatal(err)
	}
	if len(only.Items) != 1 || only.Items[0].Context != "up" {
		t.Errorf("problemsOnly items = %+v, want only up", only.Items)
	}
}

func TestMCPProblems(t *testing.T) {
	path, _, _ := mcpFleet(t)
	cs := connect(t, testMCP(t, path))
	got, err := call[ProblemsResult](t, cs, toolProblems, map[string]any{"expectVersion": "1.31"})
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]report.Kind{}
	var order []report.Kind
	for _, it := range got.Items {
		kinds[it.Context+"/"+string(it.Kind)] = it.Kind
		order = append(order, it.Kind)
	}
	for _, want := range []string{"down/failed", "up/nodesNotReady", "up/crashLoop", "up2/version"} {
		if _, ok := kinds[want]; !ok {
			t.Errorf("missing %s in %+v", want, got.Items)
		}
	}
	if order[0] != report.KindFailed {
		t.Errorf("most severe first: %v", order)
	}
	if len(got.Errors) != 1 {
		t.Errorf("errors = %+v", got.Errors)
	}
	if _, err := call[ProblemsResult](t, cs, toolProblems, map[string]any{"pendingFor": "soon"}); err == nil || !strings.Contains(err.Error(), "pendingFor") {
		t.Errorf("bad pendingFor: err = %v", err)
	}
}

// TestMCPProblemsAgreeWithStatus: a cluster fleet_status keeps under
// problemsOnly appears in fleet_problems, and a healthy one in neither.
// Failed pods are listed in both, but informational: the report does not
// need attention for them alone.
func TestMCPProblemsAgreeWithStatus(t *testing.T) {
	failed := &fakeCluster{pods: []fakePod{{"default", "web"}, {"default", "dnsprobe"}}, nodes: 1, failedPods: map[string]bool{"dnsprobe": true}}
	ok := &fakeCluster{pods: []fakePod{{"default", "web"}}, nodes: 1}
	path := writeFakeKubeconfig(t,
		fakeContext{name: "failed", server: failed.start(t)},
		fakeContext{name: "ok", server: ok.start(t)},
	)
	cs := connect(t, testMCP(t, path))

	status, err := call[StatusResult](t, cs, toolStatus, map[string]any{"problemsOnly": true})
	if err != nil {
		t.Fatal(err)
	}
	if len(status.Items) != 1 || status.Items[0].Context != "failed" || status.Items[0].Status.PodsFailed != 1 {
		t.Fatalf("problemsOnly items = %+v, want only failed", status.Items)
	}
	problems, err := call[ProblemsResult](t, cs, toolProblems, map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	if len(problems.Items) != 1 || problems.Items[0].Context != "failed" || problems.Items[0].Kind != report.KindPodsFailed || problems.Items[0].Count != 1 {
		t.Fatalf("problems = %+v, want one podsFailed item on failed", problems.Items)
	}
	rep, err := call[ReportResult](t, cs, toolReport, map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	if rep.NeedsAttention || rep.Summary.PodsFailed != 1 {
		t.Errorf("report needsAttention=%v summary=%+v", rep.NeedsAttention, rep.Summary)
	}
}

func TestMCPReport(t *testing.T) {
	path, _, _ := mcpFleet(t)
	cs := connect(t, testMCP(t, path))
	got, err := call[ReportResult](t, cs, toolReport, map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	if got.Summary.Clusters != 3 || got.Summary.Reachable != 2 || !got.NeedsAttention || got.GeneratedAt.IsZero() {
		t.Errorf("header = %+v needsAttention=%v", got.Summary, got.NeedsAttention)
	}
	if len(got.Items) != 2 || got.Items[0].Context != "up" || len(got.Items[0].Attention) == 0 || len(got.Items[1].Attention) != 0 {
		t.Errorf("items = %+v", got.Items)
	}
	if len(got.Errors) != 1 || got.Errors[0].Context != "down" {
		t.Errorf("errors = %+v", got.Errors)
	}
}

func TestMCPVersions(t *testing.T) {
	path, _, _ := mcpFleet(t)
	cs := connect(t, testMCP(t, path))
	got, err := call[VersionsResult](t, cs, toolVersions, map[string]any{"contexts": []string{"^up"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Items) != 2 || got.Items[0].Versions.ControlPlane != "v1.31.0" || got.Items[1].Versions.ControlPlane != "v1.30.4" {
		t.Fatalf("items = %+v", got.Items)
	}
	skewed := map[string]bool{}
	for _, r := range got.Skew {
		skewed[r.Component] = true
	}
	for _, c := range []string{"kube-apiserver", "kubelet", "coredns"} {
		if !skewed[c] {
			t.Errorf("skew missing %s: %+v", c, got.Skew)
		}
	}
	if skewed["arch"] {
		t.Errorf("arch is the same everywhere, not skew: %+v", got.Skew)
	}
	if len(got.Errors) != 0 {
		t.Errorf("errors = %+v", got.Errors)
	}
}

func configMap(ns, name string, data map[string]any) map[string]any {
	return map[string]any{"apiVersion": "v1", "kind": "ConfigMap",
		"metadata": map[string]any{"name": name, "namespace": ns,
			"annotations":   map[string]any{lastApplied: `{"data":{"password":"hunter2"}}`, "team": "payments"},
			"managedFields": []any{map[string]any{"manager": "kubectl"}}},
		"data": data}
}

func getFleet(t *testing.T, n int) (*fakeCluster, string) {
	t.Helper()
	fc := &fakeCluster{nodes: 1, widgetGroup: "example.io", core: map[string][]map[string]any{
		"secrets": {{"apiVersion": "v1", "kind": "Secret", "metadata": map[string]any{"name": "db", "namespace": "default"}, "data": map[string]any{"password": "aHVudGVyMg=="}}},
	}}
	for i := range n {
		fc.core["configmaps"] = append(fc.core["configmaps"], configMap("default", fmt.Sprintf("cm-%02d", i), map[string]any{"password": "hunter2"}))
	}
	return fc, writeFakeKubeconfig(t,
		fakeContext{name: "a", server: fc.start(t), namespace: "default"},
		fakeContext{name: "down", server: "http://127.0.0.1:1"},
	)
}

func TestMCPGetRedactsAndRefuses(t *testing.T) {
	fc, path := getFleet(t, 2)
	cs := connect(t, testMCP(t, path))

	// A kind a cluster does not serve is that cluster's error, not the
	// call's: other clusters may serve it.
	got, err := call[GetResult](t, cs, toolGet, map[string]any{"kind": "cm"})
	if err != nil || len(got.Items) != 0 || len(got.Errors) != 2 || got.Errors[0].Cause != "kind not found" {
		t.Fatalf("unknown kind: %+v, %v", got, err)
	}

	got, err = call[GetResult](t, cs, toolGet, map[string]any{"kind": "configmaps"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Resource != "configmaps" || len(got.Items) != 2 || len(got.Errors) != 1 {
		t.Fatalf("got %+v", got)
	}
	for _, it := range got.Items {
		b, _ := json.Marshal(it.Object)
		for _, leak := range []string{"hunter2", "managedFields", lastApplied} {
			if strings.Contains(string(b), leak) {
				t.Errorf("item leaks %q: %s", leak, b)
			}
		}
		if !strings.Contains(string(b), `"team":"payments"`) {
			t.Errorf("other annotations must survive: %s", b)
		}
		if strings.Join(it.Redacted, ",") != "metadata.annotations."+lastApplied+",data" {
			t.Errorf("redacted = %v", it.Redacted)
		}
	}

	one, err := call[GetResult](t, cs, toolGet, map[string]any{"kind": "configmaps", "name": "cm-01", "contexts": []string{"^a$"}})
	if err != nil || len(one.Items) != 1 {
		t.Fatalf("by name: %+v, %v", one, err)
	}
	missing, err := call[GetResult](t, cs, toolGet, map[string]any{"kind": "configmaps", "name": "nope", "contexts": []string{"^a$"}})
	if err != nil || len(missing.Items) != 0 || len(missing.Errors) != 0 {
		t.Fatalf("absent object is not an error: %+v, %v", missing, err)
	}

	for _, kind := range []string{"secrets", "secret", "Secrets"} {
		if _, err := call[GetResult](t, cs, toolGet, map[string]any{"kind": kind}); err == nil || !strings.Contains(err.Error(), "never served") {
			t.Errorf("kind %s: err = %v, want refusal", kind, err)
		}
	}
	if _, err := call[GetResult](t, cs, toolGet, map[string]any{"kind": "widgets"}); err == nil || !strings.Contains(err.Error(), "allowlist") || !strings.Contains(err.Error(), "deployments.apps") {
		t.Errorf("widgets: err = %v, want allowlist refusal naming the allowed kinds", err)
	}
	for _, p := range fc.paths() {
		if strings.Contains(p, "/secrets") || strings.Contains(p, "/widgets") {
			t.Errorf("refused kind was read anyway: %s", p)
		}
	}
}

func TestMCPGetWithAllowedCustomKind(t *testing.T) {
	_, path := getFleet(t, 0)
	f := testMCP(t, path)
	var err error
	if f.allowKinds, err = parseAllowKinds([]string{"widgets.example.io"}); err != nil {
		t.Fatal(err)
	}
	got, err := call[GetResult](t, connect(t, f), toolGet, map[string]any{"kind": "widgets", "contexts": []string{"^a$"}})
	if err != nil || got.Resource != "widgets.example.io" {
		t.Fatalf("got %+v, %v", got, err)
	}
	if _, err := parseAllowKinds([]string{"secrets"}); !errors.Is(err, errSecrets) {
		t.Errorf("--allow-kind secrets: err = %v", err)
	}
}

// TestMCPGetPagesWithinTheCap walks every page of a result larger than the
// cap and checks each page fits, and that together they hold every item
// exactly once.
func TestMCPGetPagesWithinTheCap(t *testing.T) {
	_, path := getFleet(t, 25)
	f := testMCP(t, path)
	f.maxBytes = 2048
	cs := connect(t, f)
	args := map[string]any{"kind": "configmaps", "limit": 20}
	seen := map[string]int{}
	pages := 0
	for {
		res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: toolGet, Arguments: args})
		if err != nil || res.IsError {
			t.Fatalf("page %d: %v %s", pages, err, textOf(res))
		}
		b, _ := json.Marshal(res.StructuredContent)
		if len(b) > f.maxBytes {
			t.Errorf("page %d is %d bytes, over the %d cap", pages, len(b), f.maxBytes)
		}
		var page GetResult
		if err := json.Unmarshal(b, &page); err != nil {
			t.Fatal(err)
		}
		for _, it := range page.Items {
			seen[it.Object["metadata"].(map[string]any)["name"].(string)]++
		}
		if len(page.Warnings) != 1 || !strings.Contains(page.Warnings[0], "more than 20") {
			t.Errorf("want the limit warning on every page: %v", page.Warnings)
		}
		pages++
		if !page.Truncated {
			break
		}
		if pages > 30 {
			t.Fatal("paging does not end")
		}
		args["cursor"] = page.NextCursor
	}
	if len(seen) != 20 || pages < 2 {
		t.Fatalf("saw %d objects over %d pages, want 20 over several", len(seen), pages)
	}
	for name, n := range seen {
		if n != 1 {
			t.Errorf("%s seen %d times", name, n)
		}
	}

	args["limit"] = 5
	if _, err := call[GetResult](t, cs, toolGet, args); err == nil || !strings.Contains(err.Error(), "another query") {
		t.Errorf("a cursor reused with other arguments: err = %v", err)
	}
}

func TestMCPGetOmitsAnObjectLargerThanTheCap(t *testing.T) {
	fc, path := getFleet(t, 0)
	fc.core["configmaps"] = []map[string]any{{"apiVersion": "v1", "kind": "ConfigMap",
		"metadata": map[string]any{"name": "huge", "namespace": "default", "labels": map[string]any{"blob": strings.Repeat("x", 63)}},
		"spec":     map[string]any{"big": strings.Repeat("y", 4000)}}}
	f := testMCP(t, path)
	f.maxBytes = 1024
	got, err := call[GetResult](t, connect(t, f), toolGet, map[string]any{"kind": "configmaps", "contexts": []string{"^a$"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Items) != 1 || got.Items[0].Omitted == "" || got.Items[0].Object["spec"] != nil {
		t.Fatalf("got %+v", got.Items)
	}
	if got.Items[0].Object["metadata"].(map[string]any)["name"] != "huge" {
		t.Errorf("an omitted object keeps its identity: %+v", got.Items[0].Object)
	}
}

// TestMCPCapHoldsForAnOversizedItem: a cluster record bigger than
// --max-bytes is cut to its identity with an omitted note, in every tool
// that pages, so no result outgrows the cap.
func TestMCPCapHoldsForAnOversizedItem(t *testing.T) {
	deps := map[string]string{}
	for i := range 60 {
		deps[fmt.Sprintf("component-%02d", i)] = fmt.Sprintf("registry.example.com/team/component-%02d:v1.%d.0", i, i)
	}
	heavy := &fakeCluster{pods: []fakePod{{"default", "web"}}, nodes: 1, systemDeployments: deps}
	light := &fakeCluster{pods: []fakePod{{"default", "web"}}, nodes: 1}
	path := writeFakeKubeconfig(t,
		fakeContext{name: "a-heavy", server: heavy.start(t)},
		fakeContext{name: "b-light", server: light.start(t)},
	)
	f := testMCP(t, path)
	f.maxBytes = 1100
	cs := connect(t, f)

	for _, tool := range []string{toolVersions, toolReport} {
		args := map[string]any{}
		var omitted, whole []string
		for pages := 0; ; pages++ {
			res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: args})
			if err != nil || res.IsError {
				t.Fatalf("%s page %d: %v %s", tool, pages, err, textOf(res))
			}
			if n := len(textOf(res)); n > f.maxBytes {
				t.Errorf("%s page %d is %d bytes, over the %d cap", tool, pages, n, f.maxBytes)
			}
			var page struct {
				Items []struct {
					Context string `json:"context"`
					Omitted string `json:"omitted"`
				} `json:"items"`
				Truncated  bool   `json:"truncated"`
				NextCursor string `json:"nextCursor"`
			}
			b, _ := json.Marshal(res.StructuredContent)
			if err := json.Unmarshal(b, &page); err != nil {
				t.Fatal(err)
			}
			for _, it := range page.Items {
				whole = append(whole, it.Context)
				if it.Omitted != "" {
					omitted = append(omitted, it.Context)
					if !strings.Contains(it.Omitted, "over the 1100 byte result cap") {
						t.Errorf("%s: omitted note = %q", tool, it.Omitted)
					}
				}
			}
			if !page.Truncated {
				break
			}
			if pages > 5 {
				t.Fatalf("%s: paging does not end", tool)
			}
			args["cursor"] = page.NextCursor
		}
		if strings.Join(whole, ",") != "a-heavy,b-light" {
			t.Errorf("%s: items over all pages = %v, want both clusters once", tool, whole)
		}
		if strings.Join(omitted, ",") != "a-heavy" {
			t.Errorf("%s: omitted = %v, want only a-heavy", tool, omitted)
		}
	}
}

func TestMCPRejectsBadArguments(t *testing.T) {
	cs := connect(t, testMCP(t, tmpKubeconfig(t)))
	for _, tc := range []struct {
		tool string
		args map[string]any
		want string
	}{
		{toolStatus, map[string]any{"contexts": []string{"("}}, "contexts"},
		{toolStatus, map[string]any{"exclude": "["}, "exclude"},
		{toolStatus, map[string]any{"since": "-1h"}, "since"},
		{toolStatus, map[string]any{"contexts": []string{"no-such-context"}}, "no matching contexts"},
		{toolStatus, map[string]any{"cursor": "!!!"}, "invalid cursor"},
		{toolReport, map[string]any{"expectVersion": "latest"}, "expectVersion"},
		{toolGet, map[string]any{}, "kind"},
		{toolGet, map[string]any{"kind": "pods", "limit": 9999}, "limit"},
		{toolGet, map[string]any{"kind": "pods", "name": "x", "labelSelector": "a=b"}, "name cannot"},
		{toolGet, map[string]any{"kind": "pods", "labelSelector": "a in (b"}, "labelSelector"},
		{toolGet, map[string]any{"kind": "pods/log"}, "not a resource name"},
		{toolStatus, map[string]any{"contexts": "not-a-list"}, "contexts"},
		{toolLogs, map[string]any{}, "pod or labelSelector"},
		{toolLogs, map[string]any{"pod": "a", "labelSelector": "b=c"}, "cannot be combined"},
		{toolLogs, map[string]any{"pod": "a", "tailLines": 5000}, "tailLines"},
		{toolLogs, map[string]any{"pod": "a", "maxPods": 50}, "maxPods"},
		{toolLogs, map[string]any{"pod": "a", "since": "yesterday"}, "since"},
		{toolLogs, map[string]any{"pod": "a/log"}, "not a pod name"},
	} {
		res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: tc.tool, Arguments: tc.args})
		if err != nil {
			t.Errorf("%s %v: protocol error %v, want a tool error", tc.tool, tc.args, err)
			continue
		}
		if !res.IsError || !strings.Contains(textOf(res), tc.want) {
			t.Errorf("%s %v: isError=%v %q, want an error mentioning %q", tc.tool, tc.args, res.IsError, textOf(res), tc.want)
		}
	}
}

// TestMCPServerScope: --contexts and --exclude bound what any call can
// reach; a call's own contexts cannot widen them.
func TestMCPServerScope(t *testing.T) {
	path, _, _ := mcpFleet(t)
	f := testMCP(t, path)
	f.include, f.exclude = "^up", "^up2$"
	cs := connect(t, f)
	got, err := call[ContextsResult](t, cs, toolContexts, map[string]any{"contexts": []string{".*"}})
	if err != nil || got.Total != 1 || got.Items[0].Context != "up" {
		t.Fatalf("got %+v, %v", got, err)
	}
	if _, err := call[ContextsResult](t, cs, toolContexts, map[string]any{"contexts": []string{"^down$"}}); err == nil {
		t.Error("a context outside the server scope must not be selectable")
	}
}

// TestMCPNoWriteLeavesTheProcess calls every tool against a recording fake
// and then tries writes with the very clients the tools build: no request
// but a GET ever reaches the cluster.
func TestMCPNoWriteLeavesTheProcess(t *testing.T) {
	fc, path := getFleet(t, 3)
	f := testMCP(t, path)
	cs := connect(t, f)
	for _, tool := range []string{toolContexts, toolStatus, toolProblems, toolVersions, toolReport} {
		if _, err := call[map[string]any](t, cs, tool, map[string]any{"check": true}); err != nil && tool == toolContexts {
			t.Fatal(err)
		}
		if _, err := call[map[string]any](t, cs, tool, map[string]any{"contexts": []string{"^a$"}}); err != nil {
			t.Fatalf("%s: %v", tool, err)
		}
	}
	if _, err := call[GetResult](t, cs, toolGet, map[string]any{"kind": "configmaps", "contexts": []string{"^a$"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := call[LogsResult](t, cs, toolLogs, map[string]any{"labelSelector": "app", "allNamespaces": true, "contexts": []string{"^a$"}}); err != nil {
		t.Fatal(err)
	}

	cfg, err := kubeconfig.Load(f.kubeFlags)
	if err != nil {
		t.Fatal(err)
	}
	clients, err := k8s.New(kubeconfig.ForContext(f.kubeFlags, cfg, "a"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	_, err = clients.Typed.CoreV1().Pods("default").Create(ctx, &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "x"}}, metav1.CreateOptions{})
	if !errors.Is(err, k8s.ErrNotReadOnly) {
		t.Errorf("create: err = %v, want ErrNotReadOnly", err)
	}
	cmGVR := schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}
	if err := clients.Dynamic.Resource(cmGVR).Namespace("default").Delete(ctx, "cm-00", metav1.DeleteOptions{}); !errors.Is(err, k8s.ErrNotReadOnly) {
		t.Errorf("delete: err = %v, want ErrNotReadOnly", err)
	}

	seen := fc.methodsSeen()
	if len(seen) == 0 {
		t.Fatal("the fake saw no requests; the test proves nothing")
	}
	for _, m := range seen {
		if !strings.HasPrefix(m, "GET ") {
			t.Errorf("non-GET request reached the cluster: %s", m)
		}
	}
}

func TestMCPClusterTimeoutGivesPartialResult(t *testing.T) {
	slow := &fakeCluster{nodes: 1, delay: 10 * time.Second}
	fast := &fakeCluster{nodes: 1}
	path := writeFakeKubeconfig(t,
		fakeContext{name: "fast", server: fast.start(t)},
		fakeContext{name: "slow", server: slow.start(t)},
	)
	flags := newFlags(path)
	f := testMCP(t, path)
	f.kubeFlags = flags
	f.clusterTimeout = 500 * time.Millisecond
	guardFleet(flags, f.clusterTimeout)

	start := time.Now()
	got, err := call[StatusResult](t, connect(t, f), toolStatus, map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("took %s; the cluster timeout is %s", took, f.clusterTimeout)
	}
	if len(got.Items) != 1 || got.Items[0].Context != "fast" {
		t.Errorf("items = %+v", got.Items)
	}
	if len(got.Errors) != 1 || got.Errors[0].Context != "slow" || got.Errors[0].Cause != "timed out" {
		t.Errorf("errors = %+v", got.Errors)
	}
}

func TestMCPHonoursCancellation(t *testing.T) {
	slow := &fakeCluster{nodes: 1, delay: 1500 * time.Millisecond}
	path := writeFakeKubeconfig(t, fakeContext{name: "slow", server: slow.start(t)})
	f := testMCP(t, path)
	f.clusterTimeout = 30 * time.Second
	cs := connect(t, f)
	// The abandoned run ends once the slow server answers; wait for it
	// while the server is still up, so goleak sees a clean exit.
	t.Cleanup(f.inflight.Wait)

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: toolStatus, Arguments: map[string]any{}})
	if err == nil {
		t.Fatal("want the call to end with the caller's cancellation")
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("cancelled call took %s", took)
	}
	// The server-side handler may still be on its way into the run the
	// client gave up on. Once the slow cluster has seen a request, the run
	// is counted in inflight and the cleanup's Wait covers it.
	deadline := time.Now().Add(5 * time.Second)
	for len(slow.paths()) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the slow cluster never saw a request")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestRedactEnvEverywhere(t *testing.T) {
	deploy := map[string]any{"kind": "Deployment", "spec": map[string]any{"template": map[string]any{"spec": map[string]any{
		"initContainers": []any{map[string]any{"name": "i", "env": []any{map[string]any{"name": "A", "value": "s3cret"}}}},
		"containers": []any{map[string]any{"name": "c", "env": []any{
			map[string]any{"name": "B", "value": "s3cret"},
			map[string]any{"name": "C", "valueFrom": map[string]any{"secretKeyRef": map[string]any{"name": "db", "key": "pw"}}},
		}}},
	}}}}
	removed := redact(schema.GroupResource{Group: "apps", Resource: "deployments"}, deploy)
	b, _ := json.Marshal(deploy)
	if strings.Contains(string(b), "s3cret") || !strings.Contains(string(b), "secretKeyRef") {
		t.Errorf("env values must go, references stay: %s", b)
	}
	if strings.Join(removed, ",") != "env values" {
		t.Errorf("removed = %v", removed)
	}
	if got := redact(schema.GroupResource{Resource: "pods"}, map[string]any{"spec": map[string]any{}}); len(got) != 0 {
		t.Errorf("nothing to redact: %v", got)
	}
}

func TestMCPOptionsValidate(t *testing.T) {
	base := func() mcpOptions {
		return mcpOptions{parallelism: 1, clusterTimeout: time.Second, maxBytes: 4096, auth: authTokenReview}
	}
	for _, tc := range []struct {
		name    string
		mod     func(*mcpOptions)
		wantErr string
	}{
		{"stdio", func(*mcpOptions) {}, ""},
		{"http tokenreview anywhere", func(o *mcpOptions) { o.httpAddr = ":8080" }, ""},
		{"none on 127.0.0.1", func(o *mcpOptions) { o.httpAddr, o.auth = "127.0.0.1:8080", authNone }, ""},
		{"none on ::1", func(o *mcpOptions) { o.httpAddr, o.auth = "[::1]:8080", authNone }, ""},
		{"none on localhost", func(o *mcpOptions) { o.httpAddr, o.auth = "localhost:0", authNone }, ""},
		{"none on all interfaces", func(o *mcpOptions) { o.httpAddr, o.auth = ":8080", authNone }, "loopback"},
		{"none on 0.0.0.0", func(o *mcpOptions) { o.httpAddr, o.auth = "0.0.0.0:8080", authNone }, "loopback"},
		{"none on a LAN address", func(o *mcpOptions) { o.httpAddr, o.auth = "192.168.1.5:8080", authNone }, "loopback"},
		{"unknown auth", func(o *mcpOptions) { o.httpAddr, o.auth = "127.0.0.1:1", "basic" }, "--auth must be"},
		{"auth flags without http", func(o *mcpOptions) { o.auth = authNone }, "only with --http"},
		{"bad address", func(o *mcpOptions) { o.httpAddr = "8080" }, "--http"},
		{"tiny cap", func(o *mcpOptions) { o.maxBytes = 10 }, "--max-bytes"},
		{"no timeout", func(o *mcpOptions) { o.clusterTimeout = 0 }, "--cluster-timeout"},
	} {
		o := base()
		tc.mod(&o)
		err := o.validate()
		if tc.wantErr == "" && err != nil || tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
			t.Errorf("%s: err = %v, want %q", tc.name, err, tc.wantErr)
		}
	}
}

func TestMCPCommandRejectsAuthNoneOffLoopback(t *testing.T) {
	_, _, err := runRoot(t, "mcp", "--kubeconfig", tmpKubeconfig(t), "--http", ":0", "--auth", "none")
	if err == nil || !strings.Contains(err.Error(), "loopback") {
		t.Fatalf("err = %v", err)
	}
}
