package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	rschema "github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	tfresource "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"

	"github.com/sky-cloak/terraform-provider-skycloak/internal/skycloak"
)

const securityClusterID = "11111111-1111-4111-8111-111111111111"

// securityAPI is a stand-in for the security endpoint that keeps the stored
// IP access control section and records the last write.
type securityAPI struct {
	mu      sync.Mutex
	stored  map[string]any
	lastPUT map[string]any
}

func (a *securityAPI) server(t *testing.T) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		defer a.mu.Unlock()
		if r.Method != http.MethodGet {
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("body: %v", err)
			}
			a.lastPUT = body
			// An omitted trusted list keeps its stored value.
			previous, _ := a.stored["rate_limiting"].(map[string]any)
			rl, _ := body["rate_limiting"].(map[string]any)
			trusted, stored := previous["trusted_ips_or_cidrs"]
			if _, sent := rl["trusted_ips_or_cidrs"]; rl != nil && stored && !sent {
				body = maps.Clone(body)
				rl = maps.Clone(rl)
				rl["trusted_ips_or_cidrs"] = trusted
				body["rate_limiting"] = rl
			}
			a.stored = body
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(a.stored)
	}))
}

func (a *securityAPI) sentEnabled(t *testing.T) any {
	t.Helper()
	ip, ok := a.lastPUT["ip_access_control"].(map[string]any)
	if !ok {
		t.Fatalf("write has no ip_access_control: %v", a.lastPUT)
	}
	enabled, ok := ip["enabled"]
	if !ok {
		t.Fatalf("write must send enabled explicitly: %v", ip)
	}
	return enabled
}

func securityResourceState(t *testing.T, m clusterSecurityModel) tfsdk.State {
	t.Helper()
	if m.DenyIPsOrCIDRs.ElementType(context.Background()) == nil {
		m.DenyIPsOrCIDRs = types.SetNull(types.StringType)
	}
	if m.RateLimiting != nil && m.RateLimiting.TrustedIPsOrCIDRs.ElementType(context.Background()) == nil {
		m.RateLimiting.TrustedIPsOrCIDRs = types.SetNull(types.StringType)
	}
	var sr resource.SchemaResponse
	(&clusterSecurityResource{}).Schema(context.Background(), resource.SchemaRequest{}, &sr)
	state := tfsdk.State{Schema: sr.Schema, Raw: tftypes.NewValue(sr.Schema.Type().TerraformType(context.Background()), nil)}
	if diags := state.Set(context.Background(), m); diags.HasError() {
		t.Fatal(diags)
	}
	return state
}

func securityResourceModel(t *testing.T, state tfsdk.State) clusterSecurityModel {
	t.Helper()
	var m clusterSecurityModel
	if diags := state.Get(context.Background(), &m); diags.HasError() {
		t.Fatal(diags)
	}
	return m
}

// plannedSwitch applies the attribute's own plan modifiers the way the
// framework does for an unset computed attribute.
func plannedSwitch(t *testing.T, state types.Bool) types.Bool {
	t.Helper()
	var sr resource.SchemaResponse
	(&clusterSecurityResource{}).Schema(context.Background(), resource.SchemaRequest{}, &sr)
	mods := sr.Schema.Attributes["ip_access_control_enabled"].(interface {
		BoolPlanModifiers() []planmodifier.Bool
	}).BoolPlanModifiers()
	resp := &planmodifier.BoolResponse{PlanValue: types.BoolUnknown()}
	for _, mod := range mods {
		mod.PlanModifyBool(context.Background(), planmodifier.BoolRequest{
			ConfigValue: types.BoolNull(), PlanValue: resp.PlanValue, StateValue: state,
			State: tfsdk.State{Raw: tftypes.NewValue(tftypes.String, "present")},
		}, resp)
	}
	return resp.PlanValue
}

func TestClusterSecurityResourceIPAccessPlan(t *testing.T) {
	api := &securityAPI{stored: map[string]any{"ip_access_control": map[string]any{"enabled": false, "path_rules": []any{}}}}
	srv := api.server(t)
	defer srv.Close()

	const addr = "skycloak_cluster_security.test"
	config := func(rules string) string {
		return fmt.Sprintf(`
provider "skycloak" {
  endpoint = %q
  api_key = "test"
}

resource "skycloak_cluster_security" "test" {
  cluster_id = %q
  %s
}
`, srv.URL, securityClusterID, rules)
	}
	withoutRules := config("")
	withRules := config("ip_access_control = terraform_data.rules.output") + `
resource "terraform_data" "rules" {
  input = [{ path = "/admin", allowed_ips = ["192.0.2.10"] }]
}
`
	noChange := tfresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}}
	tfresource.UnitTest(t, tfresource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []tfresource.TestStep{
			{Config: withoutRules, Check: tfresource.TestCheckResourceAttr(addr, "ip_access_control_enabled", "false")},
			{Config: withoutRules, ConfigPlanChecks: noChange},
			{
				Config: withRules,
				ConfigPlanChecks: tfresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectUnknownValue(addr, tfjsonpath.New("ip_access_control_enabled")),
				}},
				Check: tfresource.TestCheckResourceAttr(addr, "ip_access_control_enabled", "true"),
			},
			{Config: withRules, ConfigPlanChecks: noChange},
		},
	})
}

func TestClusterSecurityResourceCreatePreservesStoredSwitch(t *testing.T) {
	ctx := context.Background()
	api := &securityAPI{stored: map[string]any{"ip_access_control": map[string]any{"enabled": true, "path_rules": []any{}}}}
	srv := api.server(t)
	defer srv.Close()
	r := &clusterSecurityResource{client: skycloak.New(srv.URL, "", "")}
	plan := clusterSecurityModel{
		ID: types.StringUnknown(), ClusterID: types.StringValue(securityClusterID), IPAccessControlEnabled: types.BoolUnknown(),
	}
	create := resource.CreateResponse{State: securityResourceState(t, clusterSecurityModel{})}
	r.Create(ctx, resource.CreateRequest{Plan: tfsdk.Plan(securityResourceState(t, plan))}, &create)
	if create.Diagnostics.HasError() {
		t.Fatal(create.Diagnostics)
	}
	got := securityResourceModel(t, create.State)
	if api.sentEnabled(t) != true || !got.IPAccessControlEnabled.Equal(types.BoolValue(true)) {
		t.Fatalf("expected stored switch on, write: %v, state: %v", api.lastPUT, got.IPAccessControlEnabled)
	}
}

func TestClusterSecurityResourceIPAccessSwitchLifecycle(t *testing.T) {
	ctx := context.Background()
	api := &securityAPI{stored: map[string]any{"ip_access_control": map[string]any{
		"enabled": true, "path_rules": []any{}, "deny_ips_or_cidrs": []any{"192.0.2.10"},
	}}}
	srv := api.server(t)
	defer srv.Close()
	r := &clusterSecurityResource{client: skycloak.New(srv.URL, "", "")}
	cluster := types.StringValue(securityClusterID)

	// Import then refresh populates the switch from the stored value.
	imported := resource.ImportStateResponse{State: securityResourceState(t, clusterSecurityModel{})}
	r.ImportState(ctx, resource.ImportStateRequest{ID: securityClusterID}, &imported)
	if imported.Diagnostics.HasError() {
		t.Fatal(imported.Diagnostics)
	}
	read := resource.ReadResponse{State: imported.State}
	r.Read(ctx, resource.ReadRequest{State: imported.State}, &read)
	if read.Diagnostics.HasError() {
		t.Fatal(read.Diagnostics)
	}
	got := securityResourceModel(t, read.State)
	if got.IPAccessControlEnabled.IsNull() || !got.IPAccessControlEnabled.ValueBool() {
		t.Fatalf("import must populate the switch as on: %v", got.IPAccessControlEnabled)
	}

	// An existing configuration that leaves the switch out plans no change
	// after refresh: the carried-over state value is the planned value.
	if planned := plannedSwitch(t, got.IPAccessControlEnabled); !planned.Equal(got.IPAccessControlEnabled) {
		t.Fatalf("unset switch must plan the stored value, got %v", planned)
	}

	// Update with the switch unset sends the stored value explicitly.
	update := func(plan clusterSecurityModel) clusterSecurityModel {
		t.Helper()
		resp := resource.UpdateResponse{State: read.State}
		r.Update(ctx, resource.UpdateRequest{Plan: tfsdk.Plan(securityResourceState(t, plan)), State: read.State}, &resp)
		if resp.Diagnostics.HasError() {
			t.Fatal(resp.Diagnostics)
		}
		return securityResourceModel(t, resp.State)
	}
	got = update(clusterSecurityModel{ID: got.ID, ClusterID: cluster, IPAccessControlEnabled: plannedSwitch(t, got.IPAccessControlEnabled)})
	if api.sentEnabled(t) != true || !got.IPAccessControlEnabled.ValueBool() {
		t.Fatalf("unset switch must send the stored on: %v", api.lastPUT)
	}

	// Change: set false, then set true again.
	got = update(clusterSecurityModel{ID: got.ID, ClusterID: cluster, IPAccessControlEnabled: types.BoolValue(false)})
	if api.sentEnabled(t) != false || got.IPAccessControlEnabled.ValueBool() {
		t.Fatalf("false must be sent and stored: %v", api.lastPUT)
	}
	// Stored off, unset: still sent explicitly as false, and plans no change.
	if planned := plannedSwitch(t, got.IPAccessControlEnabled); planned.ValueBool() {
		t.Fatalf("unset switch must plan the stored off, got %v", planned)
	}
	got = update(clusterSecurityModel{ID: got.ID, ClusterID: cluster, IPAccessControlEnabled: plannedSwitch(t, got.IPAccessControlEnabled)})
	if api.sentEnabled(t) != false {
		t.Fatalf("unset switch must send the stored off: %v", api.lastPUT)
	}
	got = update(clusterSecurityModel{ID: got.ID, ClusterID: cluster, IPAccessControlEnabled: types.BoolValue(true)})
	if api.sentEnabled(t) != true || !got.IPAccessControlEnabled.ValueBool() {
		t.Fatalf("true must be sent and stored: %v", api.lastPUT)
	}

	// A plan without the attribute clears the stored deny list with [].
	ip := api.lastPUT["ip_access_control"].(map[string]any)
	if deny, ok := ip["deny_ips_or_cidrs"].([]any); !ok || len(deny) != 0 {
		t.Fatalf("removed deny list must send []: %v", ip)
	}
	if !got.DenyIPsOrCIDRs.IsNull() {
		t.Fatalf("cleared deny list must read back as null: %v", got.DenyIPsOrCIDRs)
	}

	// Destroy turns the switch off and keeps the deny list.
	api.stored = map[string]any{"ip_access_control": map[string]any{
		"enabled": true, "path_rules": []any{}, "deny_ips_or_cidrs": []any{"192.0.2.10"},
	}}
	deleted := resource.DeleteResponse{State: read.State}
	r.Delete(ctx, resource.DeleteRequest{State: read.State}, &deleted)
	if deleted.Diagnostics.HasError() {
		t.Fatal(deleted.Diagnostics)
	}
	ip = api.lastPUT["ip_access_control"].(map[string]any)
	if ip["enabled"] != false {
		t.Fatalf("destroy must turn the switch off: %v", ip)
	}
	if deny, _ := ip["deny_ips_or_cidrs"].([]any); len(deny) != 1 || deny[0] != "192.0.2.10" {
		t.Fatalf("destroy must keep the deny list: %v", ip)
	}
}

func TestClusterSecurityResourceCreateWithPathRulesTurnsOn(t *testing.T) {
	ctx := context.Background()
	api := &securityAPI{stored: map[string]any{"ip_access_control": map[string]any{"enabled": false, "path_rules": []any{}}}}
	srv := api.server(t)
	defer srv.Close()
	r := &clusterSecurityResource{client: skycloak.New(srv.URL, "", "")}
	plan := clusterSecurityModel{
		ID: types.StringUnknown(), ClusterID: types.StringValue(securityClusterID), IPAccessControlEnabled: types.BoolValue(true),
		IPAccessControl: []ipPathRuleModel{{
			Path: types.StringValue("/admin"), Description: types.StringNull(),
			AllowedIPs: types.ListNull(types.StringType), AllowedCIDRs: sliceToStringListForTest(t, "203.0.113.0/24"),
		}},
	}
	create := resource.CreateResponse{State: securityResourceState(t, clusterSecurityModel{})}
	r.Create(ctx, resource.CreateRequest{Plan: tfsdk.Plan(securityResourceState(t, plan))}, &create)
	if create.Diagnostics.HasError() {
		t.Fatal(create.Diagnostics)
	}
	if api.sentEnabled(t) != true {
		t.Fatalf("write: %v", api.lastPUT)
	}
	got := securityResourceModel(t, create.State)
	if !got.IPAccessControlEnabled.ValueBool() || len(got.IPAccessControl) != 1 {
		t.Fatalf("state: %+v", got)
	}
}

func sliceToStringListForTest(t *testing.T, v ...string) types.List {
	t.Helper()
	elems := make([]types.String, 0, len(v))
	for _, s := range v {
		elems = append(elems, types.StringValue(s))
	}
	l, d := types.ListValueFrom(context.Background(), types.StringType, elems)
	if d.HasError() {
		t.Fatal(d)
	}
	return l
}

func TestClusterSecurityResourceLoginProtection(t *testing.T) {
	ctx := context.Background()
	api := &securityAPI{stored: map[string]any{
		"ip_access_control": map[string]any{"enabled": false, "path_rules": []any{}},
		"rate_limiting": map[string]any{
			"enabled": true, "global_rpm": 600,
			"login_protection": map[string]any{
				"enabled": true, "form_rpm": 30, "authorization_rpm": 200, "excluded_realms": []any{"internal"},
			},
		},
	}}
	srv := api.server(t)
	defer srv.Close()
	r := &clusterSecurityResource{client: skycloak.New(srv.URL, "", "")}

	// Import then refresh leaves an unmanaged block out of state, so the first
	// plan after an import shows no change.
	imported := resource.ImportStateResponse{State: securityResourceState(t, clusterSecurityModel{})}
	r.ImportState(ctx, resource.ImportStateRequest{ID: securityClusterID}, &imported)
	if imported.Diagnostics.HasError() {
		t.Fatal(imported.Diagnostics)
	}
	read := resource.ReadResponse{State: imported.State}
	r.Read(ctx, resource.ReadRequest{State: imported.State}, &read)
	if read.Diagnostics.HasError() {
		t.Fatal(read.Diagnostics)
	}
	got := securityResourceModel(t, read.State)
	if lp := got.RateLimiting.LoginProtection; lp != nil {
		t.Fatalf("import must not read an unmanaged login_protection: %+v", lp)
	}

	// A configuration that manages the block but leaves out the limits and the
	// realm list plans them as unknown; apply leaves them out of the write so the
	// stored values are kept.
	plan := clusterSecurityModel{
		ID: got.ID, ClusterID: types.StringValue(securityClusterID), IPAccessControlEnabled: types.BoolValue(false),
		DenyIPsOrCIDRs: types.SetNull(types.StringType),
		RateLimiting: &rateLimitingModel{
			Enabled: types.BoolValue(true), GlobalRPM: types.Int64Value(600), PerIPRPM: types.Int64Null(),
			LoginProtection: &loginProtectionModel{
				Enabled: types.BoolValue(true), FormRPM: types.Int64Unknown(), AuthorizationRPM: types.Int64Unknown(),
				ExcludedRealms: types.SetUnknown(types.StringType),
			},
		},
	}
	update := resource.UpdateResponse{State: read.State}
	r.Update(ctx, resource.UpdateRequest{Plan: tfsdk.Plan(securityResourceState(t, plan)), State: read.State}, &update)
	if update.Diagnostics.HasError() {
		t.Fatal(update.Diagnostics)
	}
	sent := api.lastPUT["rate_limiting"].(map[string]any)["login_protection"].(map[string]any)
	if _, ok := sent["excluded_realms"]; ok {
		t.Fatalf("an unset realm list must not be sent: %v", sent)
	}
	for _, k := range []string{"form_rpm", "authorization_rpm"} {
		if _, ok := sent[k]; ok {
			t.Fatalf("an unset %s must not be sent: %v", k, sent)
		}
	}
}

// A change to an unrelated attribute must not make the two Login protection
// limits unknown in the plan.
func TestLoginProtectionLimitsKeepStateWhenUnrelatedChange(t *testing.T) {
	ctx := context.Background()
	var sr resource.SchemaResponse
	(&clusterSecurityResource{}).Schema(ctx, resource.SchemaRequest{}, &sr)
	rl := sr.Schema.Attributes["rate_limiting"].(rschema.SingleNestedAttribute)
	lp := rl.Attributes["login_protection"].(rschema.SingleNestedAttribute).Attributes
	for _, name := range []string{"form_rpm", "authorization_rpm"} {
		mods := lp[name].(interface {
			Int64PlanModifiers() []planmodifier.Int64
		}).Int64PlanModifiers()
		resp := &planmodifier.Int64Response{PlanValue: types.Int64Unknown()}
		for _, mod := range mods {
			mod.PlanModifyInt64(ctx, planmodifier.Int64Request{
				ConfigValue: types.Int64Null(), PlanValue: resp.PlanValue, StateValue: types.Int64Value(30),
				State: tfsdk.State{Raw: tftypes.NewValue(tftypes.String, "present")},
			}, resp)
		}
		if resp.PlanValue.IsUnknown() || resp.PlanValue.ValueInt64() != 30 {
			t.Fatalf("%s must carry the state value, got %v", name, resp.PlanValue)
		}
	}
}

func TestClusterSecurityLoginProtectionImportAndPlan(t *testing.T) {
	stored := func() map[string]any {
		return map[string]any{
			"ip_access_control": map[string]any{"enabled": false, "path_rules": []any{}},
			"rate_limiting": map[string]any{
				"enabled": true, "global_rpm": 600,
				"login_protection": map[string]any{
					"enabled": true, "form_rpm": 30, "authorization_rpm": 200, "excluded_realms": []any{"internal"},
				},
			},
		}
	}
	config := func(url, loginProtection string, globalRPM int) string {
		return fmt.Sprintf(`
provider "skycloak" {
  endpoint = %q
  api_key = "test"
}

resource "skycloak_cluster_security" "test" {
  cluster_id = %q
  rate_limiting = {
    enabled    = true
    global_rpm = %d
    %s
  }
}
`, url, securityClusterID, globalRPM, loginProtection)
	}
	const addr = "skycloak_cluster_security.test"
	block := `login_protection = {
      enabled           = true
      form_rpm          = 30
      authorization_rpm = 200
      excluded_realms   = ["internal"]
    }`

	t.Run("import without the block in configuration", func(t *testing.T) {
		api := &securityAPI{stored: stored()}
		srv := api.server(t)
		defer srv.Close()
		unmanaged := config(srv.URL, "", 600)
		tfresource.UnitTest(t, tfresource.TestCase{
			ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
			Steps: []tfresource.TestStep{
				{
					Config:             unmanaged,
					ResourceName:       addr,
					ImportState:        true,
					ImportStateId:      securityClusterID,
					ImportStatePersist: true,
				},
				{
					Config: unmanaged,
					ConfigPlanChecks: tfresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
						plancheck.ExpectEmptyPlan(),
					}},
					PlanOnly: true,
				},
			},
		})
	})

	t.Run("managed block reads every field and shows no drift", func(t *testing.T) {
		api := &securityAPI{stored: stored()}
		srv := api.server(t)
		defer srv.Close()
		noChange := tfresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}}
		lp := tfjsonpath.New("rate_limiting").AtMapKey("login_protection")
		tfresource.UnitTest(t, tfresource.TestCase{
			ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
			Steps: []tfresource.TestStep{
				{
					Config: config(srv.URL, block, 600),
					Check: tfresource.ComposeAggregateTestCheckFunc(
						tfresource.TestCheckResourceAttr(addr, "rate_limiting.login_protection.enabled", "true"),
						tfresource.TestCheckResourceAttr(addr, "rate_limiting.login_protection.form_rpm", "30"),
						tfresource.TestCheckResourceAttr(addr, "rate_limiting.login_protection.authorization_rpm", "200"),
						tfresource.TestCheckResourceAttr(addr, "rate_limiting.login_protection.excluded_realms.#", "1"),
					),
				},
				{Config: config(srv.URL, block, 600), ConfigPlanChecks: noChange},
				{
					// An unrelated change leaves the limits known in the plan.
					Config: config(srv.URL, block, 700),
					ConfigPlanChecks: tfresource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
						plancheck.ExpectKnownValue(addr, lp.AtMapKey("form_rpm"), knownvalue.Int64Exact(30)),
						plancheck.ExpectKnownValue(addr, lp.AtMapKey("authorization_rpm"), knownvalue.Int64Exact(200)),
					}},
				},
				{Config: config(srv.URL, block, 700), ConfigPlanChecks: noChange},
			},
		})
	})
}
