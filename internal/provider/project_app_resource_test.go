package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	dschema "github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/ephemeral"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	rschema "github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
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
	postLogout  []string
	resources   []string
	dpop        bool
	sidRequired bool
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
		"postLogoutRedirectUris": f.postLogout, "allowedResources": f.resources,
		"requireDpop": f.dpop, "backchannelLogoutSessionRequired": f.sidRequired,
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
		f.postLogout = uris(in["postLogoutRedirectUris"])
		f.resources = uris(in["allowedResources"])
		f.dpop, _ = in["requireDpop"].(bool)
		f.sidRequired, _ = in["backchannelLogoutSessionRequired"].(bool)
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
		if v, ok := in["postLogoutRedirectUris"]; ok {
			f.postLogout = uris(v)
		}
		if v, ok := in["allowedResources"]; ok {
			f.resources = uris(v)
		}
		if v, ok := in["requireDpop"].(bool); ok {
			f.dpop = v
		}
		if v, ok := in["backchannelLogoutSessionRequired"].(bool); ok {
			f.sidRequired = v
		}
		_ = json.NewEncoder(w).Encode(f.app())
	case http.MethodDelete:
		existed := f.exists
		f.exists = false
		f.deletes++
		if !existed {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":"not_found","message":"not found"}`))
			return
		}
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

// projectAppValue builds an app object value.
func projectAppValue(sch resource.SchemaResponse, name, clientType string) tftypes.Value {
	typ := sch.Schema.Type().TerraformType(context.Background()).(tftypes.Object)
	str := func(s string) tftypes.Value { return tftypes.NewValue(tftypes.String, s) }
	set := func(vals ...string) tftypes.Value {
		elems := []tftypes.Value{}
		for _, v := range vals {
			elems = append(elems, str(v))
		}
		return tftypes.NewValue(tftypes.Set{ElementType: tftypes.String}, elems)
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
		"created_at":                          str("2026-12-01T10:00:00Z"),
	})
}

func TestProjectAppCreateKeepsNoSecret(t *testing.T) {
	api := &fakeAppAPI{}
	r := &projectAppResource{client: projectAppTestClient(t, api)}
	sch := projectAppSchema(t)

	plan := tfsdk.Plan{Schema: sch.Schema, Raw: projectAppValue(sch, "Web", "confidential")}
	resp := resource.CreateResponse{State: tfsdk.State{Schema: sch.Schema, Raw: tftypes.NewValue(sch.Schema.Type().TerraformType(context.Background()), nil)}}
	r.Create(context.Background(), resource.CreateRequest{Plan: plan}, &resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("diagnostics: %v", resp.Diagnostics)
	}
	var m projectAppModel
	resp.Diagnostics.Append(resp.State.Get(context.Background(), &m)...)
	if m.ID.ValueString() != projectAppTestID || m.ClientID.ValueString() != "cid_1" {
		t.Errorf("model = %+v", m)
	}
	if strings.Contains(resp.State.Raw.String(), "secret-1") {
		t.Error("the client secret reached the state")
	}
}

func TestProjectAppCreateSendsNothingWhenASetDoesNotConvert(t *testing.T) {
	api := &fakeAppAPI{}
	r := &projectAppResource{client: projectAppTestClient(t, api)}
	sch := projectAppSchema(t)

	val := projectAppValue(sch, "Web", "public")
	vals := map[string]tftypes.Value{}
	if err := val.As(&vals); err != nil {
		t.Fatal(err)
	}
	vals["redirect_uris"] = tftypes.NewValue(tftypes.Set{ElementType: tftypes.String},
		[]tftypes.Value{tftypes.NewValue(tftypes.String, nil)})
	plan := tfsdk.Plan{Schema: sch.Schema, Raw: tftypes.NewValue(val.Type(), vals)}
	resp := resource.CreateResponse{State: tfsdk.State{Schema: sch.Schema, Raw: tftypes.NewValue(val.Type(), nil)}}
	r.Create(context.Background(), resource.CreateRequest{Plan: plan}, &resp)
	if !resp.Diagnostics.HasError() || api.creates != 0 {
		t.Errorf("creates = %d, diagnostics = %v", api.creates, resp.Diagnostics)
	}
}

// Only one flag is on in each case, so a swapped or dropped field shows.
func TestProjectAppSendsEveryOptionalField(t *testing.T) {
	ctx := context.Background()
	sch := projectAppSchema(t)
	set := func(v string) tftypes.Value {
		return tftypes.NewValue(tftypes.Set{ElementType: tftypes.String},
			[]tftypes.Value{tftypes.NewValue(tftypes.String, v)})
	}
	const postLogout, apiResource = "https://app.example.com/bye", "https://api.example.com"

	for _, flag := range []string{"require_par", "require_dpop", "backchannel_logout_session_required"} {
		base := projectAppValue(sch, "Web", "public")
		vals := map[string]tftypes.Value{}
		if err := base.As(&vals); err != nil {
			t.Fatal(err)
		}
		vals["post_logout_redirect_uris"] = set(postLogout)
		vals["allowed_resources"] = set(apiResource)
		vals[flag] = tftypes.NewValue(tftypes.Bool, true)
		plan := tfsdk.Plan{Schema: sch.Schema, Raw: tftypes.NewValue(base.Type(), vals)}
		check := func(op string, api *fakeAppAPI) {
			t.Helper()
			if !slices.Equal(api.postLogout, []string{postLogout}) || !slices.Equal(api.resources, []string{apiResource}) {
				t.Errorf("%s with %s: post logout = %v, resources = %v", op, flag, api.postLogout, api.resources)
			}
			if api.par != (flag == "require_par") || api.dpop != (flag == "require_dpop") ||
				api.sidRequired != (flag == "backchannel_logout_session_required") {
				t.Errorf("%s with %s: par = %v, dpop = %v, sid required = %v", op, flag, api.par, api.dpop, api.sidRequired)
			}
		}

		created := &fakeAppAPI{}
		r := &projectAppResource{client: projectAppTestClient(t, created)}
		cresp := resource.CreateResponse{State: tfsdk.State{Schema: sch.Schema, Raw: tftypes.NewValue(base.Type(), nil)}}
		r.Create(ctx, resource.CreateRequest{Plan: plan}, &cresp)
		if cresp.Diagnostics.HasError() {
			t.Fatalf("create: %v", cresp.Diagnostics)
		}
		check("create", created)

		updated := &fakeAppAPI{exists: true, clientType: "public", name: "Web"}
		r = &projectAppResource{client: projectAppTestClient(t, updated)}
		state := tfsdk.State{Schema: sch.Schema, Raw: projectAppValue(sch, "Web", "public")}
		uresp := resource.UpdateResponse{State: state}
		r.Update(ctx, resource.UpdateRequest{Plan: plan, State: state}, &uresp)
		if uresp.Diagnostics.HasError() {
			t.Fatalf("update: %v", uresp.Diagnostics)
		}
		check("update", updated)
	}
}

func TestProjectAppProjectIDMustBeALowerCaseUUID(t *testing.T) {
	attr, ok := projectAppSchema(t).Schema.Attributes["project_id"].(rschema.StringAttribute)
	if !ok {
		t.Fatal("project_id must be a string")
	}
	for id, valid := range map[string]bool{
		projectTestID:                          true,
		"AAAAAAAA-AAAA-4AAA-8AAA-AAAAAAAAAAAA": false,
		"not-an-id":                            false,
	} {
		resp := &validator.StringResponse{}
		for _, v := range attr.Validators {
			v.ValidateString(context.Background(), validator.StringRequest{Path: path.Root("project_id"), ConfigValue: types.StringValue(id)}, resp)
		}
		if resp.Diagnostics.HasError() == valid {
			t.Errorf("%q: diagnostics = %v", id, resp.Diagnostics)
		}
	}
}

func TestProjectAppReadDropsAMissingApp(t *testing.T) {
	api := &fakeAppAPI{}
	r := &projectAppResource{client: projectAppTestClient(t, api)}
	sch := projectAppSchema(t)

	state := tfsdk.State{Schema: sch.Schema, Raw: projectAppValue(sch, "Web", "confidential")}
	resp := resource.ReadResponse{State: state}
	r.Read(context.Background(), resource.ReadRequest{State: state}, &resp)
	if resp.Diagnostics.HasError() || !resp.State.Raw.IsNull() {
		t.Errorf("a deleted app must leave the state: %v", resp.Diagnostics)
	}
}

func TestProjectAppEphemeralOpenAndClose(t *testing.T) {
	ctx := context.Background()
	api := &fakeAppAPI{}
	srv := httptest.NewTLSServer(api)
	defer srv.Close()
	server, _ := ephemeralServer(t, srv)
	schemas, err := server.GetProviderSchema(ctx, &tfprotov6.GetProviderSchemaRequest{})
	if err != nil {
		t.Fatal(err)
	}
	typ := schemas.EphemeralResourceSchemas["skycloak_project_app"].ValueType().(tftypes.Object)

	cfg := ephemeralConfig(t, typ, map[string]tftypes.Value{
		"project_id": tftypes.NewValue(tftypes.String, projectTestID),
		"name":       tftypes.NewValue(tftypes.String, "ci"),
		"grant_types": tftypes.NewValue(tftypes.Set{ElementType: tftypes.String},
			[]tftypes.Value{tftypes.NewValue(tftypes.String, "client_credentials")}),
	})
	open, err := server.OpenEphemeralResource(ctx, &tfprotov6.OpenEphemeralResourceRequest{
		TypeName: "skycloak_project_app", Config: cfg,
	})
	if err != nil || len(open.Diagnostics) > 0 {
		t.Fatalf("open: %v %v", err, open.Diagnostics)
	}
	result, err := open.Result.Unmarshal(typ)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]tftypes.Value
	if err := result.As(&got); err != nil {
		t.Fatal(err)
	}
	var secret string
	_ = got["client_secret"].As(&secret)
	if secret != "secret-1" || api.clientType != "confidential" {
		t.Errorf("secret = %q, client type = %q", secret, api.clientType)
	}

	closed, err := server.CloseEphemeralResource(ctx, &tfprotov6.CloseEphemeralResourceRequest{
		TypeName: "skycloak_project_app", Private: open.Private,
	})
	if err != nil || len(closed.Diagnostics) > 0 {
		t.Fatalf("close: %v %v", err, closed.Diagnostics)
	}
	if api.deletes != 1 || api.exists {
		t.Errorf("deletes = %d, app exists = %v", api.deletes, api.exists)
	}
}

func TestProjectAppUpdateSendsChangesAndRemovesBackchannel(t *testing.T) {
	api := &fakeAppAPI{exists: true, clientType: "confidential", name: "Web", backchannel: "https://app.example.com/logout",
		redirects: []string{"https://app.example.com/callback"}}
	r := &projectAppResource{client: projectAppTestClient(t, api)}
	sch := projectAppSchema(t)

	oldVal := projectAppValue(sch, "Web", "confidential")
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
	api := &fakeAppAPI{exists: false, clientType: "public"}
	r := &projectAppResource{client: projectAppTestClient(t, api)}
	sch := projectAppSchema(t)
	state := tfsdk.State{Schema: sch.Schema, Raw: projectAppValue(sch, "Web", "public")}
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

	for _, bad := range []string{"", projectAppTestID, "/" + projectAppTestID, projectTestID + "/", "a/b/c",
		"web/" + projectAppTestID, projectTestID + "/web", projectTestID + "/" + projectAppTestID + "/x"} {
		bresp := resource.ImportStateResponse{State: empty}
		r.ImportState(context.Background(), resource.ImportStateRequest{ID: bad}, &bresp)
		if !bresp.Diagnostics.HasError() {
			t.Errorf("import ID %q must be refused", bad)
		}
	}
}

func TestProjectAppSchemaShape(t *testing.T) {
	sch := projectAppSchema(t)
	if _, ok := sch.Schema.Attributes["client_secret"]; ok {
		t.Error("the resource must not hold the client secret")
	}
	for _, name := range []string{"project_id", "client_type"} {
		attr, ok := sch.Schema.Attributes[name].(rschema.StringAttribute)
		if !ok || !attr.IsRequired() {
			t.Fatalf("%s must be a required string", name)
		}
		raw := projectAppValue(sch, "Web", "public")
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
					tfresource.TestCheckNoResourceAttr(addr, "client_secret"),
					tfresource.TestCheckResourceAttr(addr, "require_par", "false"),
					tfresource.TestCheckResourceAttr("data.skycloak_project_app.test", "client_id", "cid_1"),
					tfresource.TestCheckNoResourceAttr("data.skycloak_project_app.test", "client_secret"),
				),
			},
			{
				ResourceName:      addr,
				ImportState:       true,
				ImportStateId:     projectTestID + "/" + projectAppTestID,
				ImportStateVerify: true,
			},
			{
				Config: config("Web 2", "confidential", "  require_par = true\n"),
				Check: tfresource.ComposeAggregateTestCheckFunc(
					tfresource.TestCheckResourceAttr(addr, "name", "Web 2"),
					tfresource.TestCheckResourceAttr(addr, "require_par", "true"),
					tfresource.TestCheckNoResourceAttr(addr, "client_secret"),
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

	oldVal := projectAppValue(sch, "Web", "confidential")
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

func TestProjectAppEphemeralCloseIgnoresADeletedApp(t *testing.T) {
	ctx := context.Background()
	api := &fakeAppAPI{}
	srv := httptest.NewTLSServer(api)
	defer srv.Close()
	server, _ := ephemeralServer(t, srv)
	schemas, err := server.GetProviderSchema(ctx, &tfprotov6.GetProviderSchemaRequest{})
	if err != nil {
		t.Fatal(err)
	}
	typ := schemas.EphemeralResourceSchemas["skycloak_project_app"].ValueType().(tftypes.Object)
	open, err := server.OpenEphemeralResource(ctx, &tfprotov6.OpenEphemeralResourceRequest{
		TypeName: "skycloak_project_app",
		Config: ephemeralConfig(t, typ, map[string]tftypes.Value{
			"project_id": tftypes.NewValue(tftypes.String, projectTestID),
			"name":       tftypes.NewValue(tftypes.String, "ci"),
			"grant_types": tftypes.NewValue(tftypes.Set{ElementType: tftypes.String},
				[]tftypes.Value{tftypes.NewValue(tftypes.String, "client_credentials")}),
		}),
	})
	if err != nil || len(open.Diagnostics) > 0 {
		t.Fatalf("open: %v %v", err, open.Diagnostics)
	}
	// The app is gone before the run closes it.
	api.mu.Lock()
	api.exists = false
	api.mu.Unlock()

	closed, err := server.CloseEphemeralResource(ctx, &tfprotov6.CloseEphemeralResourceRequest{
		TypeName: "skycloak_project_app", Private: open.Private,
	})
	if err != nil || len(closed.Diagnostics) > 0 {
		t.Fatalf("close: %v %v", err, closed.Diagnostics)
	}
	if api.deletes != 1 {
		t.Errorf("deletes = %d, want 1", api.deletes)
	}
}

func TestProjectAppEphemeralNeedsPlatformKey(t *testing.T) {
	var resp ephemeral.ConfigureResponse
	(&projectAppEphemeral{}).Configure(context.Background(),
		ephemeral.ConfigureRequest{ProviderData: &providerClients{keycloak: &skycloak.Client{}}}, &resp)
	if !resp.Diagnostics.HasError() ||
		!strings.Contains(resp.Diagnostics.Errors()[0].Detail(), "SKYCLOAK_PLATFORM_API_KEY") {
		t.Errorf("want an error naming the environment variable, got %v", resp.Diagnostics)
	}
}

func TestProjectAppRefusesAnEmptyBackchannelURIAndMalformedIDs(t *testing.T) {
	ctx := context.Background()
	refused := func(validators []validator.String, value string) bool {
		var resp validator.StringResponse
		for _, v := range validators {
			v.ValidateString(ctx, validator.StringRequest{ConfigValue: types.StringValue(value)}, &resp)
		}
		return resp.Diagnostics.HasError()
	}
	uri := projectAppSchema(t).Schema.Attributes["backchannel_logout_uri"].(rschema.StringAttribute)
	if !refused(uri.Validators, "") {
		t.Error("an empty backchannel_logout_uri was accepted")
	}
	var sch datasource.SchemaResponse
	(&projectAppDataSource{}).Schema(ctx, datasource.SchemaRequest{}, &sch)
	for _, name := range []string{"id", "project_id"} {
		attr := sch.Schema.Attributes[name].(dschema.StringAttribute)
		if !refused(attr.Validators, "web") {
			t.Errorf("a malformed %s was accepted", name)
		}
		if refused(attr.Validators, projectAppTestID) {
			t.Errorf("a valid %s was refused", name)
		}
	}
}
