package provider

import (
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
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

func TestSecurityFromModelIPAccessEnabled(t *testing.T) {
	var diags diag.Diagnostics
	ctx := context.Background()

	// Unset (unknown on create): the switch is not sent, so the facade keeps the
	// stored value; the deny list is always sent, as [] when not declared.
	m := &clusterSecurityModel{IPAccessControlEnabled: types.BoolUnknown(), DenyIPsOrCIDRs: types.SetNull(types.StringType)}
	if sec := securityFromModel(ctx, m, &diags); sec.IPAccessControl == nil || sec.IPAccessControl.Enabled != nil || sec.IPAccessControl.DenyIPsOrCIDRs == nil || len(sec.IPAccessControl.DenyIPsOrCIDRs) != 0 {
		t.Fatalf("unknown switch without rules must send only an empty deny list: %+v", sec.IPAccessControl)
	}

	// Set without rules: the switch is sent as given.
	m = &clusterSecurityModel{IPAccessControlEnabled: types.BoolValue(false)}
	sec := securityFromModel(ctx, m, &diags)
	if sec.IPAccessControl == nil || sec.IPAccessControl.Enabled == nil || *sec.IPAccessControl.Enabled {
		t.Fatalf("false switch must be sent: %+v", sec.IPAccessControl)
	}

	// Rules with the switch unknown: the section is built without a value.
	m = &clusterSecurityModel{IPAccessControlEnabled: types.BoolUnknown(), IPAccessControl: []ipPathRuleModel{{
		Path: types.StringValue("/admin"), Description: types.StringNull(), AllowedIPs: types.ListNull(types.StringType), AllowedCIDRs: types.ListNull(types.StringType),
	}}}
	sec = securityFromModel(ctx, m, &diags)
	if sec.IPAccessControl == nil || sec.IPAccessControl.Enabled != nil || len(sec.IPAccessControl.PathRules) != 1 {
		t.Fatalf("rules with unset switch: %+v", sec.IPAccessControl)
	}
}

func TestApplySecurityIPAccessEnabled(t *testing.T) {
	var diags diag.Diagnostics
	on := true
	m := &clusterSecurityModel{ClusterID: types.StringValue("c1")}
	applySecurityToModel(context.Background(), &skycloak.ClusterSecurity{IPAccessControl: &skycloak.IPAccessControl{Enabled: &on}}, m, &diags)
	if !m.IPAccessControlEnabled.ValueBool() {
		t.Fatalf("got %v", m.IPAccessControlEnabled)
	}
	// No stored section reads as off, never null, so refresh and import populate it.
	applySecurityToModel(context.Background(), &skycloak.ClusterSecurity{}, m, &diags)
	if m.IPAccessControlEnabled.IsNull() || m.IPAccessControlEnabled.ValueBool() {
		t.Fatalf("got %v", m.IPAccessControlEnabled)
	}
}

func TestSecurityFromModelSendsLoginProtection(t *testing.T) {
	ctx := context.Background()
	var diags diag.Diagnostics
	realms := types.SetValueMust(types.StringType, []attr.Value{types.StringValue("internal")})
	m := &clusterSecurityModel{RateLimiting: &rateLimitingModel{
		Enabled: types.BoolValue(true),
		LoginProtection: &loginProtectionModel{
			Enabled: types.BoolValue(true), FormRPM: types.Int64Value(30),
			AuthorizationRPM: types.Int64Unknown(), ExcludedRealms: realms,
		},
	}}
	lp := securityFromModel(ctx, m, &diags).RateLimiting.LoginProtection
	if lp == nil || !lp.Enabled || lp.FormRPM == nil || *lp.FormRPM != 30 {
		t.Fatalf("login protection: %+v", lp)
	}
	if lp.AuthorizationRPM != nil {
		t.Fatalf("unknown authorization_rpm must stay unset, got %v", *lp.AuthorizationRPM)
	}
	if len(lp.ExcludedRealms) != 1 || lp.ExcludedRealms[0] != "internal" {
		t.Fatalf("excluded realms: %v", lp.ExcludedRealms)
	}

	m.RateLimiting.LoginProtection.ExcludedRealms = types.SetValueMust(types.StringType, []attr.Value{})
	lp = securityFromModel(ctx, m, &diags).RateLimiting.LoginProtection
	if lp.ExcludedRealms == nil || len(lp.ExcludedRealms) != 0 {
		t.Fatalf("an empty set must be sent as an empty list, got %#v", lp.ExcludedRealms)
	}

	m.RateLimiting.LoginProtection = nil
	if securityFromModel(ctx, m, &diags).RateLimiting.LoginProtection != nil {
		t.Fatal("an omitted block must stay unset")
	}
	if diags.HasError() {
		t.Fatal(diags)
	}
}

func TestApplySecurityLoginProtection(t *testing.T) {
	ctx := context.Background()
	var diags diag.Diagnostics
	form := int64(20)
	sec := &skycloak.ClusterSecurity{RateLimiting: &skycloak.RateLimiting{
		Enabled:         true,
		LoginProtection: &skycloak.LoginProtection{Enabled: true, FormRPM: &form, ExcludedRealms: []string{"internal"}},
	}}

	// Managed: the stored values are read back, a limit the server leaves out stays null.
	m := &clusterSecurityModel{ClusterID: types.StringValue("c1"), RateLimiting: &rateLimitingModel{
		Enabled:         types.BoolValue(true),
		LoginProtection: &loginProtectionModel{Enabled: types.BoolValue(true)},
	}}
	applySecurityToModel(ctx, sec, m, &diags)
	lp := m.RateLimiting.LoginProtection
	if lp == nil || !lp.Enabled.ValueBool() || lp.FormRPM.ValueInt64() != 20 || !lp.AuthorizationRPM.IsNull() {
		t.Fatalf("managed block: %+v", lp)
	}
	if len(lp.ExcludedRealms.Elements()) != 1 {
		t.Fatalf("excluded realms: %v", lp.ExcludedRealms)
	}

	// An empty list in the configuration stays empty, not null.
	sec.RateLimiting.LoginProtection.ExcludedRealms = nil
	m.RateLimiting.LoginProtection.ExcludedRealms = types.SetValueMust(types.StringType, []attr.Value{})
	applySecurityToModel(ctx, sec, m, &diags)
	if got := m.RateLimiting.LoginProtection.ExcludedRealms; got.IsNull() || len(got.Elements()) != 0 {
		t.Fatalf("empty set must stay empty, got %v", got)
	}
	m.RateLimiting.LoginProtection.ExcludedRealms = types.SetNull(types.StringType)
	applySecurityToModel(ctx, sec, m, &diags)
	if !m.RateLimiting.LoginProtection.ExcludedRealms.IsNull() {
		t.Fatal("unset excluded_realms must stay null")
	}

	// Not managed: a stored setting never surfaces.
	m2 := &clusterSecurityModel{ClusterID: types.StringValue("c1"), RateLimiting: &rateLimitingModel{Enabled: types.BoolValue(true)}}
	applySecurityToModel(ctx, sec, m2, &diags)
	if m2.RateLimiting.LoginProtection != nil {
		t.Fatalf("unmanaged block must stay out of state, got %+v", m2.RateLimiting.LoginProtection)
	}
	if diags.HasError() {
		t.Fatal(diags)
	}
}

func TestWAFExclusionsRoundTrip(t *testing.T) {
	ctx := context.Background()
	var diags diag.Diagnostics
	list := func(v ...string) types.List { return sliceToStringListForTest(t, v...) }
	m := &clusterSecurityModel{WAF: &wafModel{
		Enabled: types.BoolValue(true), Mode: types.StringValue("block"), Preset: types.StringValue("full_crs"), ParanoiaLevel: types.Int64Value(1),
		ExclusionPaths:         list("/realms/*/protocol/openid-connect/auth"),
		ExclusionPathMatchType: types.StringValue("pattern"),
		RuleExclusions: []wafRuleExclusionModel{{
			RuleIDs: list("942100"), Paths: types.ListNull(types.StringType), MatchType: types.StringValue("prefix"),
		}},
		TargetExclusions: []wafTargetExclusionModel{{
			RuleIDs: list("931100", "931120"), Target: types.StringValue("ARGS"), Name: types.StringValue("redirect_uri"),
			Paths: list("/realms/*/protocol/openid-connect/token"), MatchType: types.StringValue("pattern"),
		}},
	}}
	sec := securityFromModel(ctx, m, &diags)
	w := sec.WAF
	if w.ExclusionPathMatchType != "pattern" || w.RuleExclusions[0].MatchType != "prefix" {
		t.Fatalf("match types: %+v", w)
	}
	te := w.TargetExclusions
	if len(te) != 1 || te[0].Target != "ARGS" || te[0].Name != "redirect_uri" || len(te[0].RuleIDs) != 2 || te[0].MatchType != "pattern" || len(te[0].Paths) != 1 {
		t.Fatalf("target exclusions: %+v", te)
	}

	// Reading back keeps the same values; a stored exclusion with no match type reads as prefix.
	w.RuleExclusions[0].MatchType = ""
	back := &clusterSecurityModel{ClusterID: types.StringValue("c1"), WAF: &wafModel{}}
	applySecurityToModel(ctx, sec, back, &diags)
	if back.WAF.ExclusionPathMatchType.ValueString() != "pattern" || back.WAF.RuleExclusions[0].MatchType.ValueString() != "prefix" {
		t.Fatalf("read back match types: %+v", back.WAF)
	}
	got := back.WAF.TargetExclusions
	if len(got) != 1 || got[0].Name.ValueString() != "redirect_uri" || got[0].Target.ValueString() != "ARGS" || len(got[0].RuleIDs.Elements()) != 2 {
		t.Fatalf("read back target exclusions: %+v", got)
	}
	if diags.HasError() {
		t.Fatal(diags)
	}
}
