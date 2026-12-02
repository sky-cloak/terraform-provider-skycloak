package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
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

const projectAppTestID = "44444444-4444-4444-8444-444444444444"

// fakeAppAPI serves the Platform API calls the app resource makes and keeps one
// app between them. Only a create answers the client secret.
type fakeAppAPI struct {
	mu          sync.Mutex
	exists      bool
	clientType  string
	name        string
	redirects   []string
	grants      []string
	par         bool
	backchannel string
	deletes     int
	creates     int
}

// grantList is the stored grant types, authorization_code when none was sent.
func (f *fakeAppAPI) grantList() []string {
	if f.grants == nil {
		return []string{"authorization_code"}
	}
	return f.grants
}

func (f *fakeAppAPI) app() map[string]any {
	out := map[string]any{
		"id": projectAppTestID, "projectId": projectTestID, "name": f.name, "clientId": "cid_1",
		"clientType": f.clientType, "grantTypes": f.grantList(), "redirectUris": f.redirects,
		"requirePar": f.par, "createdAt": "2026-12-01T10:00:00Z",
	}
	if f.backchannel != "" {
		out["backchannelLogoutUri"] = f.backchannel
	}
	return out
}

func (f *fakeAppAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if r.URL.Path == "/v1/workspaces" {
		_, _ = w.Write([]byte(`{"items":[{"id":"` + projectTestWorkspace + `","name":"Acme","createdAt":"2026-12-01T10:00:00Z","status":"active"}]}`))
		return
	}
	var in map[string]any
	_ = json.NewDecoder(r.Body).Decode(&in)
	uris := func(v any) []string {
		out := []string{}
		list, _ := v.([]any)
		for _, e := range list {
			out = append(out, e.(string))
		}
		return out
	}
	switch r.Method {
	case http.MethodPost:
		f.exists = true
		f.creates++
		f.clientType, _ = in["clientType"].(string)
		f.name, _ = in["name"].(string)
		f.redirects = uris(in["redirectUris"])
		if v, ok := in["grantTypes"]; ok {
			f.grants = uris(v)
		}
		f.par, _ = in["requirePar"].(bool)
		f.backchannel, _ = in["backchannelLogoutUri"].(string)
		body := f.app()
		if f.clientType == "confidential" {
			body["clientSecret"] = fmt.Sprintf("secret-%d", f.creates)
		}
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(body)
	case http.MethodPatch:
		if v, ok := in["name"].(string); ok {
			f.name = v
		}
		if v, ok := in["redirectUris"]; ok {
			f.redirects = uris(v)
		}
		if v, ok := in["grantTypes"]; ok {
			f.grants = uris(v)
		}
		if v, ok := in["requirePar"].(bool); ok {
			f.par = v
		}
		if v, ok := in["backchannelLogoutUri"]; ok {
			f.backchannel, _ = v.(string)
		}
		_ = json.NewEncoder(w).Encode(f.app())
	case http.MethodDelete:
		f.exists = false
		f.deletes++
		w.WriteHeader(http.StatusNoContent)
	default:
		if !f.exists {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":"not_found","message":"not found"}`))
			return
		}
		_ = json.NewEncoder(w).Encode(f.app())
	}
}

func projectAppTestClient(t *testing.T, api *fakeAppAPI) *skycloak.PlatformClient {
	t.Helper()
	srv := httptest.NewTLSServer(api)
	t.Cleanup(srv.Close)
	c, err := skycloak.NewPlatform(srv.URL, "pk_test", skycloak.WithHTTPClient(srv.Client()))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func projectAppSchema(t *testing.T) resource.SchemaResponse {
	t.Helper()
	return projectResourceSchema(t, &projectAppResource{})
}

// projectAppValue builds an app object value. A nil secret is null.
func projectAppValue(sch resource.SchemaResponse, name, clientType string, secret *string) tftypes.Value {
	typ := sch.Schema.Type().TerraformType(context.Background()).(tftypes.Object)
	str := func(s string) tftypes.Value { return tftypes.NewValue(tftypes.String, s) }
	set := func(vals ...string) tftypes.Value {
		elems := []tftypes.Value{}
		for _, v := range vals {
			elems = append(elems, str(v))
		}
		return tftypes.NewValue(tftypes.Set{ElementType: tftypes.String}, elems)
	}
	sec := tftypes.NewValue(tftypes.String, nil)
	if secret != nil {
		sec = str(*secret)
	}
	return tftypes.NewValue(typ, map[string]tftypes.Value{
		"id":                                  str(projectAppTestID),
		"project_id":                          str(projectTestID),
		"name":                                str(name),
		"client_type":                         str(clientType),
		"grant_types":                         set("authorization_code"),
		"redirect_uris":                       set("https://app.example.com/callback"),
		"post_logout_redirect_uris":           set(),
		"backchannel_logout_uri":              tftypes.NewValue(tftypes.String, nil),
		"backchannel_logout_session_required": tftypes.NewValue(tftypes.Bool, false),
		"require_par":                         tftypes.NewValue(tftypes.Bool, false),
		"require_dpop":                        tftypes.NewValue(tftypes.Bool, false),
		"allowed_resources":                   set(),
		"client_id":                           str("cid_1"),
		"client_secret":                       sec,
		"created_at":                          str("2026-12-01T10:00:00Z"),
	})
}

func TestProjectAppCreateKeepsTheSecret(t *testing.T) {
	for _, c := range []struct {
		clientType string
		wantSecret string
	}{{"confidential", "secret-1"}, {"public", ""}} {
		api := &fakeAppAPI{}
		r := &projectAppResource{client: projectAppTestClient(t, api)}
		sch := projectAppSchema(t)

		plan := tfsdk.Plan{Schema: sch.Schema, Raw: projectAppValue(sch, "Web", c.clientType, nil)}
		resp := resource.CreateResponse{State: tfsdk.State{Schema: sch.Schema, Raw: tftypes.NewValue(sch.Schema.Type().TerraformType(context.Background()), nil)}}
		r.Create(context.Background(), resource.CreateRequest{Plan: plan}, &resp)
		if resp.Diagnostics.HasError() {
			t.Fatalf("%s: %v", c.clientType, resp.Diagnostics)
		}
		var m projectAppModel
		resp.Diagnostics.Append(resp.State.Get(context.Background(), &m)...)
		if m.ID.ValueString() != projectAppTestID || m.ClientID.ValueString() != "cid_1" {
			t.Errorf("%s: model = %+v", c.clientType, m)
		}
		if c.wantSecret == "" && !m.ClientSecret.IsNull() {
			t.Errorf("a public app has the secret %q", m.ClientSecret.ValueString())
		}
		if c.wantSecret != "" && m.ClientSecret.ValueString() != c.wantSecret {
			t.Errorf("client_secret = %q, want %q", m.ClientSecret.ValueString(), c.wantSecret)
		}
	}
}

func TestProjectAppReadKeepsTheSecretAndDropsAMissingApp(t *testing.T) {
	api := &fakeAppAPI{exists: true, clientType: "confidential", name: "Web", redirects: []string{"https://app.example.com/callback"}}
	r := &projectAppResource{client: projectAppTestClient(t, api)}
	sch := projectAppSchema(t)
	secret := "kept"

	state := tfsdk.State{Schema: sch.Schema, Raw: projectAppValue(sch, "Web", "confidential", &secret)}
	resp := resource.ReadResponse{State: state}
	r.Read(context.Background(), resource.ReadRequest{State: state}, &resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("diagnostics: %v", resp.Diagnostics)
	}
	var m projectAppModel
	resp.Diagnostics.Append(resp.State.Get(context.Background(), &m)...)
	if m.ClientSecret.ValueString() != "kept" {
		t.Errorf("read lost the client secret: %q", m.ClientSecret.ValueString())
	}

	api.mu.Lock()
	api.exists = false
	api.mu.Unlock()
	gone := resource.ReadResponse{State: state}
	r.Read(context.Background(), resource.ReadRequest{State: state}, &gone)
	if gone.Diagnostics.HasError() || !gone.State.Raw.IsNull() {
		t.Errorf("a deleted app must leave the state: %v", gone.Diagnostics)
	}
}

func TestProjectAppUpdateSendsChangesAndRemovesBackchannel(t *testing.T) {
	api := &fakeAppAPI{exists: true, clientType: "confidential", name: "Web", backchannel: "https://app.example.com/logout",
		redirects: []string{"https://app.example.com/callback"}}
	r := &projectAppResource{client: projectAppTestClient(t, api)}
	sch := projectAppSchema(t)

	oldVal := projectAppValue(sch, "Web", "confidential", nil)
	vals := map[string]tftypes.Value{}
	if err := oldVal.As(&vals); err != nil {
		t.Fatal(err)
	}
	vals["backchannel_logout_uri"] = tftypes.NewValue(tftypes.String, "https://app.example.com/logout")
	state := tfsdk.State{Schema: sch.Schema, Raw: tftypes.NewValue(oldVal.Type(), vals)}

	newVals := map[string]tftypes.Value{}
	for k, v := range vals {
		newVals[k] = v
	}
	newVals["name"] = tftypes.NewValue(tftypes.String, "Web 2")
	newVals["require_par"] = tftypes.NewValue(tftypes.Bool, true)
	newVals["backchannel_logout_uri"] = tftypes.NewValue(tftypes.String, nil)
	plan := tfsdk.Plan{Schema: sch.Schema, Raw: tftypes.NewValue(oldVal.Type(), newVals)}

	resp := resource.UpdateResponse{State: state}
	r.Update(context.Background(), resource.UpdateRequest{Plan: plan, State: state}, &resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("diagnostics: %v", resp.Diagnostics)
	}
	var m projectAppModel
	resp.Diagnostics.Append(resp.State.Get(context.Background(), &m)...)
	if m.Name.ValueString() != "Web 2" || !m.RequirePar.ValueBool() || !m.BackchannelLogoutURI.IsNull() {
		t.Errorf("model = %+v", m)
	}
	if api.backchannel != "" {
		t.Error("the backchannel address was not removed")
	}
}

func TestProjectAppDeleteIgnoresAMissingApp(t *testing.T) {
	api := &fakeAppAPI{exists: true, clientType: "public"}
	r := &projectAppResource{client: projectAppTestClient(t, api)}
	sch := projectAppSchema(t)
	state := tfsdk.State{Schema: sch.Schema, Raw: projectAppValue(sch, "Web", "public", nil)}
	resp := resource.DeleteResponse{State: state}
	r.Delete(context.Background(), resource.DeleteRequest{State: state}, &resp)
	if resp.Diagnostics.HasError() || api.deletes != 1 {
		t.Errorf("deletes = %d, diagnostics = %v", api.deletes, resp.Diagnostics)
	}
}

func TestProjectAppImportTakesProjectAndAppID(t *testing.T) {
	r := &projectAppResource{}
	sch := projectAppSchema(t)
	empty := tfsdk.State{Schema: sch.Schema, Raw: tftypes.NewValue(sch.Schema.Type().TerraformType(context.Background()), nil)}

	resp := resource.ImportStateResponse{State: empty}
	r.ImportState(context.Background(), resource.ImportStateRequest{ID: projectTestID + "/" + projectAppTestID}, &resp)
	var m projectAppModel
	resp.Diagnostics.Append(resp.State.Get(context.Background(), &m)...)
	if resp.Diagnostics.HasError() || m.ProjectID.ValueString() != projectTestID || m.ID.ValueString() != projectAppTestID {
		t.Errorf("model = %+v, diagnostics = %v", m, resp.Diagnostics)
	}

	for _, bad := range []string{"", projectAppTestID, "/" + projectAppTestID, projectTestID + "/", "a/b/c"} {
		bresp := resource.ImportStateResponse{State: empty}
		r.ImportState(context.Background(), resource.ImportStateRequest{ID: bad}, &bresp)
		if !bresp.Diagnostics.HasError() {
			t.Errorf("import ID %q must be refused", bad)
		}
	}
}

func TestProjectAppSchemaShape(t *testing.T) {
	sch := projectAppSchema(t)
	secret, ok := sch.Schema.Attributes["client_secret"].(rschema.StringAttribute)
	if !ok || !secret.Sensitive || !secret.Computed || secret.Optional || secret.Required {
		t.Errorf("client_secret must be computed and sensitive: %+v", secret)
	}
	for _, name := range []string{"project_id", "client_type"} {
		attr, ok := sch.Schema.Attributes[name].(rschema.StringAttribute)
		if !ok || !attr.IsRequired() {
			t.Fatalf("%s must be a required string", name)
		}
		raw := projectAppValue(sch, "Web", "public", nil)
		for _, c := range []struct {
			plan    string
			replace bool
		}{{"changed", true}, {map[string]string{"project_id": projectTestID, "client_type": "public"}[name], false}} {
			req := planmodifier.StringRequest{
				Path:       path.Root(name),
				State:      tfsdk.State{Schema: sch.Schema, Raw: raw},
				Plan:       tfsdk.Plan{Schema: sch.Schema, Raw: raw},
				StateValue: types.StringValue(map[string]string{"project_id": projectTestID, "client_type": "public"}[name]),
				PlanValue:  types.StringValue(c.plan),
			}
			resp := &planmodifier.StringResponse{PlanValue: req.PlanValue}
			for _, m := range attr.PlanModifiers {
				m.PlanModifyString(context.Background(), req, resp)
			}
			if resp.RequiresReplace != c.replace {
				t.Errorf("%s to %s: RequiresReplace = %v, want %v", name, c.plan, resp.RequiresReplace, c.replace)
			}
		}
	}
}

func TestProjectAppDataSourceNeverReturnsASecret(t *testing.T) {
	api := &fakeAppAPI{exists: true, clientType: "confidential", name: "Web", redirects: []string{"https://app.example.com/callback"}}
	d := &projectAppDataSource{client: projectAppTestClient(t, api)}
	var sch datasource.SchemaResponse
	d.Schema(context.Background(), datasource.SchemaRequest{}, &sch)
	if _, ok := sch.Schema.Attributes["client_secret"]; ok {
		t.Fatal("the data source schema has a client_secret")
	}
	typ := sch.Schema.Type().TerraformType(context.Background()).(tftypes.Object)
	vals := map[string]tftypes.Value{}
	for name, at := range typ.AttributeTypes {
		vals[name] = tftypes.NewValue(at, nil)
	}
	vals["id"] = tftypes.NewValue(tftypes.String, projectAppTestID)
	vals["project_id"] = tftypes.NewValue(tftypes.String, projectTestID)
	cfg := tfsdk.Config{Schema: sch.Schema, Raw: tftypes.NewValue(typ, vals)}
	resp := datasource.ReadResponse{State: tfsdk.State{Schema: sch.Schema, Raw: tftypes.NewValue(typ, nil)}}
	d.Read(context.Background(), datasource.ReadRequest{Config: cfg}, &resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("diagnostics: %v", resp.Diagnostics)
	}
	var m projectAppDataSourceModel
	resp.Diagnostics.Append(resp.State.Get(context.Background(), &m)...)
	if m.ClientID.ValueString() != "cid_1" || m.Name.ValueString() != "Web" || m.ClientType.ValueString() != "confidential" {
		t.Errorf("model = %+v", m)
	}
}

func TestProjectAppNeedsPlatformKey(t *testing.T) {
	r := gateResource(platformProduct, NewProjectAppResource)()
	var resp resource.ConfigureResponse
	r.(resource.ResourceWithConfigure).Configure(context.Background(),
		resource.ConfigureRequest{ProviderData: &providerClients{keycloak: &skycloak.Client{}}}, &resp)
	if !resp.Diagnostics.HasError() ||
		!strings.Contains(resp.Diagnostics.Errors()[0].Detail(), "SKYCLOAK_PLATFORM_API_KEY") {
		t.Errorf("want an error naming the environment variable, got %v", resp.Diagnostics)
	}
}

func TestProjectAppLifecycleThroughTerraform(t *testing.T) {
	api := &fakeAppAPI{}
	srv := httptest.NewTLSServer(api)
	defer srv.Close()

	factories := map[string]func() (tfprotov6.ProviderServer, error){
		"skycloak": providerserver.NewProtocol6WithError(&skycloakProvider{
			version:         "test",
			platformOptions: []skycloak.Option{skycloak.WithHTTPClient(srv.Client())},
		}),
	}
	config := func(name, clientType, extra string) string {
		return fmt.Sprintf(`
provider "skycloak" {
  platform_endpoint = %q
  platform_api_key  = "pk_test"
}

resource "skycloak_project_app" "test" {
  project_id    = %q
  name          = %q
  client_type   = %q
  grant_types   = ["authorization_code"]
  redirect_uris = ["https://app.example.com/callback"]
%s}

data "skycloak_project_app" "test" {
  project_id = skycloak_project_app.test.project_id
  id         = skycloak_project_app.test.id
}
`, srv.URL, projectTestID, name, clientType, extra)
	}
	const addr = "skycloak_project_app.test"

	tfresource.UnitTest(t, tfresource.TestCase{
		ProtoV6ProviderFactories: factories,
		CheckDestroy: func(*terraform.State) error {
			api.mu.Lock()
			defer api.mu.Unlock()
			if api.exists || api.deletes != 2 {
				return fmt.Errorf("app exists = %v, deletes = %d", api.exists, api.deletes)
			}
			return nil
		},
		Steps: []tfresource.TestStep{
			{
				Config: config("Web", "confidential", ""),
				Check: tfresource.ComposeAggregateTestCheckFunc(
					tfresource.TestCheckResourceAttr(addr, "id", projectAppTestID),
					tfresource.TestCheckResourceAttr(addr, "client_id", "cid_1"),
					tfresource.TestCheckResourceAttr(addr, "client_secret", "secret-1"),
					tfresource.TestCheckResourceAttr(addr, "require_par", "false"),
					tfresource.TestCheckResourceAttr("data.skycloak_project_app.test", "client_id", "cid_1"),
					tfresource.TestCheckNoResourceAttr("data.skycloak_project_app.test", "client_secret"),
				),
			},
			{
				ResourceName:            addr,
				ImportState:             true,
				ImportStateId:           projectTestID + "/" + projectAppTestID,
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"client_secret"},
			},
			{
				Config: config("Web 2", "confidential", "  require_par = true\n"),
				Check: tfresource.ComposeAggregateTestCheckFunc(
					tfresource.TestCheckResourceAttr(addr, "name", "Web 2"),
					tfresource.TestCheckResourceAttr(addr, "require_par", "true"),
					tfresource.TestCheckResourceAttr(addr, "client_secret", "secret-1"),
				),
			},
			{
				Config: config("Web 2", "public", "  require_par = true\n"),
				Check: tfresource.ComposeAggregateTestCheckFunc(
					tfresource.TestCheckResourceAttr(addr, "client_type", "public"),
					tfresource.TestCheckNoResourceAttr(addr, "client_secret"),
				),
			},
		},
	})
}

func TestProjectAppUpdateSendsChangedSets(t *testing.T) {
	api := &fakeAppAPI{exists: true, clientType: "confidential", name: "Web",
		redirects: []string{"https://app.example.com/callback"}}
	r := &projectAppResource{client: projectAppTestClient(t, api)}
	sch := projectAppSchema(t)

	oldVal := projectAppValue(sch, "Web", "confidential", nil)
	state := tfsdk.State{Schema: sch.Schema, Raw: oldVal}

	set := func(vals ...string) tftypes.Value {
		elems := []tftypes.Value{}
		for _, v := range vals {
			elems = append(elems, tftypes.NewValue(tftypes.String, v))
		}
		return tftypes.NewValue(tftypes.Set{ElementType: tftypes.String}, elems)
	}
	vals := map[string]tftypes.Value{}
	if err := oldVal.As(&vals); err != nil {
		t.Fatal(err)
	}
	newVals := map[string]tftypes.Value{}
	for k, v := range vals {
		newVals[k] = v
	}
	newVals["redirect_uris"] = set("https://app.example.com/callback", "https://app.example.com/other")
	newVals["grant_types"] = set("authorization_code", "refresh_token")
	newVals["allowed_resources"] = set("https://api.example.com")
	plan := tfsdk.Plan{Schema: sch.Schema, Raw: tftypes.NewValue(oldVal.Type(), newVals)}

	resp := resource.UpdateResponse{State: state}
	r.Update(context.Background(), resource.UpdateRequest{Plan: plan, State: state}, &resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("diagnostics: %v", resp.Diagnostics)
	}
	if len(api.redirects) != 2 {
		t.Errorf("redirects = %v", api.redirects)
	}
	if len(api.grants) != 2 {
		t.Errorf("grants = %v", api.grants)
	}
	var m projectAppModel
	resp.Diagnostics.Append(resp.State.Get(context.Background(), &m)...)
	if len(m.RedirectURIs.Elements()) != 2 || len(m.GrantTypes.Elements()) != 2 {
		t.Errorf("model = %+v", m)
	}
}
