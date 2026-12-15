package k8s

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

// methodRecorder is an API server that answers everything with an empty
// object and records each request's method and path.
type methodRecorder struct {
	mu   sync.Mutex
	seen []string
}

func (m *methodRecorder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	m.seen = append(m.seen, r.Method+" "+r.URL.Path)
	m.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"kind":"Pod","apiVersion":"v1","metadata":{"name":"p"}}`))
}

func (m *methodRecorder) requests() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.seen...)
}

func guardedConfig(t *testing.T, allow ...Allow) (*rest.Config, *methodRecorder) {
	t.Helper()
	rec := &methodRecorder{}
	srv := httptest.NewServer(rec)
	t.Cleanup(srv.Close)
	return ReadOnly(&rest.Config{Host: srv.URL}, allow...), rec
}

// TestReadOnlyBlocksEveryWriteVerb drives the typed and dynamic clients
// through every write verb and proves none reaches the server, while reads
// still do.
func TestReadOnlyBlocksEveryWriteVerb(t *testing.T) {
	cfg, rec := guardedConfig(t)
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	pods := cs.CoreV1().Pods("default")
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "p"}}
	cm := dyn.Resource(schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}).Namespace("default")
	obj := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{"name": "c"}}}

	writes := map[string]func() error{
		"create":        func() error { _, err := pods.Create(ctx, pod, metav1.CreateOptions{}); return err },
		"update":        func() error { _, err := pods.Update(ctx, pod, metav1.UpdateOptions{}); return err },
		"update status": func() error { _, err := pods.UpdateStatus(ctx, pod, metav1.UpdateOptions{}); return err },
		"patch": func() error {
			_, err := pods.Patch(ctx, "p", types.MergePatchType, []byte(`{}`), metav1.PatchOptions{})
			return err
		},
		"delete":         func() error { return pods.Delete(ctx, "p", metav1.DeleteOptions{}) },
		"delete all":     func() error { return pods.DeleteCollection(ctx, metav1.DeleteOptions{}, metav1.ListOptions{}) },
		"evict":          func() error { return pods.EvictV1(ctx, &policyv1.Eviction{ObjectMeta: metav1.ObjectMeta{Name: "p"}}) },
		"dynamic create": func() error { _, err := cm.Create(ctx, obj, metav1.CreateOptions{}); return err },
		"dynamic apply":  func() error { _, err := cm.Apply(ctx, "c", obj, metav1.ApplyOptions{FieldManager: "t"}); return err },
		"dynamic delete": func() error { return cm.Delete(ctx, "c", metav1.DeleteOptions{}) },
		"raw POST":       func() error { return cs.CoreV1().RESTClient().Post().AbsPath("/api/v1/namespaces").Do(ctx).Error() },
		"raw PUT":        func() error { return cs.CoreV1().RESTClient().Put().AbsPath("/api/v1/namespaces/x").Do(ctx).Error() },
		"GET exec": func() error {
			return cs.CoreV1().RESTClient().Get().AbsPath("/api/v1/namespaces/d/pods/p/exec").Do(ctx).Error()
		},
		"GET node proxy": func() error {
			return cs.CoreV1().RESTClient().Get().AbsPath("/api/v1/nodes/n/proxy/metrics").Do(ctx).Error()
		},
		"GET svc proxy": func() error {
			return cs.CoreV1().RESTClient().Get().AbsPath("/api/v1/namespaces/d/services/s/proxy").Do(ctx).Error()
		},
		"GET portforward": func() error {
			return cs.CoreV1().RESTClient().Get().AbsPath("/api/v1/namespaces/d/pods/p/portforward").Do(ctx).Error()
		},
		"GET legacy proxy": func() error { return cs.CoreV1().RESTClient().Get().AbsPath("/api/v1/proxy/nodes/n").Do(ctx).Error() },
	}
	for name, call := range writes {
		if err := call(); !errors.Is(err, ErrNotReadOnly) {
			t.Errorf("%s: err = %v, want ErrNotReadOnly", name, err)
		}
	}
	if got := rec.requests(); len(got) != 0 {
		t.Fatalf("requests reached the server: %v", got)
	}

	if _, err := pods.Get(ctx, "p", metav1.GetOptions{}); err != nil {
		t.Fatalf("get: %v", err)
	}
	if _, err := cs.CoreV1().Namespaces().Get(ctx, "proxy", metav1.GetOptions{}); err != nil {
		t.Fatalf("a namespace named proxy is an object, not the proxy subresource: %v", err)
	}
	for _, r := range rec.requests() {
		if !strings.HasPrefix(r, "GET ") {
			t.Errorf("non-GET request reached the server: %s", r)
		}
	}
}

func TestReadOnlyAllowsOnlyTheNamedException(t *testing.T) {
	tokenReviews := Allow{Method: http.MethodPost, Path: "/apis/authentication.k8s.io/v1/tokenreviews"}
	cfg, rec := guardedConfig(t, tokenReviews)
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := cs.AuthenticationV1().RESTClient().Post().AbsPath(tokenReviews.Path).Body([]byte(`{}`)).Do(ctx).Error(); err != nil {
		t.Fatalf("allowed POST: %v", err)
	}
	err = cs.CoreV1().Pods("d").Delete(ctx, "p", metav1.DeleteOptions{})
	if !errors.Is(err, ErrNotReadOnly) {
		t.Fatalf("delete beside the exception: err = %v, want ErrNotReadOnly", err)
	}
	if got := rec.requests(); len(got) != 1 || got[0] != "POST "+tokenReviews.Path {
		t.Fatalf("requests = %v, want only the TokenReview POST", got)
	}
}

// TestReadOnlyRefusesFollowedLogs: a log read is a GET, but a followed one
// never ends, so it is refused before it is sent; a bounded read passes.
func TestReadOnlyRefusesFollowedLogs(t *testing.T) {
	cfg, rec := guardedConfig(t)
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	pods := cs.CoreV1().Pods("d")
	if _, err := pods.GetLogs("p", &corev1.PodLogOptions{Follow: true}).Stream(ctx); !errors.Is(err, ErrNotReadOnly) {
		t.Fatalf("followed log: err = %v, want ErrNotReadOnly", err)
	}
	if err := cs.CoreV1().RESTClient().Get().AbsPath("/api/v1/namespaces/d/pods/p/log").Param("follow", "1").Do(ctx).Error(); !errors.Is(err, ErrNotReadOnly) {
		t.Fatalf("follow=1: err = %v, want ErrNotReadOnly", err)
	}
	if got := rec.requests(); len(got) != 0 {
		t.Fatalf("requests reached the server: %v", got)
	}
	tail := int64(10)
	body, err := pods.GetLogs("p", &corev1.PodLogOptions{TailLines: &tail}).Stream(ctx)
	if err != nil {
		t.Fatalf("bounded log read: %v", err)
	}
	_ = body.Close()
	if got := rec.requests(); len(got) != 1 || got[0] != "GET /api/v1/namespaces/d/pods/p/log" {
		t.Fatalf("requests = %v", got)
	}
}

func TestSubresource(t *testing.T) {
	for path, want := range map[string]string{
		"/api/v1/namespaces/d/pods/p/exec":               "exec",
		"/api/v1/namespaces/d/pods/p/log":                "log",
		"/api/v1/nodes/n/proxy/metrics":                  "proxy",
		"/api/v1/proxy/nodes/n":                          "proxy",
		"/apis/apps/v1/namespaces/d/deployments/x/scale": "scale",
		"/api/v1/namespaces/exec":                        "",
		"/api/v1/namespaces/exec/pods":                   "",
		"/api/v1/namespaces/d/services/proxy":            "",
		"/apis/apps/v1/deployments":                      "",
		"/version":                                       "",
		"/":                                              "",
	} {
		if got := subresource(path); got != want {
			t.Errorf("subresource(%q) = %q, want %q", path, got, want)
		}
	}
}
