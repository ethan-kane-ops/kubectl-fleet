package cmd

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeCluster is a minimal API server: discovery for core/v1 pods and nodes,
// /version, and pod list/get. Pod lists honour a metadata.name field
// selector and page by the request's limit so the pager path is exercised.
// widgetGroup, when set, adds a cluster-scoped "widgets" resource (always
// empty) in that API group. Every request path is recorded.
type fakeCluster struct {
	pods        []fakePod
	delay       time.Duration
	widgetGroup string
	// Pods are served as a server-side Table when the client asks for one,
	// unless noTables is set (as for an API that cannot render tables).
	// extraColumn adds a column with that name, cell value "x", before Age.
	noTables    bool
	extraColumn string
	// gitVersion is what /version reports (default v1.31.0); nodes is the
	// node count, served as Ready nodes named node-0..node-N-1.
	gitVersion    string
	nodes         int
	notReadyNodes int // the last notReadyNodes of nodes report Ready=False
	// podStatus overrides a pod's table STATUS by name; such a pod also
	// reports READY 0/1.
	podStatus map[string]string
	// failedPods names pods in phase Failed; every other pod is Running.
	failedPods map[string]bool
	// kubelet is every node's kubelet version (default v1.31.0);
	// systemDeployments and systemDaemonSets map kube-system workload names
	// to their first container image.
	kubelet           string
	systemDeployments map[string]string
	systemDaemonSets  map[string]string
	// forbidden paths answer 403 Forbidden, as without RBAC.
	forbidden map[string]bool
	// unauthorized paths answer 401 Unauthorized, as with an expired token.
	unauthorized map[string]bool
	// core adds namespaced core/v1 resources (configmaps, secrets, ...) to
	// discovery, each serving these objects; every object needs
	// metadata.namespace. Lists honour limit with a continue token.
	core map[string][]map[string]any
	// containers names each pod's containers by pod name (default: one,
	// named after the pod). logs is each container's log, keyed
	// "ns/pod/container", with "/previous" for the terminated instance; a
	// container with no entry answers 400 as a waiting container does.
	containers map[string][]string
	logs       map[string]string

	mu       sync.Mutex
	requests []string
	methods  []string          // "METHOD path" per request
	accept   map[string]string // last Accept header per path
}

type fakePod struct{ namespace, name string }

func (f *fakeCluster) start(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(func() {
		srv.CloseClientConnections()
		srv.Close()
	})
	return srv.URL
}

func (f *fakeCluster) paths() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.requests...)
}

func (f *fakeCluster) methodsSeen() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.methods...)
}

func (f *fakeCluster) acceptFor(path string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.accept[path]
}

func (f *fakeCluster) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.requests = append(f.requests, r.URL.Path+"?"+r.URL.RawQuery)
	f.methods = append(f.methods, r.Method+" "+r.URL.Path)
	if f.accept == nil {
		f.accept = map[string]string{}
	}
	f.accept[r.URL.Path] = r.Header.Get("Accept")
	f.mu.Unlock()
	if f.delay > 0 {
		// End early when the client gives up, so test cleanup doesn't wait.
		select {
		case <-time.After(f.delay):
		case <-r.Context().Done():
			return
		}
	}
	w.Header().Set("Content-Type", "application/json")
	p := r.URL.Path
	if f.forbidden[p] {
		w.WriteHeader(http.StatusForbidden)
		writeJSON(w, map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "Forbidden", "code": 403,
			"message": "forbidden: " + p, "metadata": map[string]any{}})
		return
	}
	if f.unauthorized[p] {
		w.WriteHeader(http.StatusUnauthorized)
		writeJSON(w, map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "Unauthorized", "code": 401,
			"message": "Unauthorized", "metadata": map[string]any{}})
		return
	}
	switch {
	case p == "/version":
		v := f.gitVersion
		if v == "" {
			v = "v1.31.0"
		}
		writeJSON(w, map[string]string{"gitVersion": v})
	case p == "/api":
		writeJSON(w, map[string]any{"kind": "APIVersions", "versions": []string{"v1"}})
	case p == "/apis":
		groups := []any{}
		if f.widgetGroup != "" {
			gv := map[string]any{"groupVersion": f.widgetGroup + "/v1", "version": "v1"}
			groups = append(groups, map[string]any{"name": f.widgetGroup, "versions": []any{gv}, "preferredVersion": gv})
		}
		writeJSON(w, map[string]any{"kind": "APIGroupList", "apiVersion": "v1", "groups": groups})
	case f.widgetGroup != "" && p == "/apis/"+f.widgetGroup+"/v1":
		writeJSON(w, map[string]any{
			"kind": "APIResourceList", "groupVersion": f.widgetGroup + "/v1",
			"resources": []map[string]any{{"name": "widgets", "singularName": "widget", "namespaced": false, "kind": "Widget", "verbs": []string{"get", "list"}}},
		})
	case f.widgetGroup != "" && p == "/apis/"+f.widgetGroup+"/v1/widgets":
		writeJSON(w, map[string]any{"kind": "WidgetList", "apiVersion": f.widgetGroup + "/v1", "metadata": map[string]any{}, "items": []any{}})
	case p == "/api/v1":
		resources := []map[string]any{
			{"name": "pods", "singularName": "pod", "namespaced": true, "kind": "Pod", "shortNames": []string{"po"}, "verbs": []string{"get", "list"}},
			{"name": "nodes", "singularName": "node", "namespaced": false, "kind": "Node", "verbs": []string{"get", "list"}},
		}
		for name := range f.core {
			singular := strings.TrimSuffix(name, "s")
			resources = append(resources, map[string]any{"name": name, "singularName": singular, "namespaced": true,
				"kind": strings.ToUpper(singular[:1]) + singular[1:], "verbs": []string{"get", "list"}})
		}
		writeJSON(w, map[string]any{"kind": "APIResourceList", "groupVersion": "v1", "resources": resources})
	case strings.HasPrefix(p, "/api/v1/") && f.core[strings.TrimPrefix(p, "/api/v1/")] != nil:
		f.listCore(w, r, strings.TrimPrefix(p, "/api/v1/"), "")
	case p == "/api/v1/nodes":
		f.listNodes(w, r)
	case p == "/apis/apps/v1/namespaces/kube-system/deployments":
		writeJSON(w, workloadList("DeploymentList", "Deployment", f.systemDeployments))
	case p == "/apis/apps/v1/namespaces/kube-system/daemonsets":
		writeJSON(w, workloadList("DaemonSetList", "DaemonSet", f.systemDaemonSets))
	case p == "/api/v1/pods":
		f.listPods(w, r, "")
	case strings.HasPrefix(p, "/api/v1/namespaces/"):
		parts := strings.Split(strings.TrimPrefix(p, "/api/v1/namespaces/"), "/")
		switch {
		case len(parts) == 2 && parts[1] == "pods":
			f.listPods(w, r, parts[0])
		case len(parts) == 3 && parts[1] == "pods":
			f.getPod(w, r, parts[0], parts[2])
		case len(parts) == 4 && parts[1] == "pods" && parts[3] == "log":
			f.podLog(w, r, parts[0], parts[2])
		case len(parts) == 2 && f.core[parts[1]] != nil:
			f.listCore(w, r, parts[1], parts[0])
		case len(parts) == 3 && f.core[parts[1]] != nil:
			for _, o := range f.core[parts[1]] {
				meta := o["metadata"].(map[string]any)
				if meta["namespace"] == parts[0] && meta["name"] == parts[2] {
					writeJSON(w, o)
					return
				}
			}
			w.WriteHeader(http.StatusNotFound)
			writeJSON(w, map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "NotFound", "code": 404, "metadata": map[string]any{}})
		default:
			http.NotFound(w, r)
		}
	default:
		http.NotFound(w, r)
	}
}

// listCore lists f.core[resource] in ns (all namespaces when ""), paged
// by limit, honouring a metadata.name field selector.
func (f *fakeCluster) listCore(w http.ResponseWriter, r *http.Request, resource, ns string) {
	name := strings.TrimPrefix(r.URL.Query().Get("fieldSelector"), "metadata.name=")
	var match []any
	for _, o := range f.core[resource] {
		meta := o["metadata"].(map[string]any)
		if (ns == "" || meta["namespace"] == ns) && (name == "" || meta["name"] == name) {
			match = append(match, o)
		}
	}
	start, _ := strconv.Atoi(r.URL.Query().Get("continue"))
	end := len(match)
	if limit, _ := strconv.Atoi(r.URL.Query().Get("limit")); limit > 0 && start+limit < end {
		end = start + limit
	}
	meta := map[string]any{}
	if end < len(match) {
		meta["continue"] = strconv.Itoa(end)
	}
	writeJSON(w, map[string]any{"kind": "List", "apiVersion": "v1", "metadata": meta, "items": match[start:end]})
}

func (f *fakeCluster) listPods(w http.ResponseWriter, r *http.Request, ns string) {
	var match []fakePod
	for _, p := range f.pods {
		if (ns == "" || p.namespace == ns) && f.fieldsMatch(r.URL.Query().Get("fieldSelector"), p) {
			match = append(match, p)
		}
	}
	start, _ := strconv.Atoi(r.URL.Query().Get("continue"))
	end := len(match)
	if limit, _ := strconv.Atoi(r.URL.Query().Get("limit")); limit > 0 && start+limit < end {
		end = start + limit
	}
	meta := map[string]any{}
	if end < len(match) {
		meta["continue"] = strconv.Itoa(end)
	}
	if f.wantsTable(r) {
		writeJSON(w, f.podTable(meta, match[start:end], r.URL.Query().Get("includeObject") != "None"))
		return
	}
	items := make([]any, 0, end-start)
	for _, p := range match[start:end] {
		items = append(items, f.podJSON(p))
	}
	writeJSON(w, map[string]any{"kind": "PodList", "apiVersion": "v1", "metadata": meta, "items": items})
}

// fieldsMatch applies a pod field selector: metadata.name and status.phase
// with = or !=. A fake pod is Running unless failedPods names it.
func (f *fakeCluster) fieldsMatch(selector string, p fakePod) bool {
	if selector == "" {
		return true
	}
	for _, term := range strings.Split(selector, ",") {
		field, want, neq := term, "", false
		if k, v, ok := strings.Cut(term, "!="); ok {
			field, want, neq = k, v, true
		} else if k, v, ok := strings.Cut(term, "="); ok {
			field, want = k, v
		}
		have := ""
		switch field {
		case "metadata.name":
			have = p.name
		case "status.phase":
			have = f.phase(p)
		}
		if (have == want) == neq {
			return false
		}
	}
	return true
}

func (f *fakeCluster) phase(p fakePod) string {
	if f.failedPods[p.name] {
		return "Failed"
	}
	return "Running"
}

// workloadList renders kube-system workloads with one container each.
func workloadList(listKind, kind string, images map[string]string) map[string]any {
	items := []any{}
	for name, image := range images {
		items = append(items, map[string]any{
			"kind": kind, "apiVersion": "apps/v1",
			"metadata": map[string]any{"name": name, "namespace": "kube-system"},
			"spec": map[string]any{"template": map[string]any{"spec": map[string]any{
				"containers": []any{map[string]any{"name": name, "image": image}},
			}}},
		})
	}
	return map[string]any{"kind": listKind, "apiVersion": "apps/v1", "metadata": map[string]any{}, "items": items}
}

// listNodes serves nodes as a full NodeList, or as a metadata-only
// PartialObjectMetadataList when the client asks for one.
func (f *fakeCluster) listNodes(w http.ResponseWriter, r *http.Request) {
	metaOnly := strings.Contains(r.Header.Get("Accept"), "as=PartialObjectMetadataList")
	items := make([]any, 0, f.nodes)
	for i := range f.nodes {
		meta := map[string]any{"name": fmt.Sprintf("node-%d", i)}
		if metaOnly {
			items = append(items, map[string]any{"kind": "PartialObjectMetadata", "apiVersion": "meta.k8s.io/v1", "metadata": meta})
			continue
		}
		ready := "True"
		if i >= f.nodes-f.notReadyNodes {
			ready = "False"
		}
		kubelet := f.kubelet
		if kubelet == "" {
			kubelet = "v1.31.0"
		}
		items = append(items, map[string]any{"kind": "Node", "apiVersion": "v1", "metadata": meta,
			"status": map[string]any{
				"conditions": []any{map[string]any{"type": "Ready", "status": ready}},
				"nodeInfo": map[string]any{"kubeletVersion": kubelet, "osImage": "Debian GNU/Linux 12 (bookworm)",
					"kernelVersion": "6.10.14", "containerRuntimeVersion": "containerd://2.1.1", "architecture": "arm64"},
			}})
	}
	if metaOnly {
		writeJSON(w, map[string]any{"kind": "PartialObjectMetadataList", "apiVersion": "meta.k8s.io/v1", "metadata": map[string]any{}, "items": items})
		return
	}
	writeJSON(w, map[string]any{"kind": "NodeList", "apiVersion": "v1", "metadata": map[string]any{}, "items": items})
}

func (f *fakeCluster) wantsTable(r *http.Request) bool {
	return !f.noTables && strings.Contains(r.Header.Get("Accept"), "as=Table")
}

// podTable renders pods the way an API server's table convertor does.
func (f *fakeCluster) podTable(meta map[string]any, pods []fakePod, withObjects bool) map[string]any {
	cols := []map[string]any{{"name": "Name", "priority": 0}, {"name": "Ready", "priority": 0}, {"name": "Status", "priority": 0}, {"name": "Restarts", "priority": 0}}
	if f.extraColumn != "" {
		cols = append(cols, map[string]any{"name": f.extraColumn, "priority": 0})
	}
	cols = append(cols, map[string]any{"name": "Age", "priority": 0}, map[string]any{"name": "IP", "priority": 1}, map[string]any{"name": "Node", "priority": 1})
	rows := make([]any, 0, len(pods))
	for _, p := range pods {
		ready, status := "1/1", "Running"
		if st, ok := f.podStatus[p.name]; ok {
			ready, status = "0/1", st
		}
		cells := []any{p.name, ready, status, 3}
		if f.extraColumn != "" {
			cells = append(cells, "x")
		}
		cells = append(cells, "1d", "10.0.0.9", nil)
		row := map[string]any{"cells": cells}
		if withObjects {
			row["object"] = map[string]any{"kind": "PartialObjectMetadata", "apiVersion": "meta.k8s.io/v1", "metadata": map[string]any{"name": p.name, "namespace": p.namespace}}
		}
		rows = append(rows, row)
	}
	return map[string]any{"kind": "Table", "apiVersion": "meta.k8s.io/v1", "metadata": meta, "columnDefinitions": cols, "rows": rows}
}

func (f *fakeCluster) getPod(w http.ResponseWriter, r *http.Request, ns, name string) {
	for _, p := range f.pods {
		if p.namespace == ns && p.name == name {
			if f.wantsTable(r) {
				writeJSON(w, f.podTable(map[string]any{}, []fakePod{p}, true))
				return
			}
			writeJSON(w, f.podJSON(p))
			return
		}
	}
	w.WriteHeader(http.StatusNotFound)
	writeJSON(w, map[string]any{
		"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "NotFound", "code": 404,
		"message":  fmt.Sprintf("pods %q not found", name),
		"metadata": map[string]any{},
		"details":  map[string]any{"name": name, "kind": "pods"},
	})
}

func (f *fakeCluster) podJSON(p fakePod) map[string]any {
	names := f.containers[p.name]
	if names == nil {
		names = []string{p.name}
	}
	containers := make([]any, 0, len(names))
	for _, n := range names {
		containers = append(containers, map[string]any{"name": n, "image": "busybox"})
	}
	return map[string]any{
		"kind": "Pod", "apiVersion": "v1",
		"metadata": map[string]any{"name": p.name, "namespace": p.namespace, "creationTimestamp": "2026-01-01T00:00:00Z"},
		"spec":     map[string]any{"containers": containers},
		"status":   map[string]any{"phase": f.phase(p)},
	}
}

// podLog serves a pod's log as text, honouring container, previous,
// tailLines and limitBytes as the API server does.
func (f *fakeCluster) podLog(w http.ResponseWriter, r *http.Request, ns, pod string) {
	q := r.URL.Query()
	key := ns + "/" + pod + "/" + q.Get("container")
	if q.Get("previous") == "true" {
		key += "/previous"
	}
	text, ok := f.logs[key]
	if !ok {
		w.WriteHeader(http.StatusBadRequest)
		writeJSON(w, map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "BadRequest", "code": 400,
			"message": fmt.Sprintf("container %q in pod %q is waiting to start", q.Get("container"), pod), "metadata": map[string]any{}})
		return
	}
	if n, err := strconv.Atoi(q.Get("tailLines")); err == nil {
		lines := strings.SplitAfter(text, "\n")
		if lines[len(lines)-1] == "" {
			lines = lines[:len(lines)-1]
		}
		if n < len(lines) {
			lines = lines[len(lines)-n:]
		}
		text = strings.Join(lines, "")
	}
	if n, err := strconv.Atoi(q.Get("limitBytes")); err == nil && n < len(text) {
		text = text[:n]
	}
	w.Header().Set("Content-Type", "text/plain")
	_, _ = w.Write([]byte(text))
}

func writeJSON(w http.ResponseWriter, v any) {
	_ = json.NewEncoder(w).Encode(v)
}

// fakeContext is one kubeconfig context pointing at a fake server.
type fakeContext struct {
	name, server, namespace string
}

// writeFakeKubeconfig writes a kubeconfig with one cluster per context and
// returns its path.
func writeFakeKubeconfig(t *testing.T, ctxs ...fakeContext) string {
	t.Helper()
	var b strings.Builder
	b.WriteString("apiVersion: v1\nkind: Config\nusers:\n- name: u\n  user: {token: t}\nclusters:\n")
	for _, c := range ctxs {
		fmt.Fprintf(&b, "- name: %s\n  cluster: {server: %q}\n", c.name, c.server)
	}
	b.WriteString("contexts:\n")
	for _, c := range ctxs {
		fmt.Fprintf(&b, "- name: %s\n  context: {cluster: %s, user: u, namespace: %q}\n", c.name, c.name, c.namespace)
	}
	path := filepath.Join(t.TempDir(), "kubeconfig")
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		t.Fatalf("write kubeconfig: %v", err)
	}
	return path
}
