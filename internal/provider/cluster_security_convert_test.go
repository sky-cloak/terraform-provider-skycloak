package provider

import (
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/sky-cloak/terraform-provider-skycloak/internal/skycloak"
)

func TestSecurityFromModelSendsZeroPerIP(t *testing.T) {
	var diags diag.Diagnostics
	m := &clusterSecurityModel{RateLimiting: &rateLimitingModel{
		Enabled:  types.BoolValue(true),
		PerIPRPM: types.Int64Value(0),
		EndpointLimits: []endpointLimitModel{
			{Path: types.StringValue("/a"), RPM: types.Int64Value(10), Scope: types.StringValue("shared")},
		},
	}}
	sec := securityFromModel(context.Background(), m, &diags)
	rl := sec.RateLimiting
	if rl.PerIPRPM == nil || *rl.PerIPRPM != 0 {
		t.Fatalf("per_ip_rpm 0 must be sent as 0, got %v", rl.PerIPRPM)
	}
	if rl.EndpointLimits[0].Scope != "shared" {
		t.Fatalf("scope: %q", rl.EndpointLimits[0].Scope)
	}

	m.RateLimiting.PerIPRPM = types.Int64Null()
	if securityFromModel(context.Background(), m, &diags).RateLimiting.PerIPRPM != nil {
		t.Fatal("null per_ip_rpm must stay unset")
	}
}

func TestApplySecurityKeepsZeroPerIPWithoutDiff(t *testing.T) {
	var diags diag.Diagnostics
	m := &clusterSecurityModel{ClusterID: types.StringValue("c1"), RateLimiting: &rateLimitingModel{Enabled: types.BoolValue(true), PerIPRPM: types.Int64Value(0)}}
	// The API leaves per_ip_rpm out when the limit is off.
	sec := &skycloak.ClusterSecurity{RateLimiting: &skycloak.RateLimiting{Enabled: true, EndpointLimits: []skycloak.EndpointLimit{{Path: "/a", RPM: 10, Scope: "per_ip"}}}}
	applySecurityToModel(context.Background(), sec, m, &diags)
	if got := m.RateLimiting.PerIPRPM; got.IsNull() || got.ValueInt64() != 0 {
		t.Fatalf("configured 0 must stay 0, got %v", got)
	}
	if m.RateLimiting.EndpointLimits[0].Scope.ValueString() != "per_ip" {
		t.Fatalf("scope: %v", m.RateLimiting.EndpointLimits[0].Scope)
	}

	// Never configured: stays null.
	m2 := &clusterSecurityModel{ClusterID: types.StringValue("c1")}
	applySecurityToModel(context.Background(), sec, m2, &diags)
	if !m2.RateLimiting.PerIPRPM.IsNull() {
		t.Fatalf("unset per_ip_rpm must stay null, got %v", m2.RateLimiting.PerIPRPM)
	}

	// The API returns a value: it wins.
	v := int64(120)
	sec.RateLimiting.PerIPRPM = &v
	applySecurityToModel(context.Background(), sec, m, &diags)
	if m.RateLimiting.PerIPRPM.ValueInt64() != 120 {
		t.Fatalf("got %v", m.RateLimiting.PerIPRPM)
	}
}

func TestApplySecurityExplicitZeroPerIPWithNullPrior(t *testing.T) {
	var diags diag.Diagnostics
	zero := int64(0)
	sec := &skycloak.ClusterSecurity{RateLimiting: &skycloak.RateLimiting{Enabled: true, PerIPRPM: &zero}}

	// An imported resource has no prior value: an explicit 0 stays null.
	m := &clusterSecurityModel{ClusterID: types.StringValue("c1")}
	applySecurityToModel(context.Background(), sec, m, &diags)
	if !m.RateLimiting.PerIPRPM.IsNull() {
		t.Fatalf("explicit 0 with a null prior must stay null, got %v", m.RateLimiting.PerIPRPM)
	}

	// A prior null per_ip_rpm inside a configured block behaves the same.
	m = &clusterSecurityModel{ClusterID: types.StringValue("c1"), RateLimiting: &rateLimitingModel{Enabled: types.BoolValue(true), PerIPRPM: types.Int64Null()}}
	applySecurityToModel(context.Background(), sec, m, &diags)
	if !m.RateLimiting.PerIPRPM.IsNull() {
		t.Fatalf("got %v", m.RateLimiting.PerIPRPM)
	}
}
