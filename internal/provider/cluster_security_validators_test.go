package provider

import (
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/defaults"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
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
