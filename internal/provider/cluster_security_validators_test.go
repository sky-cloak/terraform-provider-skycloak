package provider

import (
	"context"
	"strings"
	"testing"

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
