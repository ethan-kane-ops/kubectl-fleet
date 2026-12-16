package cmd

import (
	"os"
	"slices"
	"testing"

	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/yaml"
)

// podsLog is the one subresource the reader role grants, for fleet_logs.
var podsLog = schema.GroupResource{Resource: "pods/log"}

// TestReaderClusterRoleMatchesAllowlist keeps the shipped ClusterRole and
// fleet_get's allowlist in step: read-only verbs, no Secrets, a rule for
// every allowlisted kind, and get alone on pods/log.
func TestReaderClusterRoleMatchesAllowlist(t *testing.T) {
	b, err := os.ReadFile("../../deploy/fleet-reader/clusterrole.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var role rbacv1.ClusterRole
	if err := yaml.UnmarshalStrict(b, &role); err != nil {
		t.Fatal(err)
	}
	granted := map[schema.GroupResource]bool{}
	for _, r := range role.Rules {
		if len(r.NonResourceURLs) > 0 || len(r.ResourceNames) > 0 {
			t.Errorf("rule %+v: only plain resource rules expected", r)
		}
		for _, v := range r.Verbs {
			if !slices.Contains([]string{"get", "list", "watch"}, v) {
				t.Errorf("rule %+v grants %q", r, v)
			}
		}
		for _, g := range r.APIGroups {
			for _, res := range r.Resources {
				gr := schema.GroupResource{Group: g, Resource: res}
				if gr == secretsGR || g == "*" || res == "*" {
					t.Errorf("rule grants %s", gr)
				}
				if gr == podsLog && !slices.Equal(r.Verbs, []string{"get"}) {
					t.Errorf("pods/log: verbs %v, want get alone", r.Verbs)
				}
				granted[gr] = true
			}
		}
	}
	allow, err := parseAllowKinds(nil)
	if err != nil {
		t.Fatal(err)
	}
	for gr := range allow {
		if !granted[gr] {
			t.Errorf("allowlisted %s has no rule", gr)
		}
	}
	if !granted[podsLog] {
		t.Error("fleet_logs needs get on pods/log")
	}
	for gr := range granted {
		if !allow[gr] && gr != podsLog {
			t.Errorf("rule grants %s, which fleet_get does not serve", gr)
		}
	}
}
