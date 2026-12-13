package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/ethan-kane-ops/kubectl-fleet/internal/fleet"
	"github.com/ethan-kane-ops/kubectl-fleet/internal/k8s"
	"github.com/ethan-kane-ops/kubectl-fleet/internal/kubeconfig"
)

// defaultAllowKinds are the kinds fleet_get serves unless --allow-kind adds
// more: workload, networking, storage and scheduling state an operator
// reads while triaging. Secrets are never served, whatever the flags.
var defaultAllowKinds = []string{
	"pods", "nodes", "namespaces", "services", "endpoints", "events", "configmaps",
	"persistentvolumes", "persistentvolumeclaims", "serviceaccounts", "replicationcontrollers",
	"resourcequotas", "limitranges",
	"deployments.apps", "statefulsets.apps", "daemonsets.apps", "replicasets.apps",
	"jobs.batch", "cronjobs.batch",
	"horizontalpodautoscalers.autoscaling", "poddisruptionbudgets.policy",
	"ingresses.networking.k8s.io", "ingressclasses.networking.k8s.io", "networkpolicies.networking.k8s.io",
	"endpointslices.discovery.k8s.io", "storageclasses.storage.k8s.io", "priorityclasses.scheduling.k8s.io",
	"events.events.k8s.io",
	"nodepools.karpenter.sh", "nodeclaims.karpenter.sh",
}

var secretsGR = schema.GroupResource{Resource: "secrets"}

var (
	errSecrets        = errors.New("secrets are never served")
	errKindNotAllowed = errors.New("kind is not on the fleet_get allowlist")
)

// parseAllowKinds turns resource.group names into the allowlist.
func parseAllowKinds(extra []string) (map[schema.GroupResource]bool, error) {
	out := map[schema.GroupResource]bool{}
	for _, k := range append(append([]string(nil), defaultAllowKinds...), extra...) {
		gr := schema.ParseGroupResource(strings.ToLower(strings.TrimSpace(k)))
		switch {
		case gr.Resource == "":
			return nil, fmt.Errorf("--allow-kind %q: want a plural resource, with its group unless core (widgets.example.io)", k)
		case gr == secretsGR:
			return nil, fmt.Errorf("--allow-kind %q: %w", k, errSecrets)
		}
		out[gr] = true
	}
	return out, nil
}

func allowedKindNames(allow map[schema.GroupResource]bool) []string {
	names := make([]string, 0, len(allow))
	for gr := range allow {
		names = append(names, gr.String())
	}
	sort.Strings(names)
	return names
}

type getArgs struct {
	scopeArgs
	Kind          string `json:"kind" jsonschema:"what to read, as kubectl names it: pods, deploy, nodes, ingresses.networking.k8s.io"`
	Name          string `json:"name,omitempty" jsonschema:"one object by name; with allNamespaces, that name in every namespace"`
	Namespace     string `json:"namespace,omitempty" jsonschema:"namespace to read (default: each context's own namespace, else default); ignored for cluster-scoped kinds"`
	AllNamespaces bool   `json:"allNamespaces,omitempty" jsonschema:"read every namespace"`
	LabelSelector string `json:"labelSelector,omitempty" jsonschema:"label selector, as kubectl -l takes it"`
	FieldSelector string `json:"fieldSelector,omitempty" jsonschema:"field selector, as kubectl --field-selector takes it"`
	Limit         int    `json:"limit,omitempty" jsonschema:"most objects read per context (default 100, max 500)"`
}

const (
	defaultGetLimit = 100
	maxGetLimit     = 500
)

func (in getArgs) validate() error {
	if err := in.scopeArgs.validate(); err != nil {
		return err
	}
	kind := strings.ToLower(strings.TrimSpace(in.Kind))
	switch {
	case kind == "":
		return errors.New("kind is required")
	case len(kind) > 253 || strings.ContainsAny(kind, "/ "):
		return fmt.Errorf("kind %q is not a resource name", in.Kind)
	case kind == "secret" || kind == "secrets" || strings.HasPrefix(kind, "secrets.") && schema.ParseGroupResource(kind).Group == "":
		return errSecrets
	case len(in.Name) > 253 || strings.Contains(in.Name, "/"):
		return fmt.Errorf("name %q is not an object name", in.Name)
	case len(in.Namespace) > 63 || strings.Contains(in.Namespace, "/"):
		return fmt.Errorf("namespace %q is not a namespace name", in.Namespace)
	case in.Limit < 0 || in.Limit > maxGetLimit:
		return fmt.Errorf("limit must be between 1 and %d", maxGetLimit)
	case in.Name != "" && in.LabelSelector != "":
		return errors.New("name cannot be combined with labelSelector")
	}
	if _, err := labels.Parse(in.LabelSelector); err != nil {
		return fmt.Errorf("labelSelector: %w", err)
	}
	if _, err := fields.ParseSelector(in.FieldSelector); err != nil {
		return fmt.Errorf("fieldSelector: %w", err)
	}
	return nil
}

// GetItem is one object. Redacted names what was removed from it; Omitted
// is set, and Object cut to its identity, when the object alone is larger
// than the result size cap.
type GetItem struct {
	Context  string         `json:"context"`
	Object   map[string]any `json:"object"`
	Redacted []string       `json:"redacted,omitempty"`
	Omitted  string         `json:"omitted,omitempty"`
}

// GetResult is fleet_get's result. Resource is the kind as the first
// answering cluster resolved it (deployments.apps).
type GetResult struct {
	Resource string `json:"resource"`
	Page[GetItem]
}

// getFetch is one context's objects.
type getFetch struct {
	gr    schema.GroupResource
	items []GetItem
	more  bool // the list stopped at limit
}

func (f *fleetMCP) get(ctx context.Context, _ *mcp.CallToolRequest, in getArgs) (*mcp.CallToolResult, GetResult, error) {
	var out GetResult
	offset, key, err := takeCursor(toolGet, &in.scopeArgs, &in)
	if err != nil {
		return nil, out, err
	}
	if err := in.validate(); err != nil {
		return nil, out, err
	}
	if in.Limit == 0 {
		in.Limit = defaultGetLimit
	}
	cfg, refs, err := f.selectRefs(in.scopeArgs)
	if err != nil {
		return nil, out, err
	}
	results, err := runEach(ctx, f, cfg, refs, func(ctx context.Context, kc *kubeconfig.Context) (getFetch, error) {
		return f.getOne(ctx, kc, in)
	})
	if err != nil {
		return nil, out, err
	}

	var items []GetItem
	refused, ok := 0, 0
	for _, r := range results {
		switch {
		case errors.Is(r.Err, errKindNotAllowed) || errors.Is(r.Err, errSecrets):
			refused++
		case r.Err == nil:
			ok++
			if out.Resource == "" {
				out.Resource = r.Value.gr.String()
			}
			items = append(items, r.Value.items...)
			if r.Value.more {
				out.Warnings = append(out.Warnings, fmt.Sprintf("%s: more than %d %s; narrow with namespace, labelSelector or fieldSelector, or raise limit", r.Context, in.Limit, r.Value.gr))
			}
		}
	}
	if ok == 0 && refused > 0 {
		var why error
		for _, r := range results {
			if r.Err != nil && (errors.Is(r.Err, errKindNotAllowed) || errors.Is(r.Err, errSecrets)) {
				why = r.Err
				break
			}
		}
		return nil, out, fmt.Errorf("%w; allowed kinds: %s", why, strings.Join(allowedKindNames(f.allowKinds), ", "))
	}
	out.Errors = contextErrors(fleet.Failures(results))
	return nil, out, paginate(&out.Page, &out, items, offset, f.maxBytes, key, f.omit)
}

// getOne reads in.Kind from one context, never more than in.Limit objects.
func (f *fleetMCP) getOne(ctx context.Context, kc *kubeconfig.Context, in getArgs) (getFetch, error) {
	clients, err := k8s.New(kc)
	if err != nil {
		return getFetch{}, err
	}
	gvr, namespaced, err := k8s.ResolveGVR(clients.Discovery, in.Kind)
	if err != nil {
		return getFetch{}, err
	}
	gr := gvr.GroupResource()
	switch {
	case gr == secretsGR:
		return getFetch{}, errSecrets
	case !f.allowKinds[gr]:
		return getFetch{}, fmt.Errorf("%s: %w", gr, errKindNotAllowed)
	}
	out := getFetch{gr: gr}
	ns := ""
	if namespaced && !in.AllNamespaces {
		if ns = in.Namespace; ns == "" {
			if ns, err = kc.Namespace(); err != nil {
				return out, err
			}
		}
	}
	client := clients.Dynamic.Resource(gvr).Namespace(ns)
	add := func(u *unstructured.Unstructured) {
		redacted := redact(gr, u.Object)
		out.items = append(out.items, GetItem{Context: kc.Name(), Object: u.Object, Redacted: redacted})
	}

	// A namespaced name with allNamespaces has no single URL: it is a list
	// filtered by name, below.
	if in.Name != "" && (!namespaced || !in.AllNamespaces) {
		u, err := client.Get(ctx, in.Name, metav1.GetOptions{})
		switch {
		case apierrors.IsNotFound(err):
			// Absent from some clusters is normal for a fleet.
			return out, nil
		case err != nil:
			return out, fmt.Errorf("get %s/%s: %w", gr, in.Name, err)
		}
		add(u)
		return out, nil
	}
	opts := metav1.ListOptions{LabelSelector: in.LabelSelector, FieldSelector: in.FieldSelector, Limit: int64(in.Limit)}
	if in.Name != "" {
		opts.FieldSelector = joinSelectors(opts.FieldSelector, fields.OneTermEqualSelector("metadata.name", in.Name).String())
	}
	list, err := client.List(ctx, opts)
	if err != nil {
		return out, fmt.Errorf("list %s: %w", gr, err)
	}
	for i := range list.Items {
		add(&list.Items[i])
	}
	out.more = list.GetContinue() != ""
	return out, nil
}

func joinSelectors(a, b string) string {
	if a == "" {
		return b
	}
	return a + "," + b
}

// omit cuts an object too large for one page down to its identity.
func (f *fleetMCP) omit(it GetItem) GetItem {
	b, _ := json.Marshal(it.Object)
	id := map[string]any{"apiVersion": it.Object["apiVersion"], "kind": it.Object["kind"]}
	meta := map[string]any{}
	if m, ok := it.Object["metadata"].(map[string]any); ok {
		for _, k := range []string{"name", "namespace", "uid", "creationTimestamp"} {
			if v, ok := m[k]; ok {
				meta[k] = v
			}
		}
	}
	id["metadata"] = meta
	it.Object = id
	it.Omitted = fmt.Sprintf("object is %d bytes, over the %d byte result cap; read it with kubectl, or narrow the query", len(b), f.maxBytes)
	return it
}

const lastApplied = "kubectl.kubernetes.io/last-applied-configuration"

// redact strips what an agent must not see, or need not: managedFields,
// the last-applied annotation (a full copy of the object as applied,
// ConfigMap data and env values included), ConfigMap data, and the value
// of every container env var. It returns what it removed, managedFields
// aside.
func redact(gr schema.GroupResource, obj map[string]any) []string {
	var removed []string
	unstructured.RemoveNestedField(obj, "metadata", "managedFields")
	if ann, ok, _ := unstructured.NestedMap(obj, "metadata", "annotations"); ok {
		if _, has := ann[lastApplied]; has {
			delete(ann, lastApplied)
			_ = unstructured.SetNestedMap(obj, ann, "metadata", "annotations")
			removed = append(removed, "metadata.annotations."+lastApplied)
		}
	}
	if gr == (schema.GroupResource{Resource: "configmaps"}) {
		for _, field := range []string{"data", "binaryData"} {
			if _, ok := obj[field]; ok {
				delete(obj, field)
				removed = append(removed, field)
			}
		}
	}
	if redactEnv(obj) {
		removed = append(removed, "env values")
	}
	return removed
}

var containerLists = []string{"containers", "initContainers", "ephemeralContainers"}

// redactEnv replaces the value of every env var in any container list
// anywhere in v (a Pod's spec, a Deployment's template, a CronJob's job
// template), and reports whether it replaced any.
func redactEnv(v any) bool {
	changed := false
	switch t := v.(type) {
	case map[string]any:
		for k, child := range t {
			if list, ok := child.([]any); ok && slices.Contains(containerLists, k) {
				for _, c := range list {
					if cm, ok := c.(map[string]any); ok {
						changed = redactContainerEnv(cm) || changed
					}
				}
			}
			changed = redactEnv(child) || changed
		}
	case []any:
		for _, child := range t {
			changed = redactEnv(child) || changed
		}
	}
	return changed
}

func redactContainerEnv(c map[string]any) bool {
	env, ok := c["env"].([]any)
	if !ok {
		return false
	}
	changed := false
	for _, e := range env {
		if em, ok := e.(map[string]any); ok {
			if _, has := em["value"]; has {
				em["value"] = "(redacted)"
				changed = true
			}
		}
	}
	return changed
}
