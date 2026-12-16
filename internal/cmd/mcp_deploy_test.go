package cmd

import (
	"os"
	"testing"

	corev1 "k8s.io/api/core/v1"
	netv1 "k8s.io/api/networking/v1"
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
