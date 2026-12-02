package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	rschema "github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	tfresource "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"

	"github.com/sky-cloak/terraform-provider-skycloak/internal/skycloak"
)

const (
	apiKeyTestWorkspace = "11111111-1111-4111-8111-111111111111"
	apiKeyTestProject   = "22222222-2222-4222-8222-222222222222"
)

// fakeAPIKeyAPI serves the Platform API calls the API key resource makes and
// keeps the keys between them. Every created key gets the next ID.
type fakeAPIKeyAPI struct {
	mu      sync.Mutex
	keys    map[string]map[string]any
	created int
	revoked int
}

func (f *fakeAPIKeyAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if r.URL.Path == "/v1/workspaces" {
		_, _ = w.Write([]byte(`{"items":[{"id":"` + apiKeyTestWorkspace + `","name":"Acme","createdAt":"2026-12-01T10:00:00Z","status":"active"}]}`))
		return
	}
	id := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
	switch r.Method {
	case http.MethodPost:
		var in map[string]any
		_ = json.NewDecoder(r.Body).Decode(&in)
		f.created++
		id := fmt.Sprintf("33333333-3333-4333-8333-%012d", f.created)
		if _, ok := in["scopes"]; !ok {
			in["scopes"] = []string{"projects:read", "apps:read"}
		}
		in["id"], in["workspaceId"], in["prefix"] = id, apiKeyTestWorkspace, "sk_ab12"
		in["createdAt"] = "2026-12-01T10:00:00Z"
		f.keys[id] = in
		out := map[string]any{"secret": fmt.Sprintf("secret-%d", f.created)}
		for k, v := range in {
			out[k] = v
		}
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(out)
	case http.MethodDelete:
		delete(f.keys, id)
		f.revoked++
		w.WriteHeader(http.StatusNoContent)
	default:
		k, ok := f.keys[id]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"not found"}}`))
			return
		}
		_ = json.NewEncoder(w).Encode(k)
	}
}

func apiKeyTestProvider(srv *httptest.Server) map[string]func() (tfprotov6.ProviderServer, error) {
	return map[string]func() (tfprotov6.ProviderServer, error){
		"skycloak": providerserver.NewProtocol6WithError(&skycloakProvider{
			version:         "test",
			platformOptions: []skycloak.Option{skycloak.WithHTTPClient(srv.Client())},
		}),
	}
}

func TestWorkspaceAPIKeyLifecycleThroughTerraform(t *testing.T) {
	api := &fakeAPIKeyAPI{keys: map[string]map[string]any{}}
	srv := httptest.NewTLSServer(api)
	defer srv.Close()

	config := func(name, extra string) string {
		return fmt.Sprintf(`
provider "skycloak" {
  platform_endpoint = %q
  platform_api_key  = "pk_test"
}

resource "skycloak_workspace_api_key" "test" {
  name = %q
%s}

data "skycloak_workspace_api_key" "test" {
  id = skycloak_workspace_api_key.test.id
}
`, srv.URL, name, extra)
	}
	const addr = "skycloak_workspace_api_key.test"
	const ds = "data.skycloak_workspace_api_key.test"

	tfresource.UnitTest(t, tfresource.TestCase{
		ProtoV6ProviderFactories: apiKeyTestProvider(srv),
		CheckDestroy: func(*terraform.State) error {
			api.mu.Lock()
			defer api.mu.Unlock()
			if len(api.keys) != 0 || api.revoked != api.created {
				return fmt.Errorf("keys left = %d, revoked = %d, created = %d", len(api.keys), api.revoked, api.created)
			}
			return nil
		},
		Steps: []tfresource.TestStep{
			{
				Config: config("ci", ""),
				Check: tfresource.ComposeAggregateTestCheckFunc(
					tfresource.TestCheckResourceAttr(addr, "id", "33333333-3333-4333-8333-000000000001"),
					tfresource.TestCheckResourceAttr(addr, "scopes.#", "2"),
					tfresource.TestCheckNoResourceAttr(addr, "project_id"),
					tfresource.TestCheckNoResourceAttr(addr, "expires_at"),
					tfresource.TestCheckResourceAttr(ds, "name", "ci"),
					tfresource.TestCheckResourceAttr(ds, "prefix", "sk_ab12"),
				),
			},
			{
				ResourceName:      addr,
				ImportState:       true,
				ImportStateId:     "33333333-3333-4333-8333-000000000001",
				ImportStateVerify: true,
			},
			{
				// A change replaces the key: the old one is revoked and a new one is issued.
				Config: config("ci", `  project_id = "`+apiKeyTestProject+`"
  scopes     = ["projects:read"]
  expires_at = "2027-01-31T00:00:00Z"
`),
				Check: tfresource.ComposeAggregateTestCheckFunc(
					tfresource.TestCheckResourceAttr(addr, "id", "33333333-3333-4333-8333-000000000002"),
					tfresource.TestCheckResourceAttr(addr, "project_id", apiKeyTestProject),
					tfresource.TestCheckResourceAttr(addr, "scopes.#", "1"),
					tfresource.TestCheckResourceAttr(addr, "expires_at", "2027-01-31T00:00:00Z"),
					func(*terraform.State) error {
						api.mu.Lock()
						defer api.mu.Unlock()
						if api.revoked != 1 {
							return fmt.Errorf("revoked = %d, want 1", api.revoked)
						}
						return nil
					},
				),
			},
			{
				Config: config("ci", `  project_id = "`+apiKeyTestProject+`"
  scopes     = ["projects:read"]
  expires_at = "2027-01-31T00:00:00Z"
`),
				PlanOnly: true,
			},
			{
				// Removing scopes that were set replaces the key with one that has the default scopes.
				Config: config("ci", `  project_id = "`+apiKeyTestProject+`"
  expires_at = "2027-01-31T00:00:00Z"
`),
				Check: tfresource.ComposeAggregateTestCheckFunc(
					tfresource.TestCheckResourceAttr(addr, "id", "33333333-3333-4333-8333-000000000003"),
					tfresource.TestCheckResourceAttr(addr, "scopes.#", "2"),
				),
			},
			{
				Config: config("ci", `  project_id = "`+apiKeyTestProject+`"
  expires_at = "2027-01-31T00:00:00Z"
`),
				PlanOnly: true,
			},
		},
	})
}

func TestWorkspaceAPIKeyRefusesBadValues(t *testing.T) {
	srv := httptest.NewTLSServer(&fakeAPIKeyAPI{keys: map[string]map[string]any{}})
	defer srv.Close()
	for attr, re := range map[string]string{
		`project_id = "acme"`: `project ID`,
		`project_id = "22222222-2222-4222-8222-22222222222A"`: `lower case`,
		`expires_at = "next month"`:                           `RFC 3339`,
	} {
		tfresource.UnitTest(t, tfresource.TestCase{
			ProtoV6ProviderFactories: apiKeyTestProvider(srv),
			Steps: []tfresource.TestStep{{
				Config: fmt.Sprintf(`
provider "skycloak" {
  platform_endpoint = %q
  platform_api_key  = "pk_test"
}

resource "skycloak_workspace_api_key" "test" {
  name = "ci"
  %s
}
`, srv.URL, attr),
				PlanOnly:    true,
				ExpectError: regexp.MustCompile(re),
			}},
		})
	}
}

func apiKeySchema(t *testing.T) resource.SchemaResponse {
	t.Helper()
	var resp resource.SchemaResponse
	(&workspaceAPIKeyResource{}).Schema(context.Background(), resource.SchemaRequest{}, &resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("schema: %v", resp.Diagnostics)
	}
	return resp
}

func TestWorkspaceAPIKeySchema(t *testing.T) {
	sch := apiKeySchema(t).Schema
	if _, ok := sch.Attributes["secret"]; ok {
		t.Error("the secret must not be in the state")
	}
	if !sch.Attributes["name"].IsRequired() {
		t.Error("name must be required")
	}
	for _, name := range []string{"project_id", "scopes", "expires_at"} {
		if !sch.Attributes[name].IsOptional() {
			t.Errorf("%s must be optional", name)
		}
	}
	for _, name := range []string{"id", "workspace_id", "prefix", "created_at"} {
		if a := sch.Attributes[name]; !a.IsComputed() || a.IsOptional() || a.IsRequired() {
			t.Errorf("%s must be computed only", name)
		}
	}
}

// Every argument replaces the key, so the framework is never asked to update one.
func TestWorkspaceAPIKeyEveryArgumentReplaces(t *testing.T) {
	sch := apiKeySchema(t).Schema
	for _, name := range []string{"name", "scopes", "project_id", "expires_at"} {
		if !hasRequiresReplace(t, sch.Attributes[name], name) {
			t.Errorf("%s does not replace the key", name)
		}
	}
}

func TestWorkspaceAPIKeyReadDropsRevokedKey(t *testing.T) {
	client := apiKeyTestClient(t, &fakeAPIKeyAPI{keys: map[string]map[string]any{}})
	r := &workspaceAPIKeyResource{client: client}
	sch := apiKeySchema(t)

	typ := sch.Schema.Type().TerraformType(context.Background()).(tftypes.Object)
	str := func(s string) tftypes.Value { return tftypes.NewValue(tftypes.String, s) }
	null := tftypes.NewValue(tftypes.String, nil)
	raw := tftypes.NewValue(typ, map[string]tftypes.Value{
		"id": str("33333333-3333-4333-8333-000000000009"), "workspace_id": str(apiKeyTestWorkspace), "name": str("ci"),
		"scopes":     tftypes.NewValue(typ.AttributeTypes["scopes"], []tftypes.Value{str("projects:read")}),
		"project_id": null, "expires_at": null, "prefix": str("sk_ab12"), "created_at": str("2026-12-01T10:00:00Z"),
	})
	state := tfsdk.State{Schema: sch.Schema, Raw: raw}
	resp := resource.ReadResponse{State: state}
	r.Read(context.Background(), resource.ReadRequest{State: state}, &resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("diagnostics: %v", resp.Diagnostics)
	}
	if !resp.State.Raw.IsNull() {
		t.Error("a key the API no longer knows stayed in the state")
	}
}

func TestWorkspaceAPIKeyImportRefusesEmptyID(t *testing.T) {
	r := &workspaceAPIKeyResource{}
	sch := apiKeySchema(t)
	resp := resource.ImportStateResponse{State: tfsdk.State{Schema: sch.Schema, Raw: tftypes.NewValue(sch.Schema.Type().TerraformType(context.Background()), nil)}}
	r.ImportState(context.Background(), resource.ImportStateRequest{ID: ""}, &resp)
	if !resp.Diagnostics.HasError() {
		t.Error("an empty import ID must be refused")
	}
}

func TestWorkspaceAPIKeyDataSourceHasNoSecret(t *testing.T) {
	var sch datasource.SchemaResponse
	(&workspaceAPIKeyDataSource{}).Schema(context.Background(), datasource.SchemaRequest{}, &sch)
	if _, ok := sch.Schema.Attributes["secret"]; ok {
		t.Error("the data source must not have a secret")
	}
	if !sch.Schema.Attributes["id"].IsRequired() {
		t.Error("id must be required")
	}
}

func TestSameInstant(t *testing.T) {
	if !sameInstant("2027-01-31T01:00:00+01:00", "2027-01-31T00:00:00Z") {
		t.Error("the same moment in another offset must match")
	}
	if sameInstant("2027-01-31T00:00:00Z", "") || sameInstant("2027-01-31T00:00:00Z", "2027-02-01T00:00:00Z") {
		t.Error("different moments must not match")
	}
}

func TestWorkspaceAPIKeyNeedsPlatformKey(t *testing.T) {
	r := gateResource(platformProduct, NewWorkspaceAPIKeyResource)()
	var resp resource.ConfigureResponse
	r.(resource.ResourceWithConfigure).Configure(context.Background(),
		resource.ConfigureRequest{ProviderData: &providerClients{keycloak: &skycloak.Client{}}}, &resp)
	if !resp.Diagnostics.HasError() ||
		!strings.Contains(resp.Diagnostics.Errors()[0].Detail(), "SKYCLOAK_PLATFORM_API_KEY") {
		t.Errorf("want an error naming the environment variable, got %v", resp.Diagnostics)
	}
}

func apiKeyTestClient(t *testing.T, api *fakeAPIKeyAPI) *skycloak.PlatformClient {
	t.Helper()
	srv := httptest.NewTLSServer(api)
	t.Cleanup(srv.Close)
	c, err := skycloak.NewPlatform(srv.URL, "pk_test", skycloak.WithHTTPClient(srv.Client()))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// hasRequiresReplace runs an attribute's plan modifiers on a change from one
// value to another and reports whether they ask for a replacement.
func hasRequiresReplace(t *testing.T, attr rschema.Attribute, name string) bool {
	t.Helper()
	ctx := context.Background()
	p := path.Root(name)
	state := tfsdk.State{Raw: tftypes.NewValue(tftypes.String, "old")}
	plan := tfsdk.Plan{Raw: tftypes.NewValue(tftypes.String, "new")}
	switch a := attr.(type) {
	case rschema.StringAttribute:
		req := planmodifier.StringRequest{Path: p, State: state, Plan: plan, StateValue: types.StringValue("a"), PlanValue: types.StringValue("b"), ConfigValue: types.StringValue("b")}
		resp := &planmodifier.StringResponse{PlanValue: req.PlanValue}
		for _, m := range a.PlanModifiers {
			m.PlanModifyString(ctx, req, resp)
		}
		return resp.RequiresReplace
	case rschema.SetAttribute:
		req := planmodifier.SetRequest{Path: p, State: state, Plan: plan, StateValue: scopeSet([]string{"a"}), PlanValue: scopeSet([]string{"b"}), ConfigValue: scopeSet([]string{"b"})}
		resp := &planmodifier.SetResponse{PlanValue: req.PlanValue}
		for _, m := range a.PlanModifiers {
			m.PlanModifySet(ctx, req, resp)
		}
		return resp.RequiresReplace
	}
	t.Fatalf("%s: unexpected attribute type %T", name, attr)
	return false
}

func TestScopesRemoved(t *testing.T) {
	set := scopeSet([]string{"projects:read"})
	null := types.SetNull(types.StringType)
	for _, tc := range []struct {
		name       string
		configured string
		config     types.Set
		want       bool
	}{
		{"set then removed", "true", null, true},
		{"never set", "false", null, false},
		{"no record", "", null, false},
		{"still set", "true", set, false},
	} {
		if got := scopesRemoved([]byte(tc.configured), tc.config); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}
