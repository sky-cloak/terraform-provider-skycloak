package provider

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	testresource "github.com/hashicorp/terraform-plugin-testing/helper/resource"

	"github.com/sky-cloak/terraform-provider-skycloak/internal/skycloak"
)

func TestValidateDenyListEntry(t *testing.T) {
	for _, tc := range []struct {
		entry   string
		wantErr string
	}{
		{"192.0.2.10", ""},
		{"198.51.100.0/24", ""},
		{"203.0.113.0/8", ""},
		{"2001:db8::1", ""},
		{"2001:db8::/32", ""},
		{"not-an-ip", "not a valid"},
		{"192.0.2.0/33", "not a valid"},
		{"192.0.2.10%eth0", "not a valid"},
		{"0.0.0.0/0", "every address"},
		{"::/0", "every address"},
		{"192.0.2.0/7", "wider than /8"},
		{"2001:db8::/31", "wider than /32"},
		{"::ffff:192.0.2.1", "IPv4-mapped"},
		{"::ffff:192.0.2.0/120", "IPv4-mapped"},
	} {
		t.Run(tc.entry, func(t *testing.T) {
			err := validateDenyListEntry(tc.entry)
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

func runDenyListValidator(t *testing.T, s types.Set) *validator.SetResponse {
	t.Helper()
	resp := &validator.SetResponse{}
	denyListEntries().ValidateSet(context.Background(), validator.SetRequest{
		Path: path.Root("deny_ips_or_cidrs"), ConfigValue: s,
	}, resp)
	return resp
}

func denySet(v ...string) types.Set {
	elems := make([]attr.Value, len(v))
	for i, s := range v {
		elems[i] = types.StringValue(s)
	}
	return types.SetValueMust(types.StringType, elems)
}

func TestDenyListValidator(t *testing.T) {
	if r := runDenyListValidator(t, types.SetNull(types.StringType)); r.Diagnostics.HasError() {
		t.Fatalf("null: %v", r.Diagnostics)
	}
	if r := runDenyListValidator(t, types.SetUnknown(types.StringType)); r.Diagnostics.HasError() {
		t.Fatalf("unknown: %v", r.Diagnostics)
	}
	if r := runDenyListValidator(t, denySet("192.0.2.10", "198.51.100.0/24", "2001:db8::/32")); r.Diagnostics.HasError() {
		t.Fatalf("valid: %v", r.Diagnostics)
	}

	r := runDenyListValidator(t, denySet("192.0.2.10", "::ffff:192.0.2.1", "garbage", "0.0.0.0/0"))
	if len(r.Diagnostics) != 3 {
		t.Fatalf("want 3 errors, got %v", r.Diagnostics)
	}
	for _, d := range r.Diagnostics {
		if !strings.Contains(d.Detail(), `"`) {
			t.Fatalf("error must name the entry: %v", d)
		}
	}

	full := make([]string, denyListMaxEntries)
	for i := range full {
		full[i] = fmt.Sprintf("2001:db8::%x", i+1)
	}
	if r := runDenyListValidator(t, denySet(full...)); r.Diagnostics.HasError() {
		t.Fatalf("1000 entries: %v", r.Diagnostics)
	}
	r = runDenyListValidator(t, denySet(append(full, "192.0.2.1")...))
	if !r.Diagnostics.HasError() || !strings.Contains(r.Diagnostics[0].Detail(), "at most 1000") {
		t.Fatalf("1001 entries: %v", r.Diagnostics)
	}
}

func TestDenyListState(t *testing.T) {
	planned := denySet("203.0.113.0/8", "2001:DB8::1")
	returned := []string{"2001:db8::1", "203.0.0.0/8"}
	for _, tc := range []struct {
		name    string
		prior   types.Set
		entries []string
		want    types.Set
	}{
		{"equivalent", planned, returned, planned},
		{"import", types.SetNull(types.StringType), returned, denySet(returned...)},
		{"changed", planned, []string{"203.0.113.0/24", "2001:db8::1", "2001:db8::2"},
			denySet("203.0.113.0/24", "2001:DB8::1", "2001:db8::2")},
		{"exact match first", planned, []string{"2001:db8::1", "2001:DB8::1"},
			denySet("2001:db8::1", "2001:DB8::1")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := clusterSecurityModel{DenyIPsOrCIDRs: tc.prior}
			sec := &skycloak.ClusterSecurity{IPAccessControl: &skycloak.IPAccessControl{DenyIPsOrCIDRs: tc.entries}}
			var diags diag.Diagnostics
			applySecurityToModel(context.Background(), sec, &m, &diags)
			if diags.HasError() {
				t.Fatal(diags)
			}
			if !m.DenyIPsOrCIDRs.Equal(tc.want) {
				t.Fatalf("deny list = %v, want %v", m.DenyIPsOrCIDRs, tc.want)
			}
		})
	}
}

// TestClusterSecurityDenyListLifecycle runs set, change, read, empty set and
// removal through the resource and checks what is sent to the API.
func TestClusterSecurityDenyListLifecycle(t *testing.T) {
	ctx := context.Background()
	api := &securityAPI{stored: map[string]any{"ip_access_control": map[string]any{"enabled": true, "path_rules": []any{}}}}
	srv := api.server(t)
	defer srv.Close()
	r := &clusterSecurityResource{client: skycloak.New(srv.URL, "", "")}
	cluster := types.StringValue(securityClusterID)

	sent := func() []any {
		t.Helper()
		ip := api.lastPUT["ip_access_control"].(map[string]any)
		deny, ok := ip["deny_ips_or_cidrs"].([]any)
		if !ok {
			t.Fatalf("write must always send deny_ips_or_cidrs: %v", ip)
		}
		return deny
	}

	create := resource.CreateResponse{State: securityResourceState(t, clusterSecurityModel{})}
	r.Create(ctx, resource.CreateRequest{Plan: tfsdk.Plan(securityResourceState(t, clusterSecurityModel{
		ID: types.StringUnknown(), ClusterID: cluster, DenyIPsOrCIDRs: denySet("192.0.2.10", "198.51.100.0/24"),
	}))}, &create)
	if create.Diagnostics.HasError() {
		t.Fatal(create.Diagnostics)
	}
	if len(sent()) != 2 || !securityResourceModel(t, create.State).DenyIPsOrCIDRs.Equal(denySet("192.0.2.10", "198.51.100.0/24")) {
		t.Fatalf("create: sent %v, state %v", api.lastPUT, securityResourceModel(t, create.State).DenyIPsOrCIDRs)
	}

	read := resource.ReadResponse{State: create.State}
	r.Read(ctx, resource.ReadRequest{State: create.State}, &read)
	if read.Diagnostics.HasError() {
		t.Fatal(read.Diagnostics)
	}
	if got := securityResourceModel(t, read.State).DenyIPsOrCIDRs; !got.Equal(denySet("192.0.2.10", "198.51.100.0/24")) {
		t.Fatalf("read = %v", got)
	}

	// Import then refresh populates the list from the stored value.
	imported := resource.ImportStateResponse{State: securityResourceState(t, clusterSecurityModel{})}
	r.ImportState(ctx, resource.ImportStateRequest{ID: securityClusterID}, &imported)
	ir := resource.ReadResponse{State: imported.State}
	r.Read(ctx, resource.ReadRequest{State: imported.State}, &ir)
	if ir.Diagnostics.HasError() {
		t.Fatal(ir.Diagnostics)
	}
	if got := securityResourceModel(t, ir.State).DenyIPsOrCIDRs; !got.Equal(denySet("192.0.2.10", "198.51.100.0/24")) {
		t.Fatalf("import = %v", got)
	}

	state := read.State
	for name, tc := range map[string]struct {
		plan types.Set
		want types.Set
		sent int
	}{
		"change":             {denySet("2001:db8::/32"), denySet("2001:db8::/32"), 1},
		"empty set":          {denySet(), denySet(), 0},
		"cleared by removal": {types.SetNull(types.StringType), types.SetNull(types.StringType), 0},
	} {
		upd := resource.UpdateResponse{State: state}
		r.Update(ctx, resource.UpdateRequest{Plan: tfsdk.Plan(securityResourceState(t, clusterSecurityModel{ID: types.StringUnknown(), ClusterID: cluster, DenyIPsOrCIDRs: tc.plan})), State: state}, &upd)
		if upd.Diagnostics.HasError() {
			t.Fatalf("%s: %v", name, upd.Diagnostics)
		}
		if n := len(sent()); n != tc.sent {
			t.Fatalf("%s: sent %d entries, want %d", name, n, tc.sent)
		}
		if got := securityResourceModel(t, upd.State).DenyIPsOrCIDRs; !got.Equal(tc.want) {
			t.Fatalf("%s: update = %v, want %v", name, got, tc.want)
		}
		rd := resource.ReadResponse{State: upd.State}
		r.Read(ctx, resource.ReadRequest{State: upd.State}, &rd)
		if got := securityResourceModel(t, rd.State).DenyIPsOrCIDRs; !got.Equal(tc.want) {
			t.Fatalf("%s: read = %v, want %v", name, got, tc.want)
		}
		state = upd.State
	}
}

// TestAccClusterSecurityDenyList sets, changes, clears and imports the deny
// list and the IP access control switch on a pre-provisioned cluster.
func TestAccClusterSecurityDenyList(t *testing.T) {
	testAccPreCheck(t)
	clusterID := testAccClusterID(t)
	config := func(enabled bool, deny string) string {
		return fmt.Sprintf(`
resource "skycloak_cluster_security" "test" {
  cluster_id                = %q
  ip_access_control_enabled = %t
%s
}`, clusterID, enabled, deny)
	}
	const res = "skycloak_cluster_security.test"
	testresource.Test(t, testresource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []testresource.TestStep{
			{
				Config: config(true, `  deny_ips_or_cidrs = ["192.0.2.10", "198.51.100.0/24"]`),
				Check: testresource.ComposeAggregateTestCheckFunc(
					testresource.TestCheckResourceAttr(res, "ip_access_control_enabled", "true"),
					testresource.TestCheckResourceAttr(res, "deny_ips_or_cidrs.#", "2"),
				),
			},
			{ResourceName: res, ImportState: true, ImportStateId: clusterID, ImportStateVerify: true, ImportStateVerifyIdentifierAttribute: "cluster_id"},
			{
				Config: config(true, `  deny_ips_or_cidrs = ["203.0.113.0/24", "2001:db8::/32"]`),
				Check:  testresource.TestCheckResourceAttr(res, "deny_ips_or_cidrs.#", "2"),
			},
			{
				Config: config(false, `  deny_ips_or_cidrs = ["203.0.113.0/24"]`),
				Check: testresource.ComposeAggregateTestCheckFunc(
					testresource.TestCheckResourceAttr(res, "ip_access_control_enabled", "false"),
					testresource.TestCheckResourceAttr(res, "deny_ips_or_cidrs.#", "1"),
				),
			},
			{
				Config: config(true, ""),
				Check:  testresource.TestCheckNoResourceAttr(res, "deny_ips_or_cidrs.#"),
			},
		},
	})
}
