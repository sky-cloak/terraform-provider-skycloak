package provider

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/sky-cloak/terraform-provider-skycloak/internal/skycloak"
)

var (
	_ resource.Resource                   = (*workspaceMemberResource)(nil)
	_ resource.ResourceWithConfigure      = (*workspaceMemberResource)(nil)
	_ resource.ResourceWithImportState    = (*workspaceMemberResource)(nil)
	_ resource.ResourceWithValidateConfig = (*workspaceMemberResource)(nil)
	_ resource.ResourceWithModifyPlan     = (*workspaceMemberResource)(nil)
)

type workspaceMemberResource struct{ client *skycloak.PlatformClient }

// NewWorkspaceMemberResource returns the skycloak_workspace_member resource.
func NewWorkspaceMemberResource() resource.Resource { return &workspaceMemberResource{} }

type workspaceMemberModel struct {
	ID          types.String `tfsdk:"id"`
	WorkspaceID types.String `tfsdk:"workspace_id"`
	Email       types.String `tfsdk:"email"`
	Role        types.String `tfsdk:"role"`
	ProjectID   types.String `tfsdk:"project_id"`
	Name        types.String `tfsdk:"name"`
	JoinedAt    types.String `tfsdk:"joined_at"`
}

// applyWorkspaceMember copies what the API reports onto the model. An email
// that differs only in case keeps the configured notation.
func applyWorkspaceMember(m *skycloak.WorkspaceMember, model *workspaceMemberModel) {
	model.ID = types.StringValue(m.ID)
	if model.Email.IsNull() || model.Email.IsUnknown() || !strings.EqualFold(model.Email.ValueString(), m.Email) {
		model.Email = types.StringValue(m.Email)
	}
	model.Role = types.StringValue(m.Role)
	model.ProjectID = nullIfEmpty(m.ProjectID)
	model.Name = types.StringValue(m.Name)
	model.JoinedAt = types.StringValue(m.JoinedAt)
}

func (r *workspaceMemberResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_workspace_member"
}

func (r *workspaceMemberResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	useState := []planmodifier.String{stringplanmodifier.UseStateForUnknown()}
	resp.Schema = schema.Schema{
		MarkdownDescription: "The role of a person who is a member of a Skycloak workspace. " +
			"The person must already be a member: invite them in the console first. Creating the resource for an email that is a member " +
			"adopts that member and sets the declared role and project limit. Destroying the resource removes the member from the workspace. " +
			"The Platform API key in use needs the `members:read` and `members:write` scopes, and `members:manage_owners` to make or change an owner.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Member ID (UUID).",
				PlanModifiers:       useState,
			},
			"workspace_id": schema.StringAttribute{
				Required: true,
				Validators: []validator.String{stringvalidator.RegexMatches(uuidPattern,
					"must be a workspace ID (UUID in lower case)")},
				MarkdownDescription: "ID of the workspace the person is a member of. Changing it replaces the resource.",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"email": schema.StringAttribute{
				Required:            true,
				Validators:          []validator.String{stringvalidator.LengthAtLeast(3)},
				MarkdownDescription: "The member's email address. It is matched without regard to case. Changing it to another address replaces the resource.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplaceIf(
					func(_ context.Context, req planmodifier.StringRequest, resp *stringplanmodifier.RequiresReplaceIfFuncResponse) {
						resp.RequiresReplace = !strings.EqualFold(req.StateValue.ValueString(), req.PlanValue.ValueString())
					}, "Replaces the resource when the email is a different address.", "Replaces the resource when the email is a different address.")},
			},
			"role": schema.StringAttribute{
				Required: true,
				Validators: []validator.String{stringvalidator.OneOf(
					skycloak.MemberRoleOwner, skycloak.MemberRoleAdmin, skycloak.MemberRoleMember)},
				MarkdownDescription: "The member's role: `owner`, `admin` or `member`. The last owner of a workspace cannot be changed.",
			},
			"project_id": schema.StringAttribute{
				Optional: true,
				Validators: []validator.String{stringvalidator.RegexMatches(uuidPattern,
					"must be a project ID (UUID in lower case)")},
				MarkdownDescription: "Limits the member to this one project of the workspace. Left out, the member is not limited. " +
					"An owner cannot be limited. The API cannot lift a project limit. " +
					"If a limit was added outside Terraform, remove it in the console before planning without `project_id` for the same member.",
			},
			"name": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The member's name.",
			},
			"joined_at": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "When the person joined the workspace, as an RFC 3339 date and time.",
				PlanModifiers:       useState,
			},
		},
	}
}

// ValidateConfig refuses an owner with a project limit.
func (r *workspaceMemberResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var role, project types.String
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("role"), &role)...)
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("project_id"), &project)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if role.ValueString() == skycloak.MemberRoleOwner && !project.IsNull() && !project.IsUnknown() {
		resp.Diagnostics.AddAttributeError(path.Root("project_id"), "An owner cannot be limited to a project",
			"Remove project_id, or give the member the admin or member role.")
	}
}

// ModifyPlan preserves email spelling and checks project limits for the same member.
func (r *workspaceMemberResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.State.Raw.IsNull() || req.Plan.Raw.IsNull() {
		return
	}
	var state, plan workspaceMemberModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if !plan.WorkspaceID.Equal(state.WorkspaceID) || !strings.EqualFold(plan.Email.ValueString(), state.Email.ValueString()) {
		return
	}
	if !plan.Email.Equal(state.Email) {
		// A case-only change also marks computed attributes unknown. Keep
		// the full state when no role or project change remains.
		if plan.Role.Equal(state.Role) && plan.ProjectID.Equal(state.ProjectID) {
			resp.Plan.Raw = req.State.Raw
			return
		}
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("email"), state.Email)...)
	}
	if plan.ProjectID.IsNull() && state.ProjectID.ValueString() != "" {
		resp.Diagnostics.AddAttributeError(path.Root("project_id"), "Unable to lift the project limit",
			fmt.Sprintf("the member is limited to project %s and the API cannot lift a limit; "+
				"set project_id to that project, or remove the limit in the console", state.ProjectID.ValueString()))
	}
}

func (r *workspaceMemberResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	client, ok := req.ProviderData.(*skycloak.PlatformClient)
	if !ok {
		resp.Diagnostics.AddError("Unexpected provider data", fmt.Sprintf("expected *skycloak.PlatformClient, got %T", req.ProviderData))
		return
	}
	r.client = client
}

// memberChange returns what an update must send to bring a member to the plan,
// and reports whether anything differs. A project limit the plan leaves out
// while the member has one cannot be sent, so it is an error.
func memberChange(current *skycloak.WorkspaceMember, plan *workspaceMemberModel) (skycloak.WorkspaceMemberUpdate, bool, error) {
	var in skycloak.WorkspaceMemberUpdate
	if role := plan.Role.ValueString(); role != current.Role {
		in.Role = &role
	}
	want := plan.ProjectID.ValueString()
	if want == "" && current.ProjectID != "" {
		return in, false, fmt.Errorf("the member is limited to project %s and the API cannot lift a limit; "+
			"set project_id to that project, or remove the limit in the console", current.ProjectID)
	}
	if want != current.ProjectID {
		in.ProjectID = &want
	}
	return in, in.Role != nil || in.ProjectID != nil, nil
}

func (r *workspaceMemberResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan workspaceMemberModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	ws, email := plan.WorkspaceID.ValueString(), plan.Email.ValueString()

	member, err := r.client.FindWorkspaceMember(ctx, ws, email)
	if err != nil {
		resp.Diagnostics.AddError("Unable to read workspace members", memberErrorDetail(err))
		return
	}
	if member == nil {
		resp.Diagnostics.AddError("Not a member of the workspace",
			fmt.Sprintf("%s is not a member of workspace %s. Invite the person in the console first, then apply again.", email, ws))
		return
	}
	in, changed, err := memberChange(member, &plan)
	if err != nil {
		resp.Diagnostics.AddError("Unable to set the project limit", err.Error())
		return
	}
	if changed {
		if member, err = r.client.UpdateWorkspaceMember(ctx, ws, member.ID, in); err != nil {
			resp.Diagnostics.AddError("Unable to update workspace member", memberErrorDetail(err))
			return
		}
	}
	applyWorkspaceMember(member, &plan)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *workspaceMemberResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state workspaceMemberModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	member, err := r.client.FindWorkspaceMember(ctx, state.WorkspaceID.ValueString(), state.Email.ValueString())
	if err != nil {
		if skycloak.IsNotFound(err) {
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.AddError("Unable to read workspace members", memberErrorDetail(err))
		return
	}
	if member == nil {
		resp.State.RemoveResource(ctx)
		return
	}
	applyWorkspaceMember(member, &state)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *workspaceMemberResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state workspaceMemberModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	ws := plan.WorkspaceID.ValueString()
	// Read the member again: the plan may be older than the member.
	current, err := r.client.FindWorkspaceMember(ctx, ws, plan.Email.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Unable to read workspace members", memberErrorDetail(err))
		return
	}
	if current == nil {
		resp.Diagnostics.AddError("Not a member of the workspace",
			fmt.Sprintf("%s is no longer a member of workspace %s. Refresh and plan again.", plan.Email.ValueString(), ws))
		return
	}
	in, changed, err := memberChange(current, &plan)
	if err != nil {
		resp.Diagnostics.AddError("Unable to set the project limit", err.Error())
		return
	}
	if changed {
		member, err := r.client.UpdateWorkspaceMember(ctx, ws, current.ID, in)
		if err != nil {
			resp.Diagnostics.AddError("Unable to update workspace member", memberErrorDetail(err))
			return
		}
		current = member
	}
	applyWorkspaceMember(current, &plan)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *workspaceMemberResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state workspaceMemberModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	ws := state.WorkspaceID.ValueString()
	// A member who left and rejoined may have a new ID.
	member, err := r.client.FindWorkspaceMember(ctx, ws, state.Email.ValueString())
	if err != nil {
		if !skycloak.IsNotFound(err) {
			resp.Diagnostics.AddError("Unable to read workspace members", memberErrorDetail(err))
		}
		return
	}
	if member == nil {
		return
	}
	err = r.client.RemoveWorkspaceMember(ctx, ws, member.ID)
	if err != nil && !skycloak.IsNotFound(err) {
		resp.Diagnostics.AddError("Unable to remove workspace member", memberErrorDetail(err))
	}
}

// ImportState takes the workspace ID and the member's email, joined by a slash.
func (r *workspaceMemberResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	ws, email, ok := strings.Cut(req.ID, "/")
	if !ok || ws == "" || email == "" {
		resp.Diagnostics.AddError("Invalid import ID", "expected the workspace ID and the member's email, joined by a slash: <workspace_id>/<email>")
		return
	}
	if !uuidPattern.MatchString(ws) {
		resp.Diagnostics.AddError("Invalid import ID", "The workspace ID must be a UUID in lower case.")
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("workspace_id"), ws)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("email"), email)...)
}

// memberErrorDetail adds to a refusal what it means for a member call.
func memberErrorDetail(err error) string {
	e, ok := skycloak.AsAPIError(err)
	if !ok {
		return err.Error()
	}
	switch e.StatusCode {
	case http.StatusForbidden:
		return err.Error() + ". The Platform API key needs the members:read and members:write scopes, " +
			"members:manage_owners to make, change or remove an owner, and must not be limited to one project."
	case http.StatusConflict:
		return err.Error() + ". A likely cause is an attempt to demote or remove the last owner of the workspace. If so, make another member an owner first."
	}
	return err.Error()
}
