package provider

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	rschema "github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"

	"github.com/sky-cloak/terraform-provider-skycloak/internal/skycloak"
)

const (
	memberTestWorkspace = "11111111-1111-4111-8111-111111111111"
	memberTestProject   = "22222222-2222-4222-8222-222222222222"
	memberTestID        = "55555555-5555-4555-8555-555555555555"
)

// fakeMemberAPI serves the member calls of one workspace and records the
// bodies of the changes it receives.
type fakeMemberAPI struct {
	mu      sync.Mutex
	members map[string]map[string]any
	patches []map[string]any
	removed []string
	refuse  int
}

func newFakeMemberAPI() *fakeMemberAPI {
	return &fakeMemberAPI{members: map[string]map[string]any{
		memberTestID: {"id": memberTestID, "name": "Ada", "email": "Ada@Example.com", "role": "member", "joinedAt": "2026-12-01T10:00:00Z"},
	}}
}

func (f *fakeMemberAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if f.refuse != 0 && r.Method != http.MethodGet {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(f.refuse)
		_, _ = w.Write([]byte(`{"title":"Refused","status":` + strconv.Itoa(f.refuse) + `}`))
		return
	}
	id := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
	switch r.Method {
	case http.MethodGet:
		items := []map[string]any{}
		for _, m := range f.members {
			items = append(items, m)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"items": items})
	case http.MethodPatch:
		var in map[string]any
		_ = json.NewDecoder(r.Body).Decode(&in)
		f.patches = append(f.patches, in)
		for k, v := range in {
			f.members[id][k] = v
		}
		_ = json.NewEncoder(w).Encode(f.members[id])
	case http.MethodDelete:
		delete(f.members, id)
		f.removed = append(f.removed, id)
		w.WriteHeader(http.StatusNoContent)
	}
}

func memberTestSetup(t *testing.T, api *fakeMemberAPI) (*workspaceMemberResource, resource.SchemaResponse) {
	t.Helper()
	srv := httptest.NewTLSServer(api)
	t.Cleanup(srv.Close)
	client, err := skycloak.NewPlatform(srv.URL, "pk_test", skycloak.WithHTTPClient(srv.Client()))
	if err != nil {
		t.Fatal(err)
	}
	r := &workspaceMemberResource{client: client}
	var sch resource.SchemaResponse
	r.Schema(context.Background(), resource.SchemaRequest{}, &sch)
	return r, sch
}

func memberValue(sch resource.SchemaResponse, m workspaceMemberModel) tftypes.Value {
	str := func(s types.String) tftypes.Value {
		if s.IsUnknown() {
			return tftypes.NewValue(tftypes.String, tftypes.UnknownValue)
		}
		if s.IsNull() {
			return tftypes.NewValue(tftypes.String, nil)
		}
		return tftypes.NewValue(tftypes.String, s.ValueString())
	}
	typ := sch.Schema.Type().TerraformType(context.Background())
	return tftypes.NewValue(typ, map[string]tftypes.Value{
		"id": str(m.ID), "workspace_id": str(m.WorkspaceID), "email": str(m.Email), "role": str(m.Role),
		"project_id": str(m.ProjectID), "name": str(m.Name), "joined_at": str(m.JoinedAt),
	})
}

func planModel(email, role, project string) workspaceMemberModel {
	m := workspaceMemberModel{
		ID: types.StringUnknown(), WorkspaceID: types.StringValue(memberTestWorkspace), Email: types.StringValue(email),
		Role: types.StringValue(role), ProjectID: types.StringNull(), Name: types.StringUnknown(), JoinedAt: types.StringUnknown(),
	}
	if project != "" {
		m.ProjectID = types.StringValue(project)
	}
	return m
}

func createMember(t *testing.T, r *workspaceMemberResource, sch resource.SchemaResponse, plan workspaceMemberModel) (*resource.CreateResponse, workspaceMemberModel) {
	t.Helper()
	resp := &resource.CreateResponse{State: tfsdk.State{Schema: sch.Schema, Raw: tftypes.NewValue(sch.Schema.Type().TerraformType(context.Background()), nil)}}
	r.Create(context.Background(), resource.CreateRequest{Plan: tfsdk.Plan{Schema: sch.Schema, Raw: memberValue(sch, plan)}}, resp)
	var got workspaceMemberModel
	if !resp.Diagnostics.HasError() {
		resp.Diagnostics.Append(resp.State.Get(context.Background(), &got)...)
	}
	return resp, got
}

func TestWorkspaceMemberCreateAdoptsAndSetsRole(t *testing.T) {
	api := newFakeMemberAPI()
	r, sch := memberTestSetup(t, api)
	resp, got := createMember(t, r, sch, planModel("ada@example.com", "admin", ""))
	if resp.Diagnostics.HasError() {
		t.Fatalf("diagnostics: %v", resp.Diagnostics)
	}
	if got.ID.ValueString() != memberTestID || got.Role.ValueString() != "admin" || got.Name.ValueString() != "Ada" ||
		got.JoinedAt.ValueString() != "2026-12-01T10:00:00Z" || !got.ProjectID.IsNull() {
		t.Errorf("state = %+v", got)
	}
	// The configured notation of the email is kept.
	if got.Email.ValueString() != "ada@example.com" {
		t.Errorf("email = %s", got.Email.ValueString())
	}
	if len(api.patches) != 1 || len(api.patches[0]) != 1 || api.patches[0]["role"] != "admin" {
		t.Errorf("patches = %v", api.patches)
	}
}

func TestWorkspaceMemberCreateSendsNothingWhenAlreadyRight(t *testing.T) {
	api := newFakeMemberAPI()
	r, sch := memberTestSetup(t, api)
	if resp, _ := createMember(t, r, sch, planModel("ada@example.com", "member", "")); resp.Diagnostics.HasError() {
		t.Fatalf("diagnostics: %v", resp.Diagnostics)
	}
	if len(api.patches) != 0 {
		t.Errorf("patches = %v", api.patches)
	}
}

func TestWorkspaceMemberCreateSetsProjectLimit(t *testing.T) {
	api := newFakeMemberAPI()
	r, sch := memberTestSetup(t, api)
	resp, got := createMember(t, r, sch, planModel("ada@example.com", "member", memberTestProject))
	if resp.Diagnostics.HasError() {
		t.Fatalf("diagnostics: %v", resp.Diagnostics)
	}
	if got.ProjectID.ValueString() != memberTestProject || api.patches[0]["projectId"] != memberTestProject {
		t.Errorf("state = %+v, patches = %v", got, api.patches)
	}
}

func TestWorkspaceMemberCreateRefusesAnEmailThatIsNotAMember(t *testing.T) {
	api := newFakeMemberAPI()
	r, sch := memberTestSetup(t, api)
	resp, _ := createMember(t, r, sch, planModel("new@example.com", "member", ""))
	if !resp.Diagnostics.HasError() {
		t.Fatal("want an error")
	}
	d := resp.Diagnostics.Errors()[0]
	if !strings.Contains(d.Detail(), "Invite the person in the console first") || !strings.Contains(d.Detail(), "new@example.com") {
		t.Errorf("detail = %s", d.Detail())
	}
	if len(api.patches) != 0 {
		t.Errorf("patches = %v", api.patches)
	}
}

func TestWorkspaceMemberCreateRefusesToLiftALimit(t *testing.T) {
	api := newFakeMemberAPI()
	api.members[memberTestID]["projectId"] = memberTestProject
	r, sch := memberTestSetup(t, api)
	resp, _ := createMember(t, r, sch, planModel("ada@example.com", "member", ""))
	if !resp.Diagnostics.HasError() || !strings.Contains(resp.Diagnostics.Errors()[0].Detail(), "cannot lift a limit") {
		t.Errorf("diagnostics: %v", resp.Diagnostics)
	}
}

func stateModel(role, project string) workspaceMemberModel {
	m := planModel("ada@example.com", role, project)
	m.ID, m.Name, m.JoinedAt = types.StringValue(memberTestID), types.StringValue("Ada"), types.StringValue("2026-12-01T10:00:00Z")
	return m
}

func readMember(t *testing.T, r *workspaceMemberResource, sch resource.SchemaResponse, state workspaceMemberModel) (*resource.ReadResponse, workspaceMemberModel) {
	t.Helper()
	st := tfsdk.State{Schema: sch.Schema, Raw: memberValue(sch, state)}
	resp := &resource.ReadResponse{State: st}
	r.Read(context.Background(), resource.ReadRequest{State: st}, resp)
	var got workspaceMemberModel
	if !resp.Diagnostics.HasError() && !resp.State.Raw.IsNull() {
		resp.Diagnostics.Append(resp.State.Get(context.Background(), &got)...)
	}
	return resp, got
}

func TestWorkspaceMemberReadShowsDriftAndUpdateSetsItBack(t *testing.T) {
	api := newFakeMemberAPI()
	api.members[memberTestID]["role"] = "owner"
	api.members[memberTestID]["projectId"] = memberTestProject
	r, sch := memberTestSetup(t, api)

	resp, refreshed := readMember(t, r, sch, stateModel("admin", ""))
	if resp.Diagnostics.HasError() {
		t.Fatalf("diagnostics: %v", resp.Diagnostics)
	}
	if refreshed.Role.ValueString() != "owner" || refreshed.ProjectID.ValueString() != memberTestProject {
		t.Fatalf("refreshed = %+v", refreshed)
	}

	// The configuration still asks for an admin limited to the same project.
	plan := stateModel("admin", memberTestProject)
	ur := &resource.UpdateResponse{State: tfsdk.State{Schema: sch.Schema, Raw: memberValue(sch, refreshed)}}
	r.Update(context.Background(), resource.UpdateRequest{
		Plan:  tfsdk.Plan{Schema: sch.Schema, Raw: memberValue(sch, plan)},
		State: tfsdk.State{Schema: sch.Schema, Raw: memberValue(sch, refreshed)},
	}, ur)
	if ur.Diagnostics.HasError() {
		t.Fatalf("diagnostics: %v", ur.Diagnostics)
	}
	if len(api.patches) != 1 || len(api.patches[0]) != 1 || api.patches[0]["role"] != "admin" {
		t.Errorf("patches = %v", api.patches)
	}
	var got workspaceMemberModel
	ur.State.Get(context.Background(), &got)
	if got.Role.ValueString() != "admin" || got.ID.ValueString() != memberTestID {
		t.Errorf("state = %+v", got)
	}
}

func TestWorkspaceMemberUpdateRefusesToLiftALimit(t *testing.T) {
	api := newFakeMemberAPI()
	api.members[memberTestID]["projectId"] = memberTestProject
	r, sch := memberTestSetup(t, api)
	state := stateModel("member", memberTestProject)
	ur := &resource.UpdateResponse{State: tfsdk.State{Schema: sch.Schema, Raw: memberValue(sch, state)}}
	r.Update(context.Background(), resource.UpdateRequest{
		Plan:  tfsdk.Plan{Schema: sch.Schema, Raw: memberValue(sch, stateModel("member", ""))},
		State: tfsdk.State{Schema: sch.Schema, Raw: memberValue(sch, state)},
	}, ur)
	if !ur.Diagnostics.HasError() || len(api.patches) != 0 {
		t.Errorf("diagnostics: %v, patches = %v", ur.Diagnostics, api.patches)
	}
}

func TestWorkspaceMemberReadDropsAMemberThatIsGone(t *testing.T) {
	api := newFakeMemberAPI()
	delete(api.members, memberTestID)
	r, sch := memberTestSetup(t, api)
	resp, _ := readMember(t, r, sch, stateModel("member", ""))
	if resp.Diagnostics.HasError() || !resp.State.Raw.IsNull() {
		t.Errorf("diagnostics: %v, state null = %v", resp.Diagnostics, resp.State.Raw.IsNull())
	}
}

func TestWorkspaceMemberImportThenReadHasEmptyPlanForEmailCaseChange(t *testing.T) {
	api := newFakeMemberAPI()
	r, sch := memberTestSetup(t, api)
	empty := tfsdk.State{Schema: sch.Schema, Raw: tftypes.NewValue(sch.Schema.Type().TerraformType(context.Background()), nil)}
	iresp := &resource.ImportStateResponse{State: empty}
	r.ImportState(context.Background(), resource.ImportStateRequest{ID: memberTestWorkspace + "/Ada@Example.com"}, iresp)
	if iresp.Diagnostics.HasError() {
		t.Fatalf("diagnostics: %v", iresp.Diagnostics)
	}
	rresp := &resource.ReadResponse{State: iresp.State}
	r.Read(context.Background(), resource.ReadRequest{State: iresp.State}, rresp)
	var got workspaceMemberModel
	rresp.Diagnostics.Append(rresp.State.Get(context.Background(), &got)...)
	if rresp.Diagnostics.HasError() {
		t.Fatalf("diagnostics: %v", rresp.Diagnostics)
	}
	if got.ID.ValueString() != memberTestID || got.WorkspaceID.ValueString() != memberTestWorkspace ||
		got.Role.ValueString() != "member" || got.Email.ValueString() != "Ada@Example.com" {
		t.Errorf("state = %+v", got)
	}

	plan := tfsdk.Plan{Schema: sch.Schema, Raw: memberValue(sch, planModel("ada@example.com", "member", ""))}
	resp := &resource.ModifyPlanResponse{Plan: plan}
	r.ModifyPlan(context.Background(), resource.ModifyPlanRequest{State: rresp.State, Plan: plan}, resp)
	if resp.Diagnostics.HasError() || !resp.Plan.Raw.Equal(rresp.State.Raw) {
		t.Errorf("expected an empty plan after import, diagnostics: %v, plan: %v", resp.Diagnostics, resp.Plan.Raw)
	}
}

func TestWorkspaceMemberImportRefusesInvalidWorkspaceID(t *testing.T) {
	r, _ := memberTestSetup(t, newFakeMemberAPI())
	for _, ws := range []string{"invalid", "AAAAAAAA-1111-4111-8111-111111111111"} {
		resp := &resource.ImportStateResponse{}
		r.ImportState(context.Background(), resource.ImportStateRequest{ID: ws + "/ada@example.com"}, resp)
		if !resp.Diagnostics.HasError() || !strings.Contains(resp.Diagnostics.Errors()[0].Detail(), "workspace ID must be a UUID in lower case") {
			t.Errorf("workspace %q: diagnostics %v", ws, resp.Diagnostics)
		}
	}
}

func TestWorkspaceMemberImportRefusesABadID(t *testing.T) {
	r, sch := memberTestSetup(t, newFakeMemberAPI())
	for _, id := range []string{"", memberTestWorkspace, memberTestWorkspace + "/", "/ada@example.com"} {
		resp := &resource.ImportStateResponse{State: tfsdk.State{Schema: sch.Schema, Raw: tftypes.NewValue(sch.Schema.Type().TerraformType(context.Background()), nil)}}
		r.ImportState(context.Background(), resource.ImportStateRequest{ID: id}, resp)
		if !resp.Diagnostics.HasError() {
			t.Errorf("import ID %q must be refused", id)
		}
	}
}

func TestWorkspaceMemberDeleteRemovesTheMember(t *testing.T) {
	api := newFakeMemberAPI()
	r, sch := memberTestSetup(t, api)
	resp := &resource.DeleteResponse{}
	r.Delete(context.Background(), resource.DeleteRequest{State: tfsdk.State{Schema: sch.Schema, Raw: memberValue(sch, stateModel("member", ""))}}, resp)
	if resp.Diagnostics.HasError() || len(api.removed) != 1 || api.removed[0] != memberTestID {
		t.Errorf("diagnostics: %v, removed = %v", resp.Diagnostics, api.removed)
	}
}

func TestWorkspaceMemberDeleteUsesCurrentID(t *testing.T) {
	api := newFakeMemberAPI()
	r, sch := memberTestSetup(t, api)
	state := stateModel("member", "")
	state.ID = types.StringValue("66666666-6666-4666-8666-666666666666")
	resp := &resource.DeleteResponse{}
	r.Delete(context.Background(), resource.DeleteRequest{State: tfsdk.State{Schema: sch.Schema, Raw: memberValue(sch, state)}}, resp)
	if resp.Diagnostics.HasError() || len(api.removed) != 1 || api.removed[0] != memberTestID {
		t.Errorf("diagnostics: %v, removed = %v", resp.Diagnostics, api.removed)
	}
}

func TestWorkspaceMemberDeleteIgnoresMissingMember(t *testing.T) {
	api := newFakeMemberAPI()
	api.members[memberTestID]["email"] = "nada@example.com"
	r, sch := memberTestSetup(t, api)
	resp := &resource.DeleteResponse{}
	r.Delete(context.Background(), resource.DeleteRequest{State: tfsdk.State{Schema: sch.Schema, Raw: memberValue(sch, stateModel("member", ""))}}, resp)
	if resp.Diagnostics.HasError() || len(api.removed) != 0 {
		t.Errorf("diagnostics: %v, removed = %v", resp.Diagnostics, api.removed)
	}
}

func TestWorkspaceMemberDeleteExplainsARefusal(t *testing.T) {
	for status, want := range map[int]string{
		http.StatusForbidden: "members:write",
		http.StatusConflict:  "last owner",
	} {
		api := newFakeMemberAPI()
		api.refuse = status
		r, sch := memberTestSetup(t, api)
		resp := &resource.DeleteResponse{}
		r.Delete(context.Background(), resource.DeleteRequest{State: tfsdk.State{Schema: sch.Schema, Raw: memberValue(sch, stateModel("owner", ""))}}, resp)
		if !resp.Diagnostics.HasError() || !strings.Contains(resp.Diagnostics.Errors()[0].Detail(), want) {
			t.Errorf("status %d: diagnostics %v, want %q", status, resp.Diagnostics, want)
		}
	}
}

func TestWorkspaceMemberChangesThatReplace(t *testing.T) {
	sch := (&workspaceMemberResource{})
	var resp resource.SchemaResponse
	sch.Schema(context.Background(), resource.SchemaRequest{}, &resp)
	for _, name := range []string{"workspace_id", "email"} {
		if !hasRequiresReplace(t, resp.Schema.Attributes[name], name) {
			t.Errorf("%s does not replace the resource", name)
		}
	}
	for _, name := range []string{"role", "project_id"} {
		if hasRequiresReplace(t, resp.Schema.Attributes[name], name) {
			t.Errorf("%s must update in place", name)
		}
	}
}

func TestWorkspaceMemberEmailCaseDoesNotReplace(t *testing.T) {
	r := &workspaceMemberResource{}
	var sch resource.SchemaResponse
	r.Schema(context.Background(), resource.SchemaRequest{}, &sch)
	attr := sch.Schema.Attributes["email"].(rschema.StringAttribute)
	replaces := func(state, plan string) bool {
		req := planmodifier.StringRequest{Path: path.Root("email"),
			State: tfsdk.State{Raw: tftypes.NewValue(tftypes.String, state)}, Plan: tfsdk.Plan{Raw: tftypes.NewValue(tftypes.String, plan)}, StateValue: types.StringValue(state),
			PlanValue: types.StringValue(plan), ConfigValue: types.StringValue(plan)}
		resp := &planmodifier.StringResponse{PlanValue: req.PlanValue}
		for _, m := range attr.PlanModifiers {
			m.PlanModifyString(context.Background(), req, resp)
		}
		return resp.RequiresReplace
	}
	if replaces("Ada@Example.com", "ada@example.com") {
		t.Error("an email that differs only in case must not replace the resource")
	}
	if !replaces("ada@example.com", "grace@example.com") {
		t.Error("another address must replace the resource")
	}
}

func TestWorkspaceMemberImportThenUpdateKeepsImportedCase(t *testing.T) {
	api := newFakeMemberAPI()
	r, sch := memberTestSetup(t, api)
	imported := stateModel("admin", "")
	imported.Email = types.StringValue("ADA@example.com")
	plan := stateModel("member", "")
	req := resource.ModifyPlanRequest{
		State: tfsdk.State{Schema: sch.Schema, Raw: memberValue(sch, imported)},
		Plan:  tfsdk.Plan{Schema: sch.Schema, Raw: memberValue(sch, plan)},
	}
	resp := &resource.ModifyPlanResponse{Plan: req.Plan}
	r.ModifyPlan(context.Background(), req, resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("diagnostics: %v", resp.Diagnostics)
	}
	ur := &resource.UpdateResponse{State: req.State}
	r.Update(context.Background(), resource.UpdateRequest{
		Plan:  resp.Plan,
		State: req.State,
	}, ur)
	if ur.Diagnostics.HasError() {
		t.Fatalf("diagnostics: %v", ur.Diagnostics)
	}
	var got workspaceMemberModel
	ur.State.Get(context.Background(), &got)
	if !got.Email.Equal(imported.Email) || got.Role.ValueString() != "member" {
		t.Errorf("state = %+v", got)
	}
}

func TestWorkspaceMemberValidateConfigRefusesALimitedOwner(t *testing.T) {
	r, sch := memberTestSetup(t, newFakeMemberAPI())
	for role, wantErr := range map[string]bool{"owner": true, "admin": false} {
		resp := &resource.ValidateConfigResponse{}
		cfg := planModel("ada@example.com", role, memberTestProject)
		r.ValidateConfig(context.Background(), resource.ValidateConfigRequest{Config: tfsdk.Config{Schema: sch.Schema, Raw: memberValue(sch, cfg)}}, resp)
		if resp.Diagnostics.HasError() != wantErr {
			t.Errorf("role %s: diagnostics %v", role, resp.Diagnostics)
		}
	}
}

func TestWorkspaceMemberModifyPlanRefusesToLiftALimit(t *testing.T) {
	r, sch := memberTestSetup(t, newFakeMemberAPI())
	state := stateModel("member", memberTestProject)
	for project, wantErr := range map[string]bool{"": true, memberTestProject: false} {
		resp := &resource.ModifyPlanResponse{}
		r.ModifyPlan(context.Background(), resource.ModifyPlanRequest{
			State: tfsdk.State{Schema: sch.Schema, Raw: memberValue(sch, state)},
			Plan:  tfsdk.Plan{Schema: sch.Schema, Raw: memberValue(sch, stateModel("member", project))},
		}, resp)
		if resp.Diagnostics.HasError() != wantErr {
			t.Errorf("project %q: diagnostics %v", project, resp.Diagnostics)
		}
	}
}

func TestWorkspaceMemberModifyPlanAllowsReplacementWithoutLimit(t *testing.T) {
	r, sch := memberTestSetup(t, newFakeMemberAPI())
	state := stateModel("member", memberTestProject)
	for _, attr := range []string{"workspace_id", "email"} {
		plan := stateModel("member", "")
		if attr == "workspace_id" {
			plan.WorkspaceID = types.StringValue("33333333-3333-4333-8333-333333333333")
		} else {
			plan.Email = types.StringValue("grace@example.com")
		}
		req := resource.ModifyPlanRequest{
			State: tfsdk.State{Schema: sch.Schema, Raw: memberValue(sch, state)},
			Plan:  tfsdk.Plan{Schema: sch.Schema, Raw: memberValue(sch, plan)},
		}
		resp := &resource.ModifyPlanResponse{Plan: req.Plan}
		r.ModifyPlan(context.Background(), req, resp)
		if resp.Diagnostics.HasError() || !resp.Plan.Raw.Equal(req.Plan.Raw) {
			t.Errorf("changed %s: diagnostics %v, plan %v", attr, resp.Diagnostics, resp.Plan.Raw)
		}
	}
}

func TestWorkspaceMemberUpdateReadsTheMemberFirst(t *testing.T) {
	api := newFakeMemberAPI()
	api.members[memberTestID]["role"] = "admin"
	r, sch := memberTestSetup(t, api)
	// The state is stale: it still says member, but the member is an admin already.
	stale := stateModel("member", "")
	ur := &resource.UpdateResponse{State: tfsdk.State{Schema: sch.Schema, Raw: memberValue(sch, stale)}}
	r.Update(context.Background(), resource.UpdateRequest{
		Plan:  tfsdk.Plan{Schema: sch.Schema, Raw: memberValue(sch, stateModel("admin", ""))},
		State: tfsdk.State{Schema: sch.Schema, Raw: memberValue(sch, stale)},
	}, ur)
	if ur.Diagnostics.HasError() || len(api.patches) != 0 {
		t.Errorf("diagnostics: %v, patches = %v", ur.Diagnostics, api.patches)
	}
}

func TestWorkspaceMemberChangeExplainsARefusal(t *testing.T) {
	for status, want := range map[int]string{
		http.StatusForbidden: "members:manage_owners",
		http.StatusConflict:  "likely cause is an attempt to demote or remove the last owner",
	} {
		// Create adopts the member and changes its role.
		api := newFakeMemberAPI()
		api.members[memberTestID]["role"] = "owner"
		api.refuse = status
		r, sch := memberTestSetup(t, api)
		resp, _ := createMember(t, r, sch, planModel("ada@example.com", "admin", ""))
		if !resp.Diagnostics.HasError() || !strings.Contains(resp.Diagnostics.Errors()[0].Detail(), want) {
			t.Errorf("create, status %d: diagnostics %v, want %q", status, resp.Diagnostics, want)
		}

		// Update changes the role in place.
		api = newFakeMemberAPI()
		api.members[memberTestID]["role"] = "owner"
		api.refuse = status
		r, sch = memberTestSetup(t, api)
		state := stateModel("owner", "")
		ur := &resource.UpdateResponse{State: tfsdk.State{Schema: sch.Schema, Raw: memberValue(sch, state)}}
		r.Update(context.Background(), resource.UpdateRequest{
			Plan:  tfsdk.Plan{Schema: sch.Schema, Raw: memberValue(sch, stateModel("admin", ""))},
			State: tfsdk.State{Schema: sch.Schema, Raw: memberValue(sch, state)},
		}, ur)
		if !ur.Diagnostics.HasError() || !strings.Contains(ur.Diagnostics.Errors()[0].Detail(), want) {
			t.Errorf("update, status %d: diagnostics %v, want %q", status, ur.Diagnostics, want)
		}
	}
}
