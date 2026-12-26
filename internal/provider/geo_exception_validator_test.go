package provider

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"

	"github.com/sky-cloak/terraform-provider-skycloak/internal/skycloak"
)

func TestValidateGeoExceptionEntry(t *testing.T) {
	tests := []struct {
		entry   string
		wantErr string
	}{
		{entry: "192.0.2.1"},
		{entry: "198.51.100.0/24"},
		{entry: "198.51.0.0/16"},
		{entry: "2001:db8::1"},
		{entry: "2001:db8:1::/48"},
		{entry: "2001:db8::/64"},
		{entry: "", wantErr: "not a valid"},
		{entry: "not-an-ip", wantErr: "not a valid"},
		{entry: "192.0.2.256", wantErr: "not a valid"},
		{entry: "192.0.2.0/33", wantErr: "not a valid"},
		{entry: "192.0.2.1/", wantErr: "not a valid"},
		{entry: "fe80::1%eth0", wantErr: "not a valid"},
		{entry: "198.0.0.0/15", wantErr: "wider than /16"},
		{entry: "0.0.0.0/0", wantErr: "wider than /16"},
		{entry: "2001:db8::/47", wantErr: "wider than /48"},
		{entry: "::/0", wantErr: "wider than /48"},
		{entry: "::ffff:192.0.2.1", wantErr: "IPv4-mapped"},
		{entry: "::FFFF:C000:201", wantErr: "IPv4-mapped"},
		{entry: "::ffff:192.0.2.0/120", wantErr: "IPv4-mapped"},
		{entry: "::ffff:0:0/96", wantErr: "IPv4-mapped"},
	}
	for _, tc := range tests {
		t.Run(tc.entry, func(t *testing.T) {
			err := validateGeoExceptionEntry(tc.entry)
			switch {
			case tc.wantErr == "" && err != nil:
				t.Fatalf("unexpected error: %v", err)
			case tc.wantErr != "" && err == nil:
				t.Fatalf("want error containing %q, got none", tc.wantErr)
			case tc.wantErr != "" && !strings.Contains(err.Error(), tc.wantErr):
				t.Fatalf("error %q does not contain %q", err, tc.wantErr)
			}
		})
	}
}

func runGeoExceptionValidator(t *testing.T, l types.List) *validator.ListResponse {
	t.Helper()
	resp := &validator.ListResponse{}
	geoExceptionEntries().ValidateList(context.Background(), validator.ListRequest{
		Path: path.Root("geo_blocking").AtName("geo_exception_ips_or_cidrs"), ConfigValue: l,
	}, resp)
	return resp
}

func TestGeoExceptionListValidator(t *testing.T) {
	list := func(entries ...string) types.List {
		v, _ := types.ListValueFrom(context.Background(), types.StringType, entries)
		return v
	}

	if r := runGeoExceptionValidator(t, types.ListNull(types.StringType)); r.Diagnostics.HasError() {
		t.Fatalf("null list: %v", r.Diagnostics)
	}
	if r := runGeoExceptionValidator(t, types.ListUnknown(types.StringType)); r.Diagnostics.HasError() {
		t.Fatalf("unknown list: %v", r.Diagnostics)
	}
	if r := runGeoExceptionValidator(t, list("192.0.2.1", "198.51.100.0/24", "2001:db8::/48")); r.Diagnostics.HasError() {
		t.Fatalf("valid list: %v", r.Diagnostics)
	}

	r := runGeoExceptionValidator(t, list("192.0.2.1", "::ffff:192.0.2.1", "garbage"))
	if got := r.Diagnostics.ErrorsCount(); got != 2 {
		t.Fatalf("want 2 errors, got %d: %v", got, r.Diagnostics)
	}

	var full []string
	for i := 0; i < geoExceptionMaxEntries; i++ {
		full = append(full, fmt.Sprintf("198.51.100.%d", i))
	}
	if r := runGeoExceptionValidator(t, list(full...)); r.Diagnostics.HasError() {
		t.Fatalf("50 entries: %v", r.Diagnostics)
	}
	r = runGeoExceptionValidator(t, list(append(full, "192.0.2.1")...))
	if !r.Diagnostics.HasError() || !strings.Contains(r.Diagnostics[0].Detail(), "at most 50") {
		t.Fatalf("51 entries: %v", r.Diagnostics)
	}
}

func clusterSecurityTestState(t *testing.T, m clusterSecurityModel) tfsdk.State {
	t.Helper()
	if m.DenyIPsOrCIDRs.ElementType(context.Background()) == nil {
		m.DenyIPsOrCIDRs = types.SetNull(types.StringType)
	}
	var resp resource.SchemaResponse
	NewClusterSecurityResource().Schema(context.Background(), resource.SchemaRequest{}, &resp)
	if resp.Diagnostics.HasError() {
		t.Fatal(resp.Diagnostics)
	}
	s := resp.Schema
	state := tfsdk.State{Schema: s, Raw: tftypes.NewValue(s.Type().TerraformType(context.Background()), nil)}
	if diags := state.Set(context.Background(), m); diags.HasError() {
		t.Fatal(diags)
	}
	return state
}

func clusterSecurityTestModel(t *testing.T, state tfsdk.State) clusterSecurityModel {
	t.Helper()
	var m clusterSecurityModel
	if diags := state.Get(context.Background(), &m); diags.HasError() {
		t.Fatal(diags)
	}
	return m
}

// TestClusterSecurityGeoExceptionRoundTrip runs set, read, empty list and
// clear (by removal) through the resource and its schema.
func TestClusterSecurityGeoExceptionRoundTrip(t *testing.T) {
	ctx := context.Background()
	const cid = "11111111-1111-4111-8111-111111111111"
	stored := "{}"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			raw, _ := io.ReadAll(r.Body)
			stored = string(raw)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, stored)
	}))
	defer srv.Close()
	r := &clusterSecurityResource{client: skycloak.New(srv.URL, "", "")}

	model := func(exceptions types.List) clusterSecurityModel {
		return clusterSecurityModel{
			ID: types.StringUnknown(), ClusterID: types.StringValue(cid),
			GeoBlocking: &geoBlockingModel{
				Enabled: types.BoolValue(true), Mode: types.StringValue("allowlist"),
				Countries:              types.ListValueMust(types.StringType, []attr.Value{types.StringValue("US")}),
				GeoExceptionIPsOrCIDRs: exceptions,
			},
		}
	}
	list := func(v ...string) types.List {
		elems := make([]attr.Value, len(v))
		for i, s := range v {
			elems[i] = types.StringValue(s)
		}
		return types.ListValueMust(types.StringType, elems)
	}

	create := resource.CreateResponse{State: clusterSecurityTestState(t, clusterSecurityModel{})}
	r.Create(ctx, resource.CreateRequest{Plan: tfsdk.Plan(clusterSecurityTestState(t, model(list("192.0.2.1", "2001:db8::/48"))))}, &create)
	if create.Diagnostics.HasError() {
		t.Fatal(create.Diagnostics)
	}
	if got := clusterSecurityTestModel(t, create.State).GeoBlocking.GeoExceptionIPsOrCIDRs; !got.Equal(list("192.0.2.1", "2001:db8::/48")) {
		t.Fatalf("create = %v", got)
	}

	read := resource.ReadResponse{State: create.State}
	r.Read(ctx, resource.ReadRequest{State: create.State}, &read)
	if read.Diagnostics.HasError() {
		t.Fatal(read.Diagnostics)
	}
	if got := clusterSecurityTestModel(t, read.State).GeoBlocking.GeoExceptionIPsOrCIDRs; !got.Equal(list("192.0.2.1", "2001:db8::/48")) {
		t.Fatalf("read = %v", got)
	}

	for name, tc := range map[string]struct{ plan, want types.List }{
		"empty list":         {list(), list()},
		"cleared by removal": {types.ListNull(types.StringType), types.ListNull(types.StringType)},
	} {
		upd := resource.UpdateResponse{State: read.State}
		r.Update(ctx, resource.UpdateRequest{Plan: tfsdk.Plan(clusterSecurityTestState(t, model(tc.plan))), State: read.State}, &upd)
		if upd.Diagnostics.HasError() {
			t.Fatalf("%s: %v", name, upd.Diagnostics)
		}
		if got := clusterSecurityTestModel(t, upd.State).GeoBlocking.GeoExceptionIPsOrCIDRs; !got.Equal(tc.want) {
			t.Fatalf("%s: update = %v, want %v", name, got, tc.want)
		}
		rd := resource.ReadResponse{State: upd.State}
		r.Read(ctx, resource.ReadRequest{State: upd.State}, &rd)
		if rd.Diagnostics.HasError() {
			t.Fatalf("%s: %v", name, rd.Diagnostics)
		}
		if got := clusterSecurityTestModel(t, rd.State).GeoBlocking.GeoExceptionIPsOrCIDRs; !got.Equal(tc.want) {
			t.Fatalf("%s: read = %v, want %v", name, got, tc.want)
		}
	}
}
