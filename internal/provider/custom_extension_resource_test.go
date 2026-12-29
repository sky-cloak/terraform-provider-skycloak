package provider

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/defaults"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	tfresource "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"

	"github.com/sky-cloak/terraform-provider-skycloak/internal/skycloak"
)

const testExtensionID = "55555555-5555-5555-5555-555555555555"

// fakeExtensionAPI is a scripted extension catalog. An upload or a publish
// puts the extension in "scanning"; each following GET takes the next scripted
// status, and the last one repeats.
type fakeExtensionAPI struct {
	mu        sync.Mutex
	version   string
	previous  []string
	status    string
	message   string
	script    []string // statuses for the GETs that follow a write
	gets      int
	uploads   int
	publishes int
	patches   int
	writes    int
	// patchFails refuses every PATCH.
	patchFails bool
	// onGet, when set, runs once before the first GET that follows a write
	// (while the scan runs), for example to publish another JAR meanwhile.
	onGet func(a *fakeExtensionAPI)
}

func (a *fakeExtensionAPI) body() string {
	prev := make([]string, 0, len(a.previous))
	for i, v := range a.previous {
		prev = append(prev, fmt.Sprintf(`{"version":%q,"created_at":"2026-01-0%dT00:00:00Z"}`, v, i+1))
	}
	st, msg := "null", "null"
	if a.status != "" {
		st = fmt.Sprintf("%q", a.status)
	}
	if a.message != "" {
		msg = fmt.Sprintf("%q", a.message)
	}
	return fmt.Sprintf(`{"id":%q,"name":"Magic Link","description":null,"source":"custom","version":%q,"previous_versions":[%s],`+
		`"keycloak_versions":["26"],"documentation_url":null,"repository_url":null,"icon_url":null,`+
		`"created_at":"2026-01-01T00:00:00Z","updated_at":"2026-03-01T00:00:%02dZ","uploaded_at":"2026-01-01T00:00:00Z",`+
		`"parameter_type":"env","parameters":[],"file_size_bytes":10,"original_jar_name":"a.jar","quick_start_steps":null,`+
		`"usage_notes":null,"scan_message":%s,"scan_status":%s}`,
		testExtensionID, a.version, strings.Join(prev, ","), a.writes%60, msg, st)
}

// write records a change. A publish replaces the active JAR and archives the
// previous active version. The publish endpoint refuses a reused version, so
// a direct call with the same version stands for another client writing the
// extension. The
// first upload has nothing to archive.
func (a *fakeExtensionAPI) write(version string, publish bool) {
	a.writes++
	if !publish {
		return
	}
	if a.version != "" {
		a.previous = append(a.previous, a.version)
	}
	if version != "" {
		a.version = version
	}
}

func (a *fakeExtensionAPI) scanStarted() {
	a.status = "scanning"
	a.message = ""
}

func (a *fakeExtensionAPI) server(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		defer a.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/extensions":
			a.uploads++
			a.write("1.0.0", true)
			a.scanStarted()
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(a.body()))
		case r.Method == http.MethodGet && r.URL.Path == "/extensions/"+testExtensionID:
			a.gets++
			if hook := a.onGet; hook != nil && a.status == "scanning" {
				a.onGet = nil
				hook(a)
			}
			if a.status == "scanning" && len(a.script) > 0 {
				a.status = a.script[0]
				if len(a.script) > 1 {
					a.script = a.script[1:]
				}
				if a.status == "rejected" || a.status == "failed" {
					a.message = "Signature Eicar found"
				}
			}
			_, _ = w.Write([]byte(a.body()))
		case r.Method == http.MethodPost && r.URL.Path == "/extensions/"+testExtensionID+"/versions":
			version := a.nextVersion(r)
			// The API accepts each version once.
			if version == a.version || slices.Contains(a.previous, version) {
				w.Header().Set("Content-Type", "application/problem+json")
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = fmt.Fprintf(w, `{"title":"Validation Error","status":422,"detail":"version %s has already been used"}`, version)
				return
			}
			a.publishes++
			a.write(version, true)
			a.scanStarted()
			_, _ = w.Write([]byte(a.body()))
		case r.Method == http.MethodPatch && r.URL.Path == "/extensions/"+testExtensionID:
			a.patches++
			if a.patchFails {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			a.write("", false)
			_, _ = w.Write([]byte(a.body()))
		case r.Method == http.MethodDelete && r.URL.Path == "/extensions/"+testExtensionID:
			a.version, a.previous, a.status, a.message = "", nil, "", ""
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
}

// nextVersion reads the version out of a publish request's metadata part.
func (a *fakeExtensionAPI) nextVersion(r *http.Request) string {
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		return ""
	}
	for _, f := range r.MultipartForm.File["metadata"] {
		fh, err := f.Open()
		if err != nil {
			return ""
		}
		buf := make([]byte, 256)
		n, _ := fh.Read(buf)
		_ = fh.Close()
		s := string(buf[:n])
		if i := strings.Index(s, `"version":"`); i >= 0 {
			rest := s[i+len(`"version":"`):]
			return rest[:strings.Index(rest, `"`)]
		}
	}
	for _, v := range r.MultipartForm.Value["metadata"] {
		if i := strings.Index(v, `"version":"`); i >= 0 {
			rest := v[i+len(`"version":"`):]
			return rest[:strings.Index(rest, `"`)]
		}
	}
	return ""
}

func extensionSchema(t *testing.T) schema.Schema {
	t.Helper()
	var resp resource.SchemaResponse
	(&customExtensionResource{}).Schema(context.Background(), resource.SchemaRequest{}, &resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("schema diagnostics: %v", resp.Diagnostics)
	}
	return resp.Schema
}

func extensionRaw(t *testing.T, s schema.Schema, m customExtensionModel) tftypes.Value {
	t.Helper()
	st := tfsdk.State{Schema: s, Raw: tftypes.NewValue(s.Type().TerraformType(context.Background()), nil)}
	if diags := st.Set(context.Background(), m); diags.HasError() {
		t.Fatalf("set state: %v", diags)
	}
	return st.Raw
}

var extensionVersionObject = types.ObjectType{AttrTypes: extensionVersionAttrTypes}

// extensionPlan is a plan whose API-owned attributes are unknown.
func extensionPlan(jar, sha, version, waitFor string) customExtensionModel {
	return customExtensionModel{
		ID:              types.StringUnknown(),
		Jar:             types.StringValue(jar),
		ContentSHA256:   types.StringValue(sha),
		Name:            types.StringValue("Magic Link"),
		KeycloakVersion: types.StringValue("26"),
		Version:         types.StringValue(version),
		WaitFor:         types.StringValue(waitFor),
		Source:          types.StringUnknown(),
		ScanStatus:      types.StringUnknown(),
		ScanMessage:     types.StringUnknown(),
		LatestVersion:   types.StringUnknown(),
		Versions:        types.ListUnknown(extensionVersionObject),
		CreatedAt:       types.StringUnknown(),
		UpdatedAt:       types.StringUnknown(),
	}
}

// extensionState is the state an earlier apply left.
func extensionState(jar, sha, version, waitFor string) customExtensionModel {
	m := extensionPlan(jar, sha, version, waitFor)
	m.ID = types.StringValue(testExtensionID)
	m.Source = types.StringValue("custom")
	m.ScanStatus = types.StringValue("ready")
	m.ScanMessage = types.StringNull()
	m.LatestVersion = types.StringValue(version)
	m.Versions = types.ListValueMust(extensionVersionObject, []attr.Value{})
	m.CreatedAt = types.StringValue("2026-01-01T00:00:00Z")
	m.UpdatedAt = types.StringValue("2026-03-01T00:00:00Z")
	return m
}

func extensionJar(t *testing.T, content string) (string, string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "ext.jar")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	sum, err := fileSHA256(p)
	if err != nil {
		t.Fatal(err)
	}
	return p, sum
}

func extensionResource(endpoint string) *customExtensionResource {
	return &customExtensionResource{client: skycloak.New(endpoint, "sk_sc_test_aaa_bbb", "")}
}

func shortExtensionScanPoll(t *testing.T) {
	t.Helper()
	old := skycloak.ExtensionScanPollInterval
	skycloak.ExtensionScanPollInterval = time.Millisecond
	setExtensionScanTimeout(t, 3*time.Second) // a wait that never ends fails fast
	t.Cleanup(func() { skycloak.ExtensionScanPollInterval = old })
}

// setExtensionScanTimeout overrides the wait bound for one test.
func setExtensionScanTimeout(t *testing.T, d time.Duration) {
	t.Helper()
	old := extensionScanTimeout
	extensionScanTimeout = d
	t.Cleanup(func() { extensionScanTimeout = old })
}

func runExtensionCreate(t *testing.T, endpoint string, plan customExtensionModel) (customExtensionModel, resource.CreateResponse) {
	t.Helper()
	s := extensionSchema(t)
	req := resource.CreateRequest{Plan: tfsdk.Plan{Schema: s, Raw: extensionRaw(t, s, plan)}}
	resp := resource.CreateResponse{State: tfsdk.State{Schema: s, Raw: tftypes.NewValue(s.Type().TerraformType(context.Background()), nil)}}
	extensionResource(endpoint).Create(context.Background(), req, &resp)
	var out customExtensionModel
	if !resp.State.Raw.IsNull() {
		resp.State.Get(context.Background(), &out)
	}
	return out, resp
}

func runExtensionUpdate(t *testing.T, endpoint string, state, plan customExtensionModel) (customExtensionModel, resource.UpdateResponse) {
	t.Helper()
	plan.ID = state.ID // the plan keeps the known id, as UseStateForUnknown does
	s := extensionSchema(t)
	req := resource.UpdateRequest{
		Plan:  tfsdk.Plan{Schema: s, Raw: extensionRaw(t, s, plan)},
		State: tfsdk.State{Schema: s, Raw: extensionRaw(t, s, state)},
	}
	resp := resource.UpdateResponse{State: tfsdk.State{Schema: s, Raw: req.State.Raw}}
	extensionResource(endpoint).Update(context.Background(), req, &resp)
	var out customExtensionModel
	resp.State.Get(context.Background(), &out)
	return out, resp
}

func TestCustomExtensionSchema(t *testing.T) {
	s := extensionSchema(t)
	if diags := s.ValidateImplementation(context.Background()); diags.HasError() {
		t.Fatalf("schema implementation: %v", diags)
	}
	for _, name := range []string{"latest_available_version", "available_versions", "scan_message"} {
		a, ok := s.Attributes[name]
		if !ok || !a.IsComputed() || a.IsOptional() || a.IsRequired() {
			t.Errorf("%s must be computed only", name)
		}
	}
	w, ok := s.Attributes["wait_for"].(schema.StringAttribute)
	if !ok || !w.Optional || !w.Computed || w.Default == nil || len(w.Validators) != 1 {
		t.Fatalf("wait_for must be optional, computed, defaulted and validated: %+v", w)
	}
	var def defaults.StringResponse
	w.Default.DefaultString(context.Background(), defaults.StringRequest{}, &def)
	if def.PlanValue.ValueString() != "none" {
		t.Errorf("wait_for default = %q, want none", def.PlanValue.ValueString())
	}
	for value, wantErr := range map[string]bool{"none": false, "scan": false, "bogus": true, "": true} {
		var vresp validator.StringResponse
		w.Validators[0].ValidateString(context.Background(), validator.StringRequest{Path: path.Root("wait_for"), ConfigValue: types.StringValue(value)}, &vresp)
		if vresp.Diagnostics.HasError() != wantErr {
			t.Errorf("wait_for = %q: rejected = %v, want %v", value, vresp.Diagnostics.HasError(), wantErr)
		}
	}
}

func TestCustomExtensionCreateWaitsForScan(t *testing.T) {
	shortExtensionScanPoll(t)
	jar, sum := extensionJar(t, "jar")
	api := &fakeExtensionAPI{script: []string{"scanning", "scanning", "ready"}}
	srv := api.server(t)
	defer srv.Close()

	got, resp := runExtensionCreate(t, srv.URL, extensionPlan(jar, sum, "1.0.0", "scan"))
	if resp.Diagnostics.HasError() {
		t.Fatalf("diagnostics: %v", resp.Diagnostics)
	}
	if api.gets != 3 {
		t.Errorf("GETs = %d, want 3", api.gets)
	}
	if got.ScanStatus.ValueString() != "ready" || got.ID.ValueString() != testExtensionID || got.WaitFor.ValueString() != "scan" {
		t.Errorf("state = %+v", got)
	}
}

func TestCustomExtensionCreateRejectedScanIsTracked(t *testing.T) {
	shortExtensionScanPoll(t)
	jar, sum := extensionJar(t, "jar")
	api := &fakeExtensionAPI{script: []string{"scanning", "rejected"}}
	srv := api.server(t)
	defer srv.Close()

	got, resp := runExtensionCreate(t, srv.URL, extensionPlan(jar, sum, "1.0.0", "scan"))
	if !resp.Diagnostics.HasError() || !strings.Contains(resp.Diagnostics.Errors()[0].Detail(), "Signature Eicar found") {
		t.Fatalf("expected an error carrying the scan message, got %v", resp.Diagnostics)
	}
	if got.ID.ValueString() != testExtensionID || got.ScanStatus.ValueString() != "rejected" || got.ScanMessage.ValueString() != "Signature Eicar found" {
		t.Errorf("a rejected extension must stay in state so it can be replaced or destroyed: %+v", got)
	}
	if got.ContentSHA256.ValueString() != sum {
		t.Errorf("content_sha256 = %q, want %q", got.ContentSHA256.ValueString(), sum)
	}
}

func TestCustomExtensionWaitForNoneNeverPolls(t *testing.T) {
	jar, sum := extensionJar(t, "jar")
	api := &fakeExtensionAPI{script: []string{"ready"}}
	srv := api.server(t)
	defer srv.Close()

	got, resp := runExtensionCreate(t, srv.URL, extensionPlan(jar, sum, "1.0.0", "none"))
	if resp.Diagnostics.HasError() {
		t.Fatalf("diagnostics: %v", resp.Diagnostics)
	}
	if api.gets != 0 {
		t.Errorf("GETs = %d, want 0", api.gets)
	}
	if got.ScanStatus.ValueString() != "scanning" {
		t.Errorf("scan_status = %q, want what the upload returned", got.ScanStatus.ValueString())
	}

	// An update that publishes a new version does not poll either.
	jar2, sum2 := extensionJar(t, "jar2")
	if _, resp := runExtensionUpdate(t, srv.URL, extensionState(jar, sum, "1.0.0", "none"), extensionPlan(jar2, sum2, "1.1.0", "none")); resp.Diagnostics.HasError() {
		t.Fatalf("diagnostics: %v", resp.Diagnostics)
	}
	if api.gets != 0 || api.publishes != 1 {
		t.Errorf("GETs = %d, publishes = %d, want 0 and 1", api.gets, api.publishes)
	}
}

func TestCustomExtensionUpdateWaitsOnlyWhenPublishing(t *testing.T) {
	shortExtensionScanPoll(t)
	jar, sum := extensionJar(t, "jar")
	jar2, sum2 := extensionJar(t, "jar2")
	api := &fakeExtensionAPI{version: "1.0.0", status: "ready", script: []string{"scanning", "ready"}}
	srv := api.server(t)
	defer srv.Close()

	// A metadata-only update must not wait.
	described := extensionPlan(jar, sum, "1.0.0", "scan")
	described.Description = types.StringValue("Passwordless login")
	if _, resp := runExtensionUpdate(t, srv.URL, extensionState(jar, sum, "1.0.0", "scan"), described); resp.Diagnostics.HasError() {
		t.Fatalf("diagnostics: %v", resp.Diagnostics)
	}
	if api.gets != 0 || api.publishes != 0 || api.patches != 1 {
		t.Fatalf("GETs = %d, publishes = %d, patches = %d, want 0, 0, 1", api.gets, api.publishes, api.patches)
	}

	got, resp := runExtensionUpdate(t, srv.URL, extensionState(jar, sum, "1.0.0", "scan"), extensionPlan(jar2, sum2, "1.1.0", "scan"))
	if resp.Diagnostics.HasError() {
		t.Fatalf("diagnostics: %v", resp.Diagnostics)
	}
	if api.publishes != 1 || api.gets != 2 {
		t.Errorf("publishes = %d, GETs = %d, want 1 and 2", api.publishes, api.gets)
	}
	if got.ScanStatus.ValueString() != "ready" || got.LatestVersion.ValueString() != "1.1.0" {
		t.Errorf("state = %+v", got)
	}
}

func TestCustomExtensionUpdateRejectedScanIsTracked(t *testing.T) {
	shortExtensionScanPoll(t)
	jar, sum := extensionJar(t, "jar")
	jar2, sum2 := extensionJar(t, "jar2")
	api := &fakeExtensionAPI{version: "1.0.0", status: "ready", script: []string{"failed"}}
	srv := api.server(t)
	defer srv.Close()

	got, resp := runExtensionUpdate(t, srv.URL, extensionState(jar, sum, "1.0.0", "scan"), extensionPlan(jar2, sum2, "1.1.0", "scan"))
	if !resp.Diagnostics.HasError() {
		t.Fatal("expected an error for a failed scan")
	}
	if d := resp.Diagnostics.Errors()[0].Detail(); !strings.Contains(d, "ended with status failed") {
		t.Errorf("detail = %q, want the scan to end with status failed", d)
	}
	if got.ScanStatus.ValueString() != "failed" || got.ContentSHA256.ValueString() != sum2 || got.Version.ValueString() != "1.1.0" {
		t.Errorf("the published version must be recorded: %+v", got)
	}
}

func TestCustomExtensionAvailableVersionsNewestFirst(t *testing.T) {
	api := &fakeExtensionAPI{version: "1.2.0", previous: []string{"1.0.0", "1.1.0"}, status: "ready"}
	srv := api.server(t)
	defer srv.Close()

	s := extensionSchema(t)
	state := extensionState("x", "abc", "1.2.0", "none")
	raw := extensionRaw(t, s, state)
	resp := resource.ReadResponse{State: tfsdk.State{Schema: s, Raw: raw}}
	extensionResource(srv.URL).Read(context.Background(), resource.ReadRequest{State: tfsdk.State{Schema: s, Raw: raw}}, &resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("diagnostics: %v", resp.Diagnostics)
	}
	var got customExtensionModel
	resp.State.Get(context.Background(), &got)
	var versions []struct {
		Version   types.String `tfsdk:"version"`
		CreatedAt types.String `tfsdk:"created_at"`
	}
	if diags := got.Versions.ElementsAs(context.Background(), &versions, false); diags.HasError() {
		t.Fatal(diags)
	}
	if len(versions) != 3 || versions[0].Version.ValueString() != "1.2.0" || versions[1].Version.ValueString() != "1.1.0" || versions[2].Version.ValueString() != "1.0.0" {
		t.Fatalf("available_versions = %+v, want 1.2.0, 1.1.0, 1.0.0", versions)
	}
	if !versions[0].CreatedAt.IsNull() || versions[1].CreatedAt.ValueString() != "2026-01-02T00:00:00Z" {
		t.Errorf("created_at values = %+v", versions)
	}
	if got.LatestVersion.ValueString() != "1.2.0" {
		t.Errorf("latest_available_version = %q", got.LatestVersion.ValueString())
	}
}

func TestCustomExtensionReadFillsMissingWaitFor(t *testing.T) {
	api := &fakeExtensionAPI{version: "1.0.0", status: "ready"}
	srv := api.server(t)
	defer srv.Close()

	s := extensionSchema(t)
	state := extensionState("x", "abc", "1.0.0", "none")
	state.WaitFor = types.StringNull() // state from before the attribute existed
	raw := extensionRaw(t, s, state)
	resp := resource.ReadResponse{State: tfsdk.State{Schema: s, Raw: raw}}
	extensionResource(srv.URL).Read(context.Background(), resource.ReadRequest{State: tfsdk.State{Schema: s, Raw: raw}}, &resp)
	var got customExtensionModel
	resp.State.Get(context.Background(), &got)
	if got.WaitFor.ValueString() != "none" {
		t.Fatalf("wait_for = %v, want none so existing configurations plan no change", got.WaitFor)
	}
}

func extensionConfig(endpoint, jar, version, extra string) string {
	return fmt.Sprintf(`
provider "skycloak" {
  endpoint = %q
  api_key  = "unused"
}

resource "skycloak_custom_extension" "test" {
  jar              = %q
  name             = "Magic Link"
  keycloak_version = "26"
  version          = %q
  parameter_type   = "env"
%s}
`, endpoint, jar, version, extra)
}

// TestCustomExtensionResourceReplacesJarInPlace changes the JAR bytes at the
// same path. The API refuses them under the same version and accepts them under
// a new one. An unchanged configuration must plan no change, with and without
// wait_for.
func TestCustomExtensionResourceReplacesJarInPlace(t *testing.T) {
	shortExtensionScanPoll(t)
	jar, _ := extensionJar(t, "first")
	// The second poll reads "ready", so a refresh after a write settles.
	api := &fakeExtensionAPI{script: []string{"ready"}}
	srv := api.server(t)
	defer srv.Close()

	addr := "skycloak_custom_extension.test"
	emptyPlan := tfresource.ConfigPlanChecks{PostApplyPostRefresh: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()}}
	tfresource.UnitTest(t, tfresource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []tfresource.TestStep{
			{
				// No wait_for in the configuration: the default plans no change.
				Config:           extensionConfig(srv.URL, jar, "1.0.0", ""),
				ConfigPlanChecks: emptyPlan,
				Check: tfresource.ComposeAggregateTestCheckFunc(
					tfresource.TestCheckResourceAttr(addr, "wait_for", "none"),
					tfresource.TestCheckResourceAttr(addr, "latest_available_version", "1.0.0"),
					tfresource.TestCheckResourceAttr(addr, "available_versions.#", "1"),
					tfresource.TestCheckResourceAttr(addr, "scan_status", "scanning"),
				),
			},
			{
				PreConfig: func() {
					if err := os.WriteFile(jar, []byte("second"), 0o600); err != nil {
						t.Fatal(err)
					}
				},
				Config:      extensionConfig(srv.URL, jar, "1.0.0", ""),
				ExpectError: regexp.MustCompile(`has already been used`),
			},
			{
				// The same JAR under a new version publishes, and wait_for = "scan"
				// waits for the scan.
				Config: extensionConfig(srv.URL, jar, "1.1.0", "  wait_for         = \"scan\"\n"),
				ConfigPlanChecks: tfresource.ConfigPlanChecks{
					PostApplyPostRefresh: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
				Check: tfresource.ComposeAggregateTestCheckFunc(
					tfresource.TestCheckResourceAttr(addr, "scan_status", "ready"),
					tfresource.TestCheckResourceAttr(addr, "latest_available_version", "1.1.0"),
					tfresource.TestCheckResourceAttr(addr, "available_versions.#", "2"),
					tfresource.TestCheckResourceAttr(addr, "available_versions.0.version", "1.1.0"),
					tfresource.TestCheckResourceAttr(addr, "available_versions.1.version", "1.0.0"),
				),
			},
			{
				ResourceName:            addr,
				ImportState:             true,
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"jar", "content_sha256", "wait_for", "keycloak_version", "version"},
			},
		},
	})
}

// TestCustomExtensionModifyPlanMarksAPIOwnedUnknown pins every attribute the
// plan fix marks unknown when the JAR changes at an unchanged version, and
// that nothing is marked when the JAR and version are unchanged.
func TestCustomExtensionModifyPlanMarksAPIOwnedUnknown(t *testing.T) {
	ctx := context.Background()
	s := extensionSchema(t)
	oldJar, oldSum := extensionJar(t, "old")
	newJar, _ := extensionJar(t, "new")

	state := extensionState(oldJar, oldSum, "1.0.0", "none")
	state.ScanStatus = types.StringValue("rejected")
	state.ScanMessage = types.StringValue("Signature Eicar found")
	state.Versions = types.ListValueMust(extensionVersionObject, []attr.Value{extensionVersionValue("1.0.0", "")})

	run := func(jar string) resource.ModifyPlanResponse {
		plan := state
		plan.Jar = types.StringValue(jar)
		req := resource.ModifyPlanRequest{
			Plan:  tfsdk.Plan{Schema: s, Raw: extensionRaw(t, s, plan)},
			State: tfsdk.State{Schema: s, Raw: extensionRaw(t, s, state)},
		}
		resp := resource.ModifyPlanResponse{Plan: tfsdk.Plan{Schema: s, Raw: req.Plan.Raw}}
		(&customExtensionResource{}).ModifyPlan(ctx, req, &resp)
		if resp.Diagnostics.HasError() {
			t.Fatalf("diagnostics: %v", resp.Diagnostics)
		}
		return resp
	}
	names := []string{"scan_status", "scan_message", "updated_at", "latest_available_version"}

	changed := run(newJar)
	for _, name := range names {
		var v types.String
		changed.Plan.GetAttribute(ctx, path.Root(name), &v)
		if !v.IsUnknown() {
			t.Errorf("%s = %v, want unknown when the JAR changes", name, v)
		}
	}
	var list types.List
	changed.Plan.GetAttribute(ctx, path.Root("available_versions"), &list)
	if !list.IsUnknown() {
		t.Errorf("available_versions = %v, want unknown when the JAR changes", list)
	}

	unchanged := run(oldJar)
	want := map[string]types.String{
		"scan_status": state.ScanStatus, "scan_message": state.ScanMessage,
		"updated_at": state.UpdatedAt, "latest_available_version": state.LatestVersion,
	}
	for _, name := range names {
		var v types.String
		unchanged.Plan.GetAttribute(ctx, path.Root(name), &v)
		if !v.Equal(want[name]) {
			t.Errorf("%s = %v, want %v when nothing changes", name, v, want[name])
		}
	}
	unchanged.Plan.GetAttribute(ctx, path.Root("available_versions"), &list)
	if !list.Equal(state.Versions) {
		t.Errorf("available_versions = %v, want %v when nothing changes", list, state.Versions)
	}
}

// TestCustomExtensionResourceReplacesRejectedJarInPlace starts from a rejected
// scan with a message and publishes a new JAR at the same path under a new
// version. The apply must not report an inconsistent result, and the message
// must be cleared.
func TestCustomExtensionResourceReplacesRejectedJarInPlace(t *testing.T) {
	shortExtensionScanPoll(t)
	jar, _ := extensionJar(t, "first")
	api := &fakeExtensionAPI{script: []string{"rejected"}}
	srv := api.server(t)
	defer srv.Close()

	addr := "skycloak_custom_extension.test"
	tfresource.UnitTest(t, tfresource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []tfresource.TestStep{
			{Config: extensionConfig(srv.URL, jar, "1.0.0", "")},
			{
				// An apply with no change refreshes the state: the rejection and
				// its message are stored.
				Config: extensionConfig(srv.URL, jar, "1.0.0", ""),
				Check: tfresource.ComposeAggregateTestCheckFunc(
					tfresource.TestCheckResourceAttr(addr, "scan_status", "rejected"),
					tfresource.TestCheckResourceAttr(addr, "scan_message", "Signature Eicar found"),
				),
			},
			{
				PreConfig: func() {
					if err := os.WriteFile(jar, []byte("second"), 0o600); err != nil {
						t.Fatal(err)
					}
					api.mu.Lock()
					defer api.mu.Unlock()
					api.script = []string{"ready"}
				},
				Config: extensionConfig(srv.URL, jar, "1.1.0", ""),
				ConfigPlanChecks: tfresource.ConfigPlanChecks{
					PreApply:             []plancheck.PlanCheck{plancheck.ExpectResourceAction(addr, plancheck.ResourceActionUpdate)},
					PostApplyPostRefresh: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
				Check: tfresource.ComposeAggregateTestCheckFunc(
					tfresource.TestCheckResourceAttr(addr, "scan_status", "scanning"),
					tfresource.TestCheckNoResourceAttr(addr, "scan_message"),
				),
			},
		},
	})
}

// TestCustomExtensionResourceRejectedCreateIsReplaced pins the documented
// behaviour: a create whose scan is rejected fails the apply, keeps the
// extension in state, and the next plan replaces it.
func TestCustomExtensionResourceRejectedCreateIsReplaced(t *testing.T) {
	shortExtensionScanPoll(t)
	jar, _ := extensionJar(t, "first")
	api := &fakeExtensionAPI{script: []string{"rejected"}}
	srv := api.server(t)
	defer srv.Close()

	addr := "skycloak_custom_extension.test"
	config := extensionConfig(srv.URL, jar, "1.0.0", "  wait_for         = \"scan\"\n")
	tfresource.UnitTest(t, tfresource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []tfresource.TestStep{
			{Config: config, ExpectError: regexp.MustCompile(`Extension scan not ready`)},
			{
				PreConfig: func() {
					api.mu.Lock()
					defer api.mu.Unlock()
					api.script = []string{"ready"}
				},
				Config: config,
				ConfigPlanChecks: tfresource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(addr, plancheck.ResourceActionDestroyBeforeCreate)},
				},
				Check: tfresource.TestCheckResourceAttr(addr, "scan_status", "ready"),
			},
		},
	})
}

func TestCustomExtensionResourceRejectsUnknownWaitFor(t *testing.T) {
	jar, _ := extensionJar(t, "jar")
	for _, value := range []string{"none", "scan"} {
		t.Run(value, func(t *testing.T) {
			tfresource.UnitTest(t, tfresource.TestCase{
				ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
				Steps: []tfresource.TestStep{{
					Config:             extensionConfig("http://127.0.0.1:1", jar, "1.0.0", fmt.Sprintf("  wait_for         = %q\n", value)),
					PlanOnly:           true,
					ExpectNonEmptyPlan: true,
				}},
			})
		})
	}
	tfresource.UnitTest(t, tfresource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []tfresource.TestStep{{
			Config:      extensionConfig("http://127.0.0.1:1", jar, "1.0.0", "  wait_for         = \"bogus\"\n"),
			PlanOnly:    true,
			ExpectError: regexp.MustCompile(`value must be one of`),
		}},
	})
}

func TestCustomExtensionCreateStuckScanIsTracked(t *testing.T) {
	shortExtensionScanPoll(t)
	setExtensionScanTimeout(t, 200*time.Millisecond)
	jar, sum := extensionJar(t, "jar")
	api := &fakeExtensionAPI{script: []string{"scanning"}}
	srv := api.server(t)
	defer srv.Close()

	got, resp := runExtensionCreate(t, srv.URL, extensionPlan(jar, sum, "1.0.0", "scan"))
	if !resp.Diagnostics.HasError() {
		t.Fatal("expected an error when the scan never ends")
	}
	e := resp.Diagnostics.Errors()[0]
	if e.Summary() != "Extension scan not ready" || !strings.Contains(e.Detail(), "last status: scanning") {
		t.Errorf("error = %q: %q, want the title and the last status", e.Summary(), e.Detail())
	}
	if got.ID.ValueString() != testExtensionID || got.ScanStatus.ValueString() != "scanning" {
		t.Errorf("the extension must stay in state: %+v", got)
	}
}

func readExtension(t *testing.T, api *fakeExtensionAPI, state customExtensionModel) customExtensionModel {
	t.Helper()
	srv := api.server(t)
	defer srv.Close()
	s := extensionSchema(t)
	raw := extensionRaw(t, s, state)
	resp := resource.ReadResponse{State: tfsdk.State{Schema: s, Raw: raw}}
	extensionResource(srv.URL).Read(context.Background(), resource.ReadRequest{State: tfsdk.State{Schema: s, Raw: raw}}, &resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("diagnostics: %v", resp.Diagnostics)
	}
	var got customExtensionModel
	resp.State.Get(context.Background(), &got)
	return got
}

func TestCustomExtensionReadStoresScanMessage(t *testing.T) {
	api := &fakeExtensionAPI{version: "1.0.0", status: "rejected", message: "Signature Eicar found"}
	got := readExtension(t, api, extensionState("x", "abc", "1.0.0", "none"))
	if got.ScanStatus.ValueString() != "rejected" || got.ScanMessage.ValueString() != "Signature Eicar found" {
		t.Fatalf("scan_status = %v, scan_message = %v", got.ScanStatus, got.ScanMessage)
	}
}

func TestCustomExtensionLatestVersionFollowsTheAPI(t *testing.T) {
	api := &fakeExtensionAPI{version: "1.2.0", status: "ready"}
	got := readExtension(t, api, extensionState("x", "abc", "1.0.0", "none"))
	if got.LatestVersion.ValueString() != "1.2.0" {
		t.Errorf("latest_available_version = %v, want 1.2.0", got.LatestVersion)
	}
	if got.Version.ValueString() != "1.0.0" {
		t.Errorf("version = %v, the configured version must stay as it is", got.Version)
	}
}

// concurrentPublish is an onGet hook: another client publishes version 9.9.9,
// whose scan is already ready.
func concurrentPublish(a *fakeExtensionAPI) {
	a.write("9.9.9", true)
	a.status, a.message = "ready", ""
}

// TestCustomExtensionUpdateSupersededBySameJarFails publishes the same
// version, with the same size and file name, while an update waits for its
// scan. Only the version history tells the two publishes apart.
func TestCustomExtensionUpdateSupersededBySameJarFails(t *testing.T) {
	shortExtensionScanPoll(t)
	jar, sum := extensionJar(t, "jar")
	jar2, sum2 := extensionJar(t, "jar2")
	api := &fakeExtensionAPI{version: "1.0.0", status: "ready", script: []string{"scanning"}}
	api.onGet = func(a *fakeExtensionAPI) {
		a.write(a.version, true) // the same version again, archiving the active one
		a.status, a.message = "ready", ""
	}
	srv := api.server(t)
	defer srv.Close()

	got, resp := runExtensionUpdate(t, srv.URL, extensionState(jar, sum, "1.0.0", "scan"), extensionPlan(jar2, sum2, "1.1.0", "scan"))
	if !resp.Diagnostics.HasError() || !strings.Contains(resp.Diagnostics.Errors()[0].Detail(), "replaced by another publish") {
		t.Fatalf("expected the apply to fail when the same JAR is published again, got %v", resp.Diagnostics)
	}
	if got.Version.ValueString() != "1.0.0" || got.ContentSHA256.ValueString() != sum {
		t.Errorf("the previous version and hash must stay in state so the next plan publishes again: %+v", got)
	}
}

func TestCustomExtensionCreateSupersededScanFails(t *testing.T) {
	shortExtensionScanPoll(t)
	jar, sum := extensionJar(t, "jar")
	api := &fakeExtensionAPI{script: []string{"scanning"}, onGet: concurrentPublish}
	srv := api.server(t)
	defer srv.Close()

	got, resp := runExtensionCreate(t, srv.URL, extensionPlan(jar, sum, "1.0.0", "scan"))
	if !resp.Diagnostics.HasError() || !strings.Contains(resp.Diagnostics.Errors()[0].Detail(), "replaced by another publish") {
		t.Fatalf("expected the apply to fail when another publish replaces the JAR, got %v", resp.Diagnostics)
	}
	if got.ID.ValueString() != testExtensionID || got.LatestVersion.ValueString() != "9.9.9" {
		t.Errorf("the extension must stay in state with what the API holds: %+v", got)
	}
}

// TestCustomExtensionResourceSupersededPublishIsRetried publishes another JAR
// while an update waits for its scan. The apply must fail and the next plan
// must still show the publish. It needs a new version, since the API accepts
// each version once.
func TestCustomExtensionResourceSupersededPublishIsRetried(t *testing.T) {
	shortExtensionScanPoll(t)
	jar, _ := extensionJar(t, "first")
	api := &fakeExtensionAPI{script: []string{"ready"}}
	srv := api.server(t)
	defer srv.Close()

	addr := "skycloak_custom_extension.test"
	scan := "  wait_for         = \"scan\"\n"
	tfresource.UnitTest(t, tfresource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []tfresource.TestStep{
			{Config: extensionConfig(srv.URL, jar, "1.0.0", scan)},
			{
				PreConfig: func() {
					api.mu.Lock()
					defer api.mu.Unlock()
					api.onGet = concurrentPublish
				},
				Config:      extensionConfig(srv.URL, jar, "1.1.0", scan),
				ExpectError: regexp.MustCompile(`replaced by another publish`),
			},
			{
				// The state kept the previous version, so the plan publishes
				// again. This update already used 1.1.0.
				Config:      extensionConfig(srv.URL, jar, "1.1.0", scan),
				ExpectError: regexp.MustCompile(`has already been used`),
			},
			{
				Config: extensionConfig(srv.URL, jar, "1.2.0", scan),
				ConfigPlanChecks: tfresource.ConfigPlanChecks{
					PreApply:             []plancheck.PlanCheck{plancheck.ExpectResourceAction(addr, plancheck.ResourceActionUpdate)},
					PostApplyPostRefresh: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
				Check: tfresource.ComposeAggregateTestCheckFunc(
					tfresource.TestCheckResourceAttr(addr, "version", "1.2.0"),
					tfresource.TestCheckResourceAttr(addr, "latest_available_version", "1.2.0"),
					tfresource.TestCheckResourceAttr(addr, "scan_status", "ready"),
				),
			},
		},
	})
	if api.publishes != 2 {
		t.Errorf("publishes = %d, want 2: the superseded one and the retry", api.publishes)
	}
}

// TestCustomExtensionResourceLocalOnlyChangeSendsNothing changes only wait_for,
// then only the JAR path (same bytes). Neither is held by the API, so neither
// may write to it, and the state must stay consistent.
func TestCustomExtensionResourceLocalOnlyChangeSendsNothing(t *testing.T) {
	jar, _ := extensionJar(t, "same")
	moved := filepath.Join(t.TempDir(), "moved.jar")
	if err := os.WriteFile(moved, []byte("same"), 0o600); err != nil {
		t.Fatal(err)
	}
	api := &fakeExtensionAPI{script: []string{"ready"}}
	srv := api.server(t)
	defer srv.Close()

	addr := "skycloak_custom_extension.test"
	writes := 0
	recordWrites := func(*terraform.State) error {
		api.mu.Lock()
		defer api.mu.Unlock()
		writes = api.writes
		return nil
	}
	noNewWrites := func(*terraform.State) error {
		api.mu.Lock()
		defer api.mu.Unlock()
		if api.writes != writes {
			return fmt.Errorf("writes = %d, want %d: a local-only change reached the API", api.writes, writes)
		}
		return nil
	}
	localUpdate := tfresource.ConfigPlanChecks{
		PreApply:             []plancheck.PlanCheck{plancheck.ExpectResourceAction(addr, plancheck.ResourceActionUpdate)},
		PostApplyPostRefresh: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
	}
	tfresource.UnitTest(t, tfresource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []tfresource.TestStep{
			{Config: extensionConfig(srv.URL, jar, "1.0.0", ""), Check: recordWrites},
			{
				Config:           extensionConfig(srv.URL, jar, "1.0.0", "  wait_for         = \"scan\"\n"),
				ConfigPlanChecks: localUpdate,
				Check:            tfresource.ComposeAggregateTestCheckFunc(noNewWrites, tfresource.TestCheckResourceAttr(addr, "wait_for", "scan")),
			},
			{
				Config:           extensionConfig(srv.URL, moved, "1.0.0", "  wait_for         = \"scan\"\n"),
				ConfigPlanChecks: localUpdate,
				Check:            tfresource.ComposeAggregateTestCheckFunc(noNewWrites, tfresource.TestCheckResourceAttr(addr, "jar", moved)),
			},
		},
	})
}

// TestCustomExtensionResourceZeroValueEditSendsNothing spells out values the
// request cannot tell from omitted ones. Nothing may be sent, and the state
// must take the configured values.
func TestCustomExtensionResourceZeroValueEditSendsNothing(t *testing.T) {
	addr := "skycloak_custom_extension.test"
	param := func(extra string) string {
		return fmt.Sprintf("  parameters = [{ key = \"k\", label = \"K\", type = \"text\"%s }]\n", extra)
	}
	for name, tc := range map[string]struct{ before, after, attr, want string }{
		"parameters":    {"", "  parameters = []\n", "parameters.#", "0"},
		"required":      {param(""), param(", required = false"), "parameters.0.required", "false"},
		"is_sensitive":  {param(""), param(", is_sensitive = false"), "parameters.0.is_sensitive", "false"},
		"default_value": {param(""), param(`, default_value = ""`), "parameters.0.default_value", ""},
		"options":       {param(""), param(", options = []"), "parameters.0.options.#", "0"},
	} {
		t.Run(name, func(t *testing.T) {
			jar, _ := extensionJar(t, "same")
			api := &fakeExtensionAPI{script: []string{"ready"}}
			srv := api.server(t)
			defer srv.Close()

			tfresource.UnitTest(t, tfresource.TestCase{
				ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
				Steps: []tfresource.TestStep{
					{Config: extensionConfig(srv.URL, jar, "1.0.0", tc.before)},
					{
						Config: extensionConfig(srv.URL, jar, "1.0.0", tc.after),
						ConfigPlanChecks: tfresource.ConfigPlanChecks{
							PreApply:             []plancheck.PlanCheck{plancheck.ExpectResourceAction(addr, plancheck.ResourceActionUpdate)},
							PostApplyPostRefresh: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
						},
						Check: tfresource.ComposeAggregateTestCheckFunc(
							tfresource.TestCheckResourceAttr(addr, tc.attr, tc.want),
							func(*terraform.State) error {
								api.mu.Lock()
								defer api.mu.Unlock()
								if api.writes != 1 {
									return fmt.Errorf("writes = %d, want only the upload", api.writes)
								}
								return nil
							},
						),
					},
				},
			})
		})
	}
}

// TestCustomExtensionUpdateKeepsPublishWhenMetadataFails checks that a publish
// that went through is stored even though the update after it failed.
func TestCustomExtensionUpdateKeepsPublishWhenMetadataFails(t *testing.T) {
	jar, sum := extensionJar(t, "jar")
	jar2, sum2 := extensionJar(t, "jar2")
	api := &fakeExtensionAPI{version: "1.0.0", status: "ready", patchFails: true}
	srv := api.server(t)
	defer srv.Close()

	got, resp := runExtensionUpdate(t, srv.URL, extensionState(jar, sum, "1.0.0", "none"), extensionPlan(jar2, sum2, "1.1.0", "none"))
	if !resp.Diagnostics.HasError() || resp.Diagnostics.Errors()[0].Summary() != "Unable to update extension" {
		t.Fatalf("expected the metadata update to fail, got %v", resp.Diagnostics)
	}
	if api.publishes != 1 {
		t.Fatalf("publishes = %d, want 1", api.publishes)
	}
	if got.Version.ValueString() != "1.1.0" || got.ContentSHA256.ValueString() != sum2 {
		t.Errorf("the published version must be recorded: %+v", got)
	}
	if got.ScanStatus.ValueString() != "scanning" || got.LatestVersion.ValueString() != "1.1.0" || api.gets != 0 {
		t.Errorf("GETs = %d, state = %+v, want what the publish returned without polling", api.gets, got)
	}
}

// TestCustomExtensionUpdateWaitsForScanWhenMetadataFails checks that
// wait_for = "scan" still waits for a publish whose metadata update failed,
// since the next apply publishes nothing and so does not wait.
func TestCustomExtensionUpdateWaitsForScanWhenMetadataFails(t *testing.T) {
	for name, tc := range map[string]struct {
		script           []string
		onGet            func(*fakeExtensionAPI)
		scanError        string // empty when the scan passes
		status, latest   string
		version, content string
	}{
		"ready":    {script: []string{"scanning", "ready"}, status: "ready", latest: "1.1.0", version: "1.1.0", content: "new"},
		"rejected": {script: []string{"rejected"}, scanError: "Signature Eicar found", status: "rejected", latest: "1.1.0", version: "1.1.0", content: "new"},
		"superseded": {script: []string{"scanning"}, onGet: concurrentPublish, scanError: "replaced by another publish",
			status: "ready", latest: "9.9.9", version: "1.0.0", content: "old"},
	} {
		t.Run(name, func(t *testing.T) {
			shortExtensionScanPoll(t)
			jar, sum := extensionJar(t, "old")
			jar2, sum2 := extensionJar(t, "new")
			api := &fakeExtensionAPI{version: "1.0.0", status: "ready", patchFails: true, script: tc.script, onGet: tc.onGet}
			srv := api.server(t)
			defer srv.Close()

			plan := extensionPlan(jar2, sum2, "1.1.0", "scan")
			plan.Description = types.StringValue("Passwordless login")
			got, resp := runExtensionUpdate(t, srv.URL, extensionState(jar, sum, "1.0.0", "none"), plan)

			errs := resp.Diagnostics.Errors()
			if len(errs) == 0 || errs[0].Summary() != "Unable to update extension" {
				t.Fatalf("expected the metadata update to fail, got %v", resp.Diagnostics)
			}
			switch {
			case tc.scanError == "" && len(errs) != 1:
				t.Errorf("unexpected errors: %v", errs)
			case tc.scanError != "" && (len(errs) != 2 || !strings.Contains(errs[1].Detail(), tc.scanError)):
				t.Errorf("errors = %v, want a scan error containing %q", errs, tc.scanError)
			}
			if api.gets == 0 {
				t.Error("the scan of the published JAR was not waited for")
			}
			wantSum := map[string]string{"old": sum, "new": sum2}[tc.content]
			if got.ScanStatus.ValueString() != tc.status || got.LatestVersion.ValueString() != tc.latest ||
				got.Version.ValueString() != tc.version || got.ContentSHA256.ValueString() != wantSum {
				t.Errorf("state = %+v", got)
			}
			if !got.Description.IsNull() {
				t.Errorf("description = %v, the API did not take it, so the next plan must send it again", got.Description)
			}
		})
	}
}

func TestCustomExtensionResourceRejectsEmptyMetadata(t *testing.T) {
	jar, _ := extensionJar(t, "jar")
	for _, name := range []string{"description", "icon_url", "repository_url"} {
		t.Run(name, func(t *testing.T) {
			tfresource.UnitTest(t, tfresource.TestCase{
				ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
				Steps: []tfresource.TestStep{{
					Config:      extensionConfig("http://127.0.0.1:1", jar, "1.0.0", fmt.Sprintf("  %s = \"\"\n", name)),
					PlanOnly:    true,
					ExpectError: regexp.MustCompile(`string length must be at least 1`),
				}},
			})
		})
	}
}
