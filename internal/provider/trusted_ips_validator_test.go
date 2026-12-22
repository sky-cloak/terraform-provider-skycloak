package provider

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	testresource "github.com/hashicorp/terraform-plugin-testing/helper/resource"

	"github.com/sky-cloak/terraform-provider-skycloak/internal/skycloak"
)

func TestParseTrustedIPEntry(t *testing.T) {
	for _, tc := range []struct {
		entry   string
		wantErr string
	}{
		{"192.0.2.10", ""},
		{"198.51.100.0/24", ""},
		{"198.51.0.0/16", ""},
		{"2001:db8::1", ""},
		{"2001:db8::/32", ""},
		{"not-an-ip", "not a valid"},
		{"192.0.2.0/33", "not a valid"},
		{"192.0.2.10%eth0", "not a valid"},
		{"0.0.0.0/0", "wider than /16"},
		{"198.0.0.0/15", "wider than /16"},
		{"::/0", "wider than /32"},
		{"2001::/31", "wider than /32"},
		{"::ffff:192.0.2.1", "IPv4-mapped"},
	} {
		t.Run(tc.entry, func(t *testing.T) {
			_, err := parseTrustedIPEntry(tc.entry)
			switch {
			case tc.wantErr == "" && err != nil:
				t.Fatalf("unexpected error: %v", err)
			case tc.wantErr != "" && err == nil:
				t.Fatalf("want error containing %q", tc.wantErr)
			case tc.wantErr != "" && !strings.Contains(err.Error(), tc.wantErr):
				t.Fatalf("error %q does not contain %q", err, tc.wantErr)
			case err != nil && !strings.Contains(err.Error(), tc.entry):
				t.Fatalf("error %q must name the entry", err)
			}
		})
	}
}

func runTrustedValidator(s types.Set) *validator.SetResponse {
	resp := &validator.SetResponse{}
	trustedIPsEntries().ValidateSet(context.Background(), validator.SetRequest{
		Path: path.Root("rate_limiting").AtName("trusted_ips_or_cidrs"), ConfigValue: s,
	}, resp)
	return resp
}

func TestTrustedIPsValidator(t *testing.T) {
	if r := runTrustedValidator(types.SetNull(types.StringType)); r.Diagnostics.HasError() {
		t.Fatalf("null: %v", r.Diagnostics)
	}
	if r := runTrustedValidator(types.SetUnknown(types.StringType)); r.Diagnostics.HasError() {
		t.Fatalf("unknown: %v", r.Diagnostics)
	}
	if r := runTrustedValidator(denySet("192.0.2.10", "198.51.100.0/24", "2001:db8::/32")); r.Diagnostics.HasError() {
		t.Fatalf("valid: %v", r.Diagnostics)
	}

	r := runTrustedValidator(denySet("192.0.2.10", "::ffff:192.0.2.1", "garbage", "198.0.0.0/8"))
	if len(r.Diagnostics) != 3 {
		t.Fatalf("want 3 errors, got %v", r.Diagnostics)
	}
	for _, d := range r.Diagnostics {
		if !strings.Contains(d.Detail(), `"`) {
			t.Fatalf("error must name the entry: %v", d)
		}
	}

	// The same host written as an address and as a /32 is a duplicate.
	r = runTrustedValidator(denySet("192.0.2.10", "192.0.2.10/32"))
	if len(r.Diagnostics) != 1 || !strings.Contains(r.Diagnostics[0].Detail(), "list it once") {
		t.Fatalf("duplicate: %v", r.Diagnostics)
	}

	full := make([]string, trustedIPsMaxEntries)
	for i := range full {
		full[i] = fmt.Sprintf("198.51.100.%d", i+1)
	}
	if r := runTrustedValidator(denySet(full...)); r.Diagnostics.HasError() {
		t.Fatalf("20 entries: %v", r.Diagnostics)
	}
	r = runTrustedValidator(denySet(append(full, "192.0.2.1")...))
	if !r.Diagnostics.HasError() || !strings.Contains(r.Diagnostics[0].Detail(), "at most 20") {
		t.Fatalf("21 entries: %v", r.Diagnostics)
	}
}

// TestClusterSecurityTrustedIPsLifecycle runs import, set, change, empty set
// and omission through the resource and checks what is sent and kept.
func TestClusterSecurityTrustedIPsLifecycle(t *testing.T) {
	ctx := context.Background()
	api := &securityAPI{stored: map[string]any{
		"ip_access_control": map[string]any{"enabled": false, "path_rules": []any{}},
		"rate_limiting":     map[string]any{"enabled": true, "trusted_ips_or_cidrs": []any{"192.0.2.10", "198.51.100.0/24"}},
	}}
	srv := api.server(t)
	defer srv.Close()
	r := &clusterSecurityResource{client: skycloak.New(srv.URL, "", "")}

	// Import reads the stored list, so the first plan shows no change.
	imported := resource.ImportStateResponse{State: securityResourceState(t, clusterSecurityModel{})}
	r.ImportState(ctx, resource.ImportStateRequest{ID: securityClusterID}, &imported)
	read := resource.ReadResponse{State: imported.State}
	r.Read(ctx, resource.ReadRequest{State: imported.State}, &read)
	if read.Diagnostics.HasError() {
		t.Fatal(read.Diagnostics)
	}
	got := securityResourceModel(t, read.State)
	if want := denySet("192.0.2.10", "198.51.100.0/24"); !got.RateLimiting.TrustedIPsOrCIDRs.Equal(want) {
		t.Fatalf("import: %v", got.RateLimiting.TrustedIPsOrCIDRs)
	}

	apply := func(trusted types.Set, state tfsdk.State) (resource.UpdateResponse, clusterSecurityModel) {
		t.Helper()
		plan := clusterSecurityModel{
			ID: got.ID, ClusterID: types.StringValue(securityClusterID), IPAccessControlEnabled: types.BoolValue(false),
			DenyIPsOrCIDRs: types.SetNull(types.StringType),
			RateLimiting:   &rateLimitingModel{Enabled: types.BoolValue(true), GlobalRPM: types.Int64Null(), PerIPRPM: types.Int64Null(), TrustedIPsOrCIDRs: trusted},
		}
		up := resource.UpdateResponse{State: state}
		r.Update(ctx, resource.UpdateRequest{Plan: tfsdk.Plan(securityResourceState(t, plan)), State: state}, &up)
		if up.Diagnostics.HasError() {
			t.Fatal(up.Diagnostics)
		}
		return up, securityResourceModel(t, up.State)
	}
	sent := func() (any, bool) {
		v, ok := api.lastPUT["rate_limiting"].(map[string]any)["trusted_ips_or_cidrs"]
		return v, ok
	}

	// A change is sent in full and read back.
	up, m := apply(denySet("203.0.113.5"), read.State)
	if v, ok := sent(); !ok || len(v.([]any)) != 1 || !m.RateLimiting.TrustedIPsOrCIDRs.Equal(denySet("203.0.113.5")) {
		t.Fatalf("change: sent %v, state %v", api.lastPUT, m.RateLimiting.TrustedIPsOrCIDRs)
	}

	// An attribute left unset is planned unknown and is not sent, so the
	// stored list is kept.
	up, m = apply(types.SetUnknown(types.StringType), up.State)
	if _, ok := sent(); ok {
		t.Fatalf("unset list must not be sent: %v", api.lastPUT)
	}
	if !m.RateLimiting.TrustedIPsOrCIDRs.Equal(denySet("203.0.113.5")) {
		t.Fatalf("unset list must keep the stored value, got %v", m.RateLimiting.TrustedIPsOrCIDRs)
	}

	// An empty set clears the list and stays an empty set.
	_, m = apply(types.SetValueMust(types.StringType, nil), up.State)
	if v, ok := sent(); !ok || len(v.([]any)) != 0 {
		t.Fatalf("empty set must be sent as an empty list: %v", api.lastPUT)
	}
	if !m.RateLimiting.TrustedIPsOrCIDRs.Equal(denySet()) {
		t.Fatalf("empty set must stay empty, got %v", m.RateLimiting.TrustedIPsOrCIDRs)
	}
}

func TestClusterSecurityTrustedIPsEmptyImport(t *testing.T) {
	api := &securityAPI{stored: map[string]any{
		"ip_access_control": map[string]any{"enabled": false, "path_rules": []any{}},
		"rate_limiting":     map[string]any{"enabled": true, "global_rpm": 60000, "trusted_ips_or_cidrs": []any{}},
	}}
	srv := api.server(t)
	defer srv.Close()

	config := func(attribute string) string {
		return fmt.Sprintf(`
provider "skycloak" {
  endpoint = %q
  api_key  = "unused"
}

resource "skycloak_cluster_security" "test" {
  cluster_id = %q
  rate_limiting = {
    enabled    = true
    global_rpm = 60000
    %s
  }
}`, srv.URL, securityClusterID, attribute)
	}
	empty := config("trusted_ips_or_cidrs = []")
	testresource.UnitTest(t, testresource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []testresource.TestStep{
			{
				Config:             empty,
				ResourceName:       "skycloak_cluster_security.test",
				ImportState:        true,
				ImportStateId:      securityClusterID,
				ImportStatePersist: true,
			},
			{Config: empty, PlanOnly: true},
			{Config: config(""), PlanOnly: true},
		},
	})
}

func TestSecurityTrustedIPsConvert(t *testing.T) {
	ctx := context.Background()
	var diags diag.Diagnostics
	m := &clusterSecurityModel{ClusterID: types.StringValue("c1"), RateLimiting: &rateLimitingModel{Enabled: types.BoolValue(true), TrustedIPsOrCIDRs: types.SetNull(types.StringType)}}
	if securityFromModel(ctx, m, &diags).RateLimiting.TrustedIPsOrCIDRs != nil {
		t.Fatal("a null list must stay unset")
	}
	m.RateLimiting.TrustedIPsOrCIDRs = types.SetValueMust(types.StringType, nil)
	if got := securityFromModel(ctx, m, &diags).RateLimiting.TrustedIPsOrCIDRs; got == nil || len(got) != 0 {
		t.Fatalf("an empty set must be sent as an empty list, got %v", got)
	}

	m2 := &clusterSecurityModel{ClusterID: types.StringValue("c1")}
	sec := &skycloak.ClusterSecurity{RateLimiting: &skycloak.RateLimiting{Enabled: true}}
	applySecurityToModel(ctx, sec, m2, &diags)
	if !m2.RateLimiting.TrustedIPsOrCIDRs.Equal(denySet()) {
		t.Fatalf("an empty stored list must read as an empty set, got %v", m2.RateLimiting.TrustedIPsOrCIDRs)
	}
	sec.RateLimiting.TrustedIPsOrCIDRs = []string{"192.0.2.1"}
	applySecurityToModel(ctx, sec, m2, &diags)
	if !m2.RateLimiting.TrustedIPsOrCIDRs.Equal(denySet("192.0.2.1")) {
		t.Fatalf("stored list: %v", m2.RateLimiting.TrustedIPsOrCIDRs)
	}
}

// TestAccClusterSecurityTrustedIPs sets, changes and clears the trusted list on
// a pre-provisioned dev cluster (SKYCLOAK_ACCEPTANCE_CLUSTER_ID) and imports
// it, checking that no step leaves a change in the plan. The cluster needs the
// rate limiting plan feature.
func TestAccClusterSecurityTrustedIPs(t *testing.T) {
	clusterID := testAccClusterID(t)
	config := func(trusted string) string {
		return fmt.Sprintf(`
resource "skycloak_cluster_security" "test" {
  cluster_id = %q

  rate_limiting = {
    enabled             = true
    global_rpm          = 60000
    trusted_ips_or_cidrs = %s
  }
}`, clusterID, trusted)
	}
	const addr = "skycloak_cluster_security.test"
	testresource.Test(t, testresource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []testresource.TestStep{
			{
				Config: config(`["192.0.2.10", "198.51.100.0/24", "2001:db8::/32"]`),
				Check:  testresource.TestCheckResourceAttr(addr, "rate_limiting.trusted_ips_or_cidrs.#", "3"),
			},
			{
				ResourceName:      addr,
				ImportState:       true,
				ImportStateId:     clusterID,
				ImportStateVerify: true,
			},
			{
				Config: config(`["203.0.113.5"]`),
				Check:  testresource.TestCheckResourceAttr(addr, "rate_limiting.trusted_ips_or_cidrs.#", "1"),
			},
			{
				Config: config(`[]`),
				Check:  testresource.TestCheckResourceAttr(addr, "rate_limiting.trusted_ips_or_cidrs.#", "0"),
			},
			{
				ResourceName:      addr,
				ImportState:       true,
				ImportStateId:     clusterID,
				ImportStateVerify: true,
			},
		},
	})
}
