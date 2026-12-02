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
	"sync/atomic"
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
	projectTestWorkspace = "11111111-1111-4111-8111-111111111111"
	projectTestID        = "22222222-2222-4222-8222-222222222222"
)

// projectTestClient serves one project and counts the calls that change it.
func projectTestClient(t *testing.T, projectState string) (*skycloak.PlatformClient, *atomic.Int32) {
	t.Helper()
	var writes atomic.Int32
	body := `{"id":"` + projectTestID + `","workspaceId":"` + projectTestWorkspace + `","name":"acme-x1","region":"us",` +
		`"environment":"development","displayName":"Acme","address":"acme-x1.us.skycloakid.com",` +
		`"issuer":"https://acme-x1.us.skycloakid.com","createdAt":"2026-12-01T10:00:00Z","state":"` + projectState + `"}`
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/v1/workspaces":
			_, _ = w.Write([]byte(`{"items":[{"id":"` + projectTestWorkspace + `","name":"Acme","createdAt":"2026-12-01T10:00:00Z","status":"active"}]}`))
		case r.Method == http.MethodDelete:
			writes.Add(1)
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost:
			writes.Add(1)
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(body))
		case r.Method == http.MethodPatch:
			writes.Add(1)
			_, _ = w.Write([]byte(strings.Replace(body, `"displayName":"Acme"`, `"displayName":"Acme Renamed"`, 1)))
		default:
			_, _ = w.Write([]byte(body))
		}
	}))
	t.Cleanup(srv.Close)
	c, err := skycloak.NewPlatform(srv.URL, "pk_test", skycloak.WithHTTPClient(srv.Client()))
	if err != nil {
		t.Fatal(err)
	}
	return c, &writes
}

func projectResourceSchema(t *testing.T, r resource.Resource) resource.SchemaResponse {
	t.Helper()
	var resp resource.SchemaResponse
	r.Schema(context.Background(), resource.SchemaRequest{}, &resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("schema: %v", resp.Diagnostics)
	}
	return resp
}

// projectValue builds a project object value. protection nil is null.
func projectValue(sch resource.SchemaResponse, displayName, environment string, protection *bool) tftypes.Value {
	typ := sch.Schema.Type().TerraformType(context.Background()).(tftypes.Object)
	str := func(s string) tftypes.Value { return tftypes.NewValue(tftypes.String, s) }
	prot := tftypes.NewValue(tftypes.Bool, nil)
	if protection != nil {
		prot = tftypes.NewValue(tftypes.Bool, *protection)
	}
	return tftypes.NewValue(typ, map[string]tftypes.Value{
		"id":                  str(projectTestID),
		"workspace_id":        str(projectTestWorkspace),
		"display_name":        str(displayName),
		"environment":         str(environment),
		"region":              str("us"),
		"deletion_protection": prot,
		"name":                str("acme-x1"),
		"address":             str("acme-x1.us.skycloakid.com"),
		"issuer":              str("https://acme-x1.us.skycloakid.com"),
		"state":               str("active"),
	})
}

func boolPtr(b bool) *bool { return &b }

func TestProjectDeleteRefusedWhileProtected(t *testing.T) {
	client, writes := projectTestClient(t, "active")
	r := &projectResource{client: client}
	sch := projectResourceSchema(t, r)

	for _, protection := range []*bool{boolPtr(true), nil} {
		state := tfsdk.State{Schema: sch.Schema, Raw: projectValue(sch, "Acme", "development", protection)}
		resp := resource.DeleteResponse{State: state}
		r.Delete(context.Background(), resource.DeleteRequest{State: state}, &resp)

		if !resp.Diagnostics.HasError() {
			t.Fatalf("protection %v: want an error", protection)
		}
		d := resp.Diagnostics.Errors()[0]
		if !strings.Contains(d.Detail(), "deletion_protection = false") {
			t.Errorf("error does not say how to proceed: %s", d.Detail())
		}
		if resp.State.Raw.IsNull() {
			t.Error("the state was removed although the project stays")
		}
	}
	if writes.Load() != 0 {
		t.Errorf("the API was asked to delete a protected project")
	}
}

func TestProjectDeleteWhenUnprotected(t *testing.T) {
	client, writes := projectTestClient(t, "active")
	r := &projectResource{client: client}
	sch := projectResourceSchema(t, r)

	state := tfsdk.State{Schema: sch.Schema, Raw: projectValue(sch, "Acme", "development", boolPtr(false))}
	resp := resource.DeleteResponse{State: state}
	r.Delete(context.Background(), resource.DeleteRequest{State: state}, &resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("diagnostics: %v", resp.Diagnostics)
	}
	if writes.Load() != 1 {
		t.Errorf("writes = %d, want one delete", writes.Load())
	}
}

func TestProjectCreateAndComputedValues(t *testing.T) {
	client, _ := projectTestClient(t, "active")
	r := &projectResource{client: client}
	sch := projectResourceSchema(t, r)

	plan := tfsdk.Plan{Schema: sch.Schema, Raw: projectValue(sch, "Acme", "development", boolPtr(true))}
	resp := resource.CreateResponse{State: tfsdk.State{Schema: sch.Schema, Raw: tftypes.NewValue(sch.Schema.Type().TerraformType(context.Background()), nil)}}
	r.Create(context.Background(), resource.CreateRequest{Plan: plan}, &resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("diagnostics: %v", resp.Diagnostics)
	}
	var m projectModel
	resp.Diagnostics.Append(resp.State.Get(context.Background(), &m)...)
	if m.ID.ValueString() != projectTestID || m.Address.ValueString() != "acme-x1.us.skycloakid.com" ||
		m.Issuer.ValueString() != "https://acme-x1.us.skycloakid.com" || m.State.ValueString() != "active" || !m.DeletionProtection.ValueBool() {
		t.Errorf("model = %+v", m)
	}
}

func TestProjectUpdateOnlyProtectionMakesNoCall(t *testing.T) {
	client, writes := projectTestClient(t, "active")
	r := &projectResource{client: client}
	sch := projectResourceSchema(t, r)

	state := tfsdk.State{Schema: sch.Schema, Raw: projectValue(sch, "Acme", "development", boolPtr(true))}
	plan := tfsdk.Plan{Schema: sch.Schema, Raw: projectValue(sch, "Acme", "development", boolPtr(false))}
	resp := resource.UpdateResponse{State: state}
	r.Update(context.Background(), resource.UpdateRequest{Plan: plan, State: state}, &resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("diagnostics: %v", resp.Diagnostics)
	}
	if writes.Load() != 0 {
		t.Error("a change to deletion_protection alone called the API")
	}
	var m projectModel
	resp.Diagnostics.Append(resp.State.Get(context.Background(), &m)...)
	if m.DeletionProtection.ValueBool() {
		t.Error("deletion_protection stayed true")
	}
}

func TestProjectUpdateRenames(t *testing.T) {
	client, writes := projectTestClient(t, "active")
	r := &projectResource{client: client}
	sch := projectResourceSchema(t, r)

	state := tfsdk.State{Schema: sch.Schema, Raw: projectValue(sch, "Acme", "development", boolPtr(true))}
	plan := tfsdk.Plan{Schema: sch.Schema, Raw: projectValue(sch, "Acme Renamed", "development", boolPtr(true))}
	resp := resource.UpdateResponse{State: state}
	r.Update(context.Background(), resource.UpdateRequest{Plan: plan, State: state}, &resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("diagnostics: %v", resp.Diagnostics)
	}
	var m projectModel
	resp.Diagnostics.Append(resp.State.Get(context.Background(), &m)...)
	if writes.Load() != 1 || m.DisplayName.ValueString() != "Acme Renamed" {
		t.Errorf("writes = %d, display_name = %q", writes.Load(), m.DisplayName.ValueString())
	}
}

func TestProjectReadDropsDeletedProject(t *testing.T) {
	client, _ := projectTestClient(t, "deleted")
	r := &projectResource{client: client}
	sch := projectResourceSchema(t, r)

	state := tfsdk.State{Schema: sch.Schema, Raw: projectValue(sch, "Acme", "development", boolPtr(true))}
	resp := resource.ReadResponse{State: state}
	r.Read(context.Background(), resource.ReadRequest{State: state}, &resp)
	if !resp.State.Raw.IsNull() {
		t.Error("a deleted project stayed in the state")
	}
}

func TestProjectImportProtectsTheProject(t *testing.T) {
	r := &projectResource{}
	sch := projectResourceSchema(t, r)
	resp := resource.ImportStateResponse{State: tfsdk.State{Schema: sch.Schema, Raw: tftypes.NewValue(sch.Schema.Type().TerraformType(context.Background()), nil)}}
	r.ImportState(context.Background(), resource.ImportStateRequest{ID: projectTestID}, &resp)
	var m projectModel
	resp.Diagnostics.Append(resp.State.Get(context.Background(), &m)...)
	if resp.Diagnostics.HasError() || m.ID.ValueString() != projectTestID || !m.DeletionProtection.ValueBool() {
		t.Errorf("model = %+v, diagnostics = %v", m, resp.Diagnostics)
	}

	empty := resource.ImportStateResponse{State: resp.State}
	r.ImportState(context.Background(), resource.ImportStateRequest{ID: ""}, &empty)
	if !empty.Diagnostics.HasError() {
		t.Error("an empty import ID must be refused")
	}
}

func TestProjectRegionReplacesAndComputedAttributesAreComputed(t *testing.T) {
	sch := projectResourceSchema(t, &projectResource{})
	region := sch.Schema.Attributes["region"]
	if !region.IsRequired() {
		t.Error("region must be required")
	}
	for _, name := range []string{"name", "address", "issuer", "state", "id"} {
		if a := sch.Schema.Attributes[name]; !a.IsComputed() || a.IsOptional() || a.IsRequired() {
			t.Errorf("%s must be computed only", name)
		}
	}
	for _, name := range []string{"environment", "deletion_protection"} {
		if a := sch.Schema.Attributes[name]; !a.IsOptional() || !a.IsComputed() {
			t.Errorf("%s must be optional with a default", name)
		}
	}
}

func TestProjectDataSourceReadsOneProject(t *testing.T) {
	client, _ := projectTestClient(t, "active")
	d := &projectDataSource{client: client}
	var sch datasource.SchemaResponse
	d.Schema(context.Background(), datasource.SchemaRequest{}, &sch)
	typ := sch.Schema.Type().TerraformType(context.Background()).(tftypes.Object)
	vals := map[string]tftypes.Value{}
	for name := range typ.AttributeTypes {
		vals[name] = tftypes.NewValue(tftypes.String, nil)
	}
	vals["id"] = tftypes.NewValue(tftypes.String, projectTestID)
	cfg := tfsdk.Config{Schema: sch.Schema, Raw: tftypes.NewValue(typ, vals)}
	resp := datasource.ReadResponse{State: tfsdk.State{Schema: sch.Schema, Raw: tftypes.NewValue(typ, nil)}}
	d.Read(context.Background(), datasource.ReadRequest{Config: cfg}, &resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("diagnostics: %v", resp.Diagnostics)
	}
	var m projectDataSourceModel
	resp.Diagnostics.Append(resp.State.Get(context.Background(), &m)...)
	if m.Address.ValueString() != "acme-x1.us.skycloakid.com" || m.Region.ValueString() != "us" || m.WorkspaceID.ValueString() != projectTestWorkspace {
		t.Errorf("model = %+v", m)
	}
}

func TestProjectNeedsPlatformKey(t *testing.T) {
	r := gateResource(platformProduct, NewProjectResource)()
	var resp resource.ConfigureResponse
	r.(resource.ResourceWithConfigure).Configure(context.Background(),
		resource.ConfigureRequest{ProviderData: &providerClients{keycloak: &skycloak.Client{}}}, &resp)
	if !resp.Diagnostics.HasError() ||
		!strings.Contains(resp.Diagnostics.Errors()[0].Detail(), "SKYCLOAK_PLATFORM_API_KEY") {
		t.Errorf("want an error naming the environment variable, got %v", resp.Diagnostics)
	}
}

func TestProjectRegionChangeRequiresReplace(t *testing.T) {
	sch := projectResourceSchema(t, &projectResource{})
	attr, ok := sch.Schema.Attributes["region"].(rschema.StringAttribute)
	if !ok {
		t.Fatal("region is not a string attribute")
	}
	raw := projectValue(sch, "Acme", "development", boolPtr(true))
	for _, c := range []struct {
		plan    string
		replace bool
	}{{"eu", true}, {"us", false}} {
		req := planmodifier.StringRequest{
			Path:       path.Root("region"),
			State:      tfsdk.State{Schema: sch.Schema, Raw: raw},
			Plan:       tfsdk.Plan{Schema: sch.Schema, Raw: raw},
			StateValue: types.StringValue("us"),
			PlanValue:  types.StringValue(c.plan),
		}
		resp := &planmodifier.StringResponse{PlanValue: req.PlanValue}
		for _, m := range attr.PlanModifiers {
			m.PlanModifyString(context.Background(), req, resp)
		}
		if resp.RequiresReplace != c.replace {
			t.Errorf("region us to %s: RequiresReplace = %v, want %v", c.plan, resp.RequiresReplace, c.replace)
		}
	}
}

// fakeProjectAPI serves the Platform API calls the project resource makes and
// keeps one project between them.
type fakeProjectAPI struct {
	mu          sync.Mutex
	exists      bool
	displayName string
	environment string
	region      string
	deletes     int
}

func (f *fakeProjectAPI) project() string {
	return `{"id":"` + projectTestID + `","workspaceId":"` + projectTestWorkspace + `","name":"acme-x1","region":"` + f.region + `",` +
		`"environment":"` + f.environment + `","displayName":"` + f.displayName + `","address":"acme-x1.` + f.region + `.skycloakid.com",` +
		`"issuer":"https://acme-x1.` + f.region + `.skycloakid.com","createdAt":"2026-12-01T10:00:00Z","state":"active"}`
}

func (f *fakeProjectAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if r.URL.Path == "/v1/workspaces" {
		_, _ = w.Write([]byte(`{"items":[{"id":"` + projectTestWorkspace + `","name":"Acme","createdAt":"2026-12-01T10:00:00Z","status":"active"}]}`))
		return
	}
	var in map[string]any
	_ = json.NewDecoder(r.Body).Decode(&in)
	str := func(k, def string) string {
		if v, ok := in[k].(string); ok {
			return v
		}
		return def
	}
	switch r.Method {
	case http.MethodPost:
		f.exists = true
		f.displayName, f.region, f.environment = str("displayName", ""), str("region", ""), str("environment", "development")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(f.project()))
	case http.MethodPatch:
		f.displayName, f.environment = str("displayName", f.displayName), str("environment", f.environment)
		_, _ = w.Write([]byte(f.project()))
	case http.MethodDelete:
		f.exists = false
		f.deletes++
		w.WriteHeader(http.StatusNoContent)
	default:
		if !f.exists {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"not found"}}`))
			return
		}
		_, _ = w.Write([]byte(f.project()))
	}
}

func TestProjectLifecycleThroughTerraform(t *testing.T) {
	api := &fakeProjectAPI{}
	srv := httptest.NewTLSServer(api)
	defer srv.Close()

	factories := map[string]func() (tfprotov6.ProviderServer, error){
		"skycloak": providerserver.NewProtocol6WithError(&skycloakProvider{
			version:         "test",
			platformOptions: []skycloak.Option{skycloak.WithHTTPClient(srv.Client())},
		}),
	}
	config := func(name, region, protection string) string {
		extra := ""
		if protection != "" {
			extra = "  deletion_protection = " + protection + "\n"
		}
		return fmt.Sprintf(`
provider "skycloak" {
  platform_endpoint = %q
  platform_api_key  = "pk_test"
}

resource "skycloak_project" "test" {
  display_name = %q
  region       = %q
%s}

data "skycloak_project" "test" {
  id = skycloak_project.test.id
}
`, srv.URL, name, region, extra)
	}
	const addr = "skycloak_project.test"

	tfresource.UnitTest(t, tfresource.TestCase{
		ProtoV6ProviderFactories: factories,
		CheckDestroy: func(*terraform.State) error {
			api.mu.Lock()
			defer api.mu.Unlock()
			if api.exists || api.deletes != 2 {
				return fmt.Errorf("project exists = %v, deletes = %d", api.exists, api.deletes)
			}
			return nil
		},
		Steps: []tfresource.TestStep{
			{
				Config: config("Acme", "us", ""),
				Check: tfresource.ComposeAggregateTestCheckFunc(
					tfresource.TestCheckResourceAttr(addr, "id", projectTestID),
					tfresource.TestCheckResourceAttr(addr, "deletion_protection", "true"),
					tfresource.TestCheckResourceAttr(addr, "environment", "development"),
					tfresource.TestCheckResourceAttr(addr, "address", "acme-x1.us.skycloakid.com"),
					tfresource.TestCheckResourceAttr(addr, "state", "active"),
				),
			},
			{
				ResourceName:            addr,
				ImportState:             true,
				ImportStateId:           projectTestID,
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: nil,
			},
			{
				Config:      config("Acme", "us", "true") + "\n",
				Destroy:     true,
				ExpectError: regexp.MustCompile(`deletion_protection = false`),
			},
			{
				Config: config("Acme Renamed", "us", "false"),
				Check: tfresource.ComposeAggregateTestCheckFunc(
					tfresource.TestCheckResourceAttr(addr, "display_name", "Acme Renamed"),
					tfresource.TestCheckResourceAttr(addr, "deletion_protection", "false"),
				),
			},
			{
				Config: config("Acme Renamed", "eu", "false"),
				Check: tfresource.ComposeAggregateTestCheckFunc(
					tfresource.TestCheckResourceAttr(addr, "region", "eu"),
					tfresource.TestCheckResourceAttr("data.skycloak_project.test", "address", "acme-x1.eu.skycloakid.com"),
					tfresource.TestCheckResourceAttr("data.skycloak_project.test", "display_name", "Acme Renamed"),
				),
			},
		},
	})
}
