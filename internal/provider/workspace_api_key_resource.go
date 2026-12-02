package provider

import (
	"context"
	"fmt"
	"regexp"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/setplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/sky-cloak/terraform-provider-skycloak/internal/skycloak"
)

var (
	_ resource.Resource                = (*workspaceAPIKeyResource)(nil)
	_ resource.ResourceWithConfigure   = (*workspaceAPIKeyResource)(nil)
	_ resource.ResourceWithImportState = (*workspaceAPIKeyResource)(nil)
)

type workspaceAPIKeyResource struct{ client *skycloak.PlatformClient }

// NewWorkspaceAPIKeyResource returns the skycloak_workspace_api_key resource.
func NewWorkspaceAPIKeyResource() resource.Resource { return &workspaceAPIKeyResource{} }

type workspaceAPIKeyModel struct {
	ID          types.String `tfsdk:"id"`
	WorkspaceID types.String `tfsdk:"workspace_id"`
	Name        types.String `tfsdk:"name"`
	Scopes      types.Set    `tfsdk:"scopes"`
	ProjectID   types.String `tfsdk:"project_id"`
	ExpiresAt   types.String `tfsdk:"expires_at"`
	Prefix      types.String `tfsdk:"prefix"`
	CreatedAt   types.String `tfsdk:"created_at"`
	Secret      types.String `tfsdk:"secret"`
}

func nullIfEmpty(s string) types.String {
	if s == "" {
		return types.StringNull()
	}
	return types.StringValue(s)
}

// sameInstant reports whether two RFC 3339 strings name the same moment, so a
// time the API answers in another notation does not show as a change.
func sameInstant(a, b string) bool {
	ta, errA := time.Parse(time.RFC3339, a)
	tb, errB := time.Parse(time.RFC3339, b)
	return errA == nil && errB == nil && ta.Equal(tb)
}

// applyWorkspaceAPIKey copies what the API reports onto the model. The secret
// is never part of a read, so it is left as it is, and an expiry that names the
// same moment as the configured one keeps its notation.
func applyWorkspaceAPIKey(k *skycloak.WorkspaceAPIKey, m *workspaceAPIKeyModel) {
	m.ID = types.StringValue(k.ID)
	m.WorkspaceID = types.StringValue(k.WorkspaceID)
	m.Name = types.StringValue(k.Name)
	m.Prefix = types.StringValue(k.Prefix)
	m.CreatedAt = types.StringValue(k.CreatedAt)
	m.ProjectID = nullIfEmpty(k.ProjectID)
	m.Scopes = scopeSet(k.Scopes)
	if m.ExpiresAt.IsNull() || m.ExpiresAt.IsUnknown() || !sameInstant(m.ExpiresAt.ValueString(), k.ExpiresAt) {
		m.ExpiresAt = nullIfEmpty(k.ExpiresAt)
	}
}

func scopeSet(scopes []string) types.Set {
	vals := make([]types.String, len(scopes))
	for i, s := range scopes {
		vals[i] = types.StringValue(s)
	}
	set, _ := types.SetValueFrom(context.Background(), types.StringType, vals)
	return set
}

func (r *workspaceAPIKeyResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_workspace_api_key"
}

func (r *workspaceAPIKeyResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	useState := []planmodifier.String{stringplanmodifier.UseStateForUnknown()}
	resp.Schema = schema.Schema{
		MarkdownDescription: "A Skycloak Platform API key of the workspace the Platform API key in use belongs to. " +
			"The API has no update for a key, so changing `name`, `scopes`, `project_id` or `expires_at` replaces it: " +
			"the old key is revoked and a new one with a new `secret` is issued. Destroying the resource revokes the key. " +
			"The secret is shown once, when the key is created, so an imported key has no `secret`.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "API key ID (UUID).",
				PlanModifiers:       useState,
			},
			"workspace_id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "ID of the workspace the key belongs to.",
				PlanModifiers:       useState,
			},
			"name": schema.StringAttribute{
				Required:            true,
				Validators:          []validator.String{stringvalidator.LengthBetween(1, 100)},
				MarkdownDescription: "What the key is for. 1 to 100 characters. Changing it replaces the key.",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"scopes": schema.SetAttribute{
				Optional:    true,
				Computed:    true,
				ElementType: types.StringType,
				MarkdownDescription: "What the key may do, for example `projects:read`. Left out, the key gets every read scope. " +
					"A key made by a key can never hold a scope its maker lacks. Changing it replaces the key.",
				PlanModifiers: []planmodifier.Set{setplanmodifier.UseStateForUnknown(), setplanmodifier.RequiresReplace()},
			},
			"project_id": schema.StringAttribute{
				Optional: true,
				Validators: []validator.String{stringvalidator.RegexMatches(uuidPattern,
					"must be a project ID (UUID)")},
				MarkdownDescription: "The one project the key may act on. Left out, the key covers the whole workspace. Changing it replaces the key.",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"expires_at": schema.StringAttribute{
				Optional: true,
				Validators: []validator.String{stringvalidator.RegexMatches(rfc3339Pattern,
					"must be a UTC or offset date and time in RFC 3339 form, for example 2027-01-31T00:00:00Z")},
				MarkdownDescription: "When the key stops working, as an RFC 3339 date and time such as `2027-01-31T00:00:00Z`. " +
					"Left out, the key never expires. Changing it replaces the key.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"prefix": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The first characters of the secret, to tell keys apart.",
				PlanModifiers:       useState,
			},
			"created_at": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "When the key was created, as an RFC 3339 date and time.",
				PlanModifiers:       useState,
			},
			"secret": schema.StringAttribute{
				Computed:  true,
				Sensitive: true,
				MarkdownDescription: "The key's secret, sent as a bearer token. Known only from the apply that creates the key; " +
					"the API never shows it again, so an imported key has none.",
				PlanModifiers: useState,
			},
		},
	}
}

func (r *workspaceAPIKeyResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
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

func (r *workspaceAPIKeyResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan workspaceAPIKeyModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	in := skycloak.WorkspaceAPIKeyCreate{
		Name:      plan.Name.ValueString(),
		ProjectID: plan.ProjectID.ValueString(),
	}
	if !plan.Scopes.IsNull() && !plan.Scopes.IsUnknown() {
		var scopes []string
		resp.Diagnostics.Append(plan.Scopes.ElementsAs(ctx, &scopes, false)...)
		if resp.Diagnostics.HasError() {
			return
		}
		in.Scopes = scopes
	}
	if !plan.ExpiresAt.IsNull() {
		t, err := time.Parse(time.RFC3339, plan.ExpiresAt.ValueString())
		if err != nil {
			resp.Diagnostics.AddAttributeError(path.Root("expires_at"), "Invalid expires_at", err.Error())
			return
		}
		in.ExpiresAt = &t
	}

	created, err := r.client.CreateWorkspaceAPIKey(ctx, in)
	if err != nil {
		resp.Diagnostics.AddError("Unable to create API key", err.Error())
		return
	}
	applyWorkspaceAPIKey(created, &plan)
	plan.Secret = types.StringValue(created.Secret)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *workspaceAPIKeyResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state workspaceAPIKeyModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	k, err := r.client.GetWorkspaceAPIKey(ctx, state.ID.ValueString())
	if err != nil {
		if skycloak.IsNotFound(err) {
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.AddError("Unable to read API key", err.Error())
		return
	}
	applyWorkspaceAPIKey(k, &state)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Update is never reached: every argument replaces the key.
func (r *workspaceAPIKeyResource) Update(_ context.Context, _ resource.UpdateRequest, resp *resource.UpdateResponse) {
	resp.Diagnostics.AddError("API keys cannot be changed", "Every change to an API key replaces it.")
}

func (r *workspaceAPIKeyResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state workspaceAPIKeyModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.client.RevokeWorkspaceAPIKey(ctx, state.ID.ValueString()); err != nil {
		if skycloak.IsNotFound(err) {
			return
		}
		resp.Diagnostics.AddError("Unable to revoke API key", err.Error())
	}
}

func (r *workspaceAPIKeyResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if req.ID == "" {
		resp.Diagnostics.AddError("Invalid import ID", "expected the API key ID")
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), req.ID)...)
}

var (
	uuidPattern    = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	rfc3339Pattern = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}[Tt]\d{2}:\d{2}:\d{2}(\.\d+)?([Zz]|[+-]\d{2}:\d{2})$`)
)
