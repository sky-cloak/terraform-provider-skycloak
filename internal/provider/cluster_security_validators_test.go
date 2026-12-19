package provider

import (
	"context"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/defaults"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

func rateLimitingAttributes(t *testing.T) map[string]schema.Attribute {
	t.Helper()
	var resp resource.SchemaResponse
	NewClusterSecurityResource().Schema(context.Background(), resource.SchemaRequest{}, &resp)
	rl, ok := resp.Schema.Attributes["rate_limiting"].(schema.SingleNestedAttribute)
	if !ok {
		t.Fatal("rate_limiting is not a nested attribute")
	}
	return rl.Attributes
}

func TestPerIPRPMValidator(t *testing.T) {
	attr := rateLimitingAttributes(t)["per_ip_rpm"].(schema.Int64Attribute)
	for _, tc := range []struct {
		v    int64
		fail bool
	}{{0, false}, {60, false}, {120, false}, {1, true}, {30, true}, {59, true}, {-1, true}} {
		var failed bool
		for _, v := range attr.Validators {
			resp := &validator.Int64Response{}
			v.ValidateInt64(context.Background(), validator.Int64Request{Path: path.Root("per_ip_rpm"), ConfigValue: types.Int64Value(tc.v)}, resp)
			failed = failed || resp.Diagnostics.HasError()
		}
		if failed != tc.fail {
			t.Errorf("per_ip_rpm %d: rejected = %v, want %v", tc.v, failed, tc.fail)
		}
	}
}

func TestEndpointLimitScopeValidatorAndDefault(t *testing.T) {
	list := rateLimitingAttributes(t)["endpoint_limits"].(schema.ListNestedAttribute)
	attr := list.NestedObject.Attributes["scope"].(schema.StringAttribute)
	for _, tc := range []struct {
		v    string
		fail bool
	}{{"per_ip", false}, {"shared", false}, {"global", true}, {"", true}, {"PER_IP", true}} {
		var failed bool
		for _, v := range attr.Validators {
			resp := &validator.StringResponse{}
			v.ValidateString(context.Background(), validator.StringRequest{Path: path.Root("scope"), ConfigValue: types.StringValue(tc.v)}, resp)
			failed = failed || resp.Diagnostics.HasError()
		}
		if failed != tc.fail {
			t.Errorf("scope %q: rejected = %v, want %v", tc.v, failed, tc.fail)
		}
	}

	if !attr.Optional || !attr.Computed || attr.Default == nil {
		t.Fatal("scope must be optional with a default")
	}
	var def defaults.StringResponse
	attr.Default.DefaultString(context.Background(), defaults.StringRequest{Path: path.Root("scope")}, &def)
	if def.PlanValue.ValueString() != "per_ip" {
		t.Fatalf("default scope = %q, want per_ip", def.PlanValue.ValueString())
	}
}

func securityConfig(t *testing.T, enabled tftypes.Value, rules tftypes.Value) (resource.SchemaResponse, tfsdk.Config) {
	t.Helper()
	r := &clusterSecurityResource{}
	var sr resource.SchemaResponse
	r.Schema(context.Background(), resource.SchemaRequest{}, &sr)
	typ := sr.Schema.Type().TerraformType(context.Background()).(tftypes.Object)
	vals := map[string]tftypes.Value{}
	for name, at := range typ.AttributeTypes {
		vals[name] = tftypes.NewValue(at, nil)
	}
	vals["ip_access_control_enabled"] = enabled
	vals["ip_access_control"] = rules
	return sr, tfsdk.Config{Schema: sr.Schema, Raw: tftypes.NewValue(typ, vals)}
}

func ruleList(t *testing.T, n int) tftypes.Value {
	t.Helper()
	r := &clusterSecurityResource{}
	var sr resource.SchemaResponse
	r.Schema(context.Background(), resource.SchemaRequest{}, &sr)
	typ := sr.Schema.Type().TerraformType(context.Background()).(tftypes.Object).AttributeTypes["ip_access_control"]
	elem := typ.(tftypes.List).ElementType
	var items []tftypes.Value
	for i := 0; i < n; i++ {
		vals := map[string]tftypes.Value{}
		for name, at := range elem.(tftypes.Object).AttributeTypes {
			vals[name] = tftypes.NewValue(at, nil)
		}
		vals["path"] = tftypes.NewValue(tftypes.String, "/admin")
		items = append(items, tftypes.NewValue(elem, vals))
	}
	return tftypes.NewValue(typ, items)
}

func TestIPAccessEnabledFalseWithPathRulesFailsAtPlan(t *testing.T) {
	ctx := context.Background()
	boolT := tftypes.Bool
	cases := []struct {
		name    string
		enabled tftypes.Value
		rules   int
		wantErr bool
	}{
		{"false with rules", tftypes.NewValue(boolT, false), 1, true},
		{"false without rules", tftypes.NewValue(boolT, false), 0, false},
		{"true with rules", tftypes.NewValue(boolT, true), 1, false},
		{"unset with rules", tftypes.NewValue(boolT, nil), 1, false},
		{"unknown with rules", tftypes.NewValue(boolT, tftypes.UnknownValue), 1, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rules := ruleList(t, tc.rules)
			_, cfg := securityConfig(t, tc.enabled, rules)
			var resp resource.ValidateConfigResponse
			(&clusterSecurityResource{}).ValidateConfig(ctx, resource.ValidateConfigRequest{Config: cfg}, &resp)
			if got := resp.Diagnostics.HasError(); got != tc.wantErr {
				t.Fatalf("error = %v, want %v: %v", got, tc.wantErr, resp.Diagnostics)
			}
			if tc.wantErr && !strings.Contains(resp.Diagnostics.Errors()[0].Summary(), "Path rules require IP access control to be on") {
				t.Fatalf("message: %v", resp.Diagnostics)
			}
		})
	}
}

func TestModifyPlanTurnsOnWithPathRules(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name    string
		config  tftypes.Value
		rules   int
		want    tftypes.Value
		changed bool
	}{
		{"unset with rules", tftypes.NewValue(tftypes.Bool, nil), 1, tftypes.NewValue(tftypes.Bool, true), true},
		{"unset without rules", tftypes.NewValue(tftypes.Bool, nil), 0, tftypes.NewValue(tftypes.Bool, tftypes.UnknownValue), false},
		{"set false", tftypes.NewValue(tftypes.Bool, false), 0, tftypes.NewValue(tftypes.Bool, tftypes.UnknownValue), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rules := ruleList(t, tc.rules)
			sr, cfg := securityConfig(t, tc.config, rules)
			plan := tfsdk.Plan{Schema: sr.Schema, Raw: cfg.Raw.Copy()}
			if err := plan.SetAttribute(ctx, path.Root("ip_access_control_enabled"), types.BoolUnknown()); err != nil {
				t.Fatal(err)
			}
			resp := resource.ModifyPlanResponse{Plan: plan}
			(&clusterSecurityResource{}).ModifyPlan(ctx, resource.ModifyPlanRequest{Config: cfg, Plan: plan}, &resp)
			var got types.Bool
			resp.Plan.GetAttribute(ctx, path.Root("ip_access_control_enabled"), &got)
			if tc.changed && (got.IsUnknown() || !got.ValueBool()) {
				t.Fatalf("got %v", got)
			}
			if !tc.changed && !got.IsUnknown() {
				t.Fatalf("got %v", got)
			}
		})
	}
}

func TestModifyPlanUnknownRulesMarkSwitchUnknown(t *testing.T) {
	ctx := context.Background()
	_, probe := securityConfig(t, tftypes.NewValue(tftypes.Bool, nil), ruleList(t, 0))
	listType := probe.Raw.Type().(tftypes.Object).AttributeTypes["ip_access_control"]
	sr, cfg := securityConfig(t, tftypes.NewValue(tftypes.Bool, nil), tftypes.NewValue(listType, tftypes.UnknownValue))
	plan := tfsdk.Plan{Schema: sr.Schema, Raw: cfg.Raw.Copy()}
	// The stored value the plan carried over from state.
	if diags := plan.SetAttribute(ctx, path.Root("ip_access_control_enabled"), types.BoolValue(false)); diags != nil && diags.HasError() {
		t.Fatal(diags)
	}
	resp := resource.ModifyPlanResponse{Plan: plan}
	(&clusterSecurityResource{}).ModifyPlan(ctx, resource.ModifyPlanRequest{Config: cfg, Plan: plan}, &resp)
	var got types.Bool
	resp.Plan.GetAttribute(ctx, path.Root("ip_access_control_enabled"), &got)
	if !got.IsUnknown() {
		t.Fatalf("switch must be unknown while the rules are unknown, got %v", got)
	}
}

func wafAttributes(t *testing.T) map[string]schema.Attribute {
	t.Helper()
	var resp resource.SchemaResponse
	NewClusterSecurityResource().Schema(context.Background(), resource.SchemaRequest{}, &resp)
	w, ok := resp.Schema.Attributes["waf"].(schema.SingleNestedAttribute)
	if !ok {
		t.Fatal("waf is not a nested attribute")
	}
	return w.Attributes
}

func rejectedString(attr schema.StringAttribute, v string) bool {
	failed := false
	for _, val := range attr.Validators {
		resp := &validator.StringResponse{}
		val.ValidateString(context.Background(), validator.StringRequest{Path: path.Root("x"), ConfigValue: types.StringValue(v)}, resp)
		failed = failed || resp.Diagnostics.HasError()
	}
	return failed
}

func TestWAFMatchTypeValidatorAndDefault(t *testing.T) {
	attrs := wafAttributes(t)
	targets := attrs["target_exclusions"].(schema.ListNestedAttribute).NestedObject.Attributes
	rules := attrs["rule_exclusions"].(schema.ListNestedAttribute).NestedObject.Attributes
	for name, a := range map[string]schema.StringAttribute{
		"exclusion_path_match_type": attrs["exclusion_path_match_type"].(schema.StringAttribute),
		"rule match_type":           rules["match_type"].(schema.StringAttribute),
		"target match_type":         targets["match_type"].(schema.StringAttribute),
	} {
		for _, tc := range []struct {
			v    string
			fail bool
		}{{"prefix", false}, {"pattern", false}, {"regex", true}, {"", true}, {"Pattern", true}} {
			if got := rejectedString(a, tc.v); got != tc.fail {
				t.Errorf("%s %q: rejected = %v, want %v", name, tc.v, got, tc.fail)
			}
		}
		var def defaults.StringResponse
		a.Default.DefaultString(context.Background(), defaults.StringRequest{Path: path.Root("x")}, &def)
		if !a.Optional || !a.Computed || def.PlanValue.ValueString() != "prefix" {
			t.Errorf("%s must be optional with the default prefix", name)
		}
	}
}

func TestWAFTargetExclusionValidators(t *testing.T) {
	attrs := wafAttributes(t)["target_exclusions"].(schema.ListNestedAttribute).NestedObject.Attributes
	target := attrs["target"].(schema.StringAttribute)
	for _, tc := range []struct {
		v    string
		fail bool
	}{{"ARGS", false}, {"ARGS_GET", false}, {"ARGS_POST", false}, {"REQUEST_COOKIES", false}, {"REQUEST_COOKIES_NAMES", false}, {"REQUEST_HEADERS", false}, {"args", true}, {"XML", true}, {"", true}} {
		if got := rejectedString(target, tc.v); got != tc.fail {
			t.Errorf("target %q: rejected = %v, want %v", tc.v, got, tc.fail)
		}
	}
	for _, n := range []int{0, 1, 500, 501} {
		if got := rejectedString(attrs["name"].(schema.StringAttribute), strings.Repeat("a", n)); got != (n < 1 || n > 500) {
			t.Errorf("name length %d: rejected = %v", n, got)
		}
	}

	ids := attrs["rule_ids"].(schema.ListAttribute)
	for _, tc := range []struct {
		v    []string
		fail bool
	}{{[]string{"942100"}, false}, {[]string{"931100", "931120"}, false}, {[]string{}, true}, {[]string{"942100-942200"}, true}, {[]string{"abc"}, true}, {[]string{""}, true}} {
		failed := false
		for _, val := range ids.Validators {
			l, _ := types.ListValueFrom(context.Background(), types.StringType, tc.v)
			resp := &validator.ListResponse{}
			val.ValidateList(context.Background(), validator.ListRequest{Path: path.Root("rule_ids"), ConfigValue: l}, resp)
			failed = failed || resp.Diagnostics.HasError()
		}
		if failed != tc.fail {
			t.Errorf("rule_ids %v: rejected = %v, want %v", tc.v, failed, tc.fail)
		}
	}
}

func TestWAFExclusionPathsAtPlan(t *testing.T) {
	ctx := context.Background()
	r := &clusterSecurityResource{}
	var sr resource.SchemaResponse
	r.Schema(ctx, resource.SchemaRequest{}, &sr)
	pattern := types.StringValue("pattern")
	for _, tc := range []struct {
		name      string
		matchType types.String
		value     types.String
		want      string
	}{
		{"empty", pattern, types.StringValue(""), "empty"},
		{"blank", pattern, types.StringValue(" "), "empty"},
		{"relative", pattern, types.StringValue("app/*"), "start with /"},
		{"question mark", pattern, types.StringValue("/app/?"), "wildcard"},
		{"character class", pattern, types.StringValue("/app/[ab]"), "wildcard"},
		{"double star", pattern, types.StringValue("/app/**"), "**"},
		{"escape", pattern, types.StringValue("/app/%20"), "Percent escapes"},
		{"space", pattern, types.StringValue("/app/my file"), "URL path characters"},
		{"non-ASCII", pattern, types.StringValue("/app/café"), "URL path characters"},
		{"valid", pattern, types.StringValue("/app/*/item-*.json"), ""},
		{"prefix", types.StringValue("prefix"), types.StringValue("/app/%20"), ""},
		{"default", types.StringNull(), types.StringValue("/app/%20"), ""},
		{"unknown match type", types.StringUnknown(), types.StringValue(""), ""},
		{"unknown path", pattern, types.StringUnknown(), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			paths, diags := types.ListValueFrom(ctx, types.StringType, []types.String{types.StringUnknown(), tc.value})
			if diags.HasError() {
				t.Fatal(diags)
			}
			ids := types.ListNull(types.StringType)
			state := tfsdk.State{Schema: sr.Schema}
			if diags := state.Set(ctx, &clusterSecurityModel{
				DenyIPsOrCIDRs: types.SetNull(types.StringType),
				WAF: &wafModel{
					ExclusionPaths: paths, ExclusionPathMatchType: tc.matchType,
					RuleExclusions:   []wafRuleExclusionModel{{RuleIDs: ids, Paths: paths, MatchType: tc.matchType}},
					TargetExclusions: []wafTargetExclusionModel{{RuleIDs: ids, Paths: paths, MatchType: tc.matchType}},
				},
			}); diags.HasError() {
				t.Fatal(diags)
			}
			var resp resource.ValidateConfigResponse
			r.ValidateConfig(ctx, resource.ValidateConfigRequest{Config: tfsdk.Config{Schema: sr.Schema, Raw: state.Raw}}, &resp)
			errs := resp.Diagnostics.Errors()
			if tc.want == "" {
				if len(errs) != 0 {
					t.Fatal(errs)
				}
				return
			}
			wantPaths := []string{"waf.exclusion_paths[1]", "waf.rule_exclusions[0].paths[1]", "waf.target_exclusions[0].paths[1]"}
			if len(errs) != len(wantPaths) {
				t.Fatalf("expected errors for all three path lists, got %v", errs)
			}
			for i, err := range errs {
				d, ok := err.(diag.DiagnosticWithPath)
				if !ok || d.Path().String() != wantPaths[i] || !strings.Contains(err.Detail(), tc.want) {
					t.Errorf("expected %q at %s, got %v", tc.want, wantPaths[i], err)
				}
			}
		})
	}
}
