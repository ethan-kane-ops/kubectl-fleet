package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	netv1 "k8s.io/api/networking/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"sigs.k8s.io/kustomize/api/krusty"
	"sigs.k8s.io/kustomize/kyaml/filesys"
	"sigs.k8s.io/yaml"
)

// TestNetworkPolicyAdmitsIstioAmbient: ztunnel delivers in-mesh traffic to
// the pod over HBONE on 15008, so the policy must admit it beside the MCP
// port, and nothing else.
func TestNetworkPolicyAdmitsIstioAmbient(t *testing.T) {
	b, err := os.ReadFile("../../deploy/mcp/networkpolicy.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var np netv1.NetworkPolicy
	if err := yaml.UnmarshalStrict(b, &np); err != nil {
		t.Fatal(err)
	}
	if len(np.Spec.PolicyTypes) != 1 || np.Spec.PolicyTypes[0] != netv1.PolicyTypeIngress {
		t.Errorf("policyTypes = %v, want Ingress alone", np.Spec.PolicyTypes)
	}
	if len(np.Spec.Ingress) != 1 {
		t.Fatalf("want one ingress rule, got %d", len(np.Spec.Ingress))
	}
	got := map[int]corev1.Protocol{}
	for _, p := range np.Spec.Ingress[0].Ports {
		if p.Port == nil || p.Port.IntValue() == 0 || p.EndPort != nil {
			t.Errorf("port %+v: want one numeric port", p)
			continue
		}
		proto := corev1.ProtocolTCP
		if p.Protocol != nil {
			proto = *p.Protocol
		}
		got[p.Port.IntValue()] = proto
	}
	want := map[int]corev1.Protocol{8080: corev1.ProtocolTCP, 15008: corev1.ProtocolTCP}
	if len(got) != len(want) || got[8080] != corev1.ProtocolTCP || got[15008] != corev1.ProtocolTCP {
		t.Errorf("ingress ports = %v, want %v (MCP and HBONE only)", got, want)
	}
}

// buildMCPKustomization renders deploy/mcp with its namespace: line set to
// ns (as shipped when ns is empty), in memory.
func buildMCPKustomization(t *testing.T, ns string) []byte {
	t.Helper()
	fs := filesys.MakeFsInMemory()
	files, err := filepath.Glob("../../deploy/mcp/*.yaml")
	if err != nil || len(files) == 0 {
		t.Fatalf("deploy/mcp manifests: %v %v", files, err)
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if ns != "" && filepath.Base(f) == "kustomization.yaml" {
			b = []byte(strings.Replace(string(b), "\nnamespace: kubectl-fleet\n", "\nnamespace: "+ns+"\n", 1))
			if !strings.Contains(string(b), "namespace: "+ns) {
				t.Fatalf("no namespace: line to override in %s", f)
			}
		}
		if err := fs.WriteFile("/mcp/"+filepath.Base(f), b); err != nil {
			t.Fatal(err)
		}
	}
	m, err := krusty.MakeKustomizer(krusty.MakeDefaultOptions()).Run(fs, "/mcp")
	if err != nil {
		t.Fatal(err)
	}
	y, err := m.AsYaml()
	if err != nil {
		t.Fatal(err)
	}
	return y
}

// TestKustomizeNamespaceReachesTokenReviewBinding: the namespace of the
// rendered ServiceAccount, Deployment and Service is the one the
// ClusterRoleBinding grants TokenReview to, whichever namespace: is set;
// otherwise TokenReview fails in the new namespace.
func TestKustomizeNamespaceReachesTokenReviewBinding(t *testing.T) {
	for _, ns := range []string{"", "agents-fleet"} {
		out := buildMCPKustomization(t, ns)
		want := ns
		if want == "" {
			want = "kubectl-fleet"
		}
		var found bool
		for _, doc := range strings.Split(string(out), "\n---\n") {
			var crb rbacv1.ClusterRoleBinding
			if err := yaml.Unmarshal([]byte(doc), &crb); err != nil || crb.Kind != "ClusterRoleBinding" {
				continue
			}
			found = true
			if len(crb.Subjects) != 1 || crb.Subjects[0].Kind != "ServiceAccount" || crb.Subjects[0].Name != "kubectl-fleet-mcp" || crb.Subjects[0].Namespace != want {
				t.Errorf("namespace %q: ClusterRoleBinding subjects = %+v, want kubectl-fleet-mcp in %s", ns, crb.Subjects, want)
			}
		}
		if !found {
			t.Errorf("namespace %q: no ClusterRoleBinding rendered", ns)
		}
		if !strings.Contains(string(out), "namespace: "+want) {
			t.Errorf("namespace %q: workloads not in %s:\n%s", ns, want, out)
		}
	}
}

// TestProbesKeepTheServerInRotation: both probes use /healthz, so no
// fleet-wide credential or cluster outage pulls the only replica out of the
// Service. /readyz is a signal for alerting, not a probe.
func TestProbesKeepTheServerInRotation(t *testing.T) {
	b, err := os.ReadFile("../../deploy/mcp/deployment.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var d appsv1.Deployment
	if err := yaml.UnmarshalStrict(b, &d); err != nil {
		t.Fatal(err)
	}
	c := d.Spec.Template.Spec.Containers[0]
	for name, p := range map[string]*corev1.Probe{"readinessProbe": c.ReadinessProbe, "livenessProbe": c.LivenessProbe} {
		if p == nil || p.HTTPGet == nil || p.HTTPGet.Path != "/healthz" {
			t.Errorf("%s = %+v, want an httpGet on /healthz", name, p)
		}
	}
}
