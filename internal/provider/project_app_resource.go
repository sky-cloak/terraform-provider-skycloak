package provider

import (
	"context"
	"fmt"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/setdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/sky-cloak/terraform-provider-skycloak/internal/skycloak"
)

var (
	_ resource.Resource                = (*projectAppResource)(nil)
	_ resource.ResourceWithConfigure   = (*projectAppResource)(nil)
	_ resource.ResourceWithImportState = (*projectAppResource)(nil)
)

type projectAppResource struct{ client *skycloak.PlatformClient }

// NewProjectAppResource returns the skycloak_project_app resource.
func NewProjectAppResource() resource.Resource { return &projectAppResource{} }

type projectAppModel struct {
	ID                               types.String `tfsdk:"id"`
	ProjectID                        types.String `tfsdk:"project_id"`
	Name                             types.String `tfsdk:"name"`
	ClientType                       types.String `tfsdk:"client_type"`
	GrantTypes                       types.Set    `tfsdk:"grant_types"`
	RedirectURIs                     types.Set    `tfsdk:"redirect_uris"`
	PostLogoutRedirectURIs           types.Set    `tfsdk:"post_logout_redirect_uris"`
	BackchannelLogoutURI             types.String `tfsdk:"backchannel_logout_uri"`
	BackchannelLogoutSessionRequired types.Bool   `tfsdk:"backchannel_logout_session_required"`
	RequirePar                       types.Bool   `tfsdk:"require_par"`
	RequireDpop                      types.Bool   `tfsdk:"require_dpop"`
	AllowedResources                 types.Set    `tfsdk:"allowed_resources"`
	ClientID                         types.String `tfsdk:"client_id"`
	ClientSecret                     types.String `tfsdk:"client_secret"`
	CreatedAt                        types.String `tfsdk:"created_at"`
}

func stringSet(in []string) types.Set {
	vals := make([]attr.Value, 0, len(in))
	for _, s := range in {
		vals = append(vals, types.StringValue(s))
	}
	return types.SetValueMust(types.StringType, vals)
}

func setStrings(ctx context.Context, s types.Set, diags *diag.Diagnostics) []string {
	out := []string{}
	if s.IsNull() || s.IsUnknown() {
		return out
	}
	diags.Append(s.ElementsAs(ctx, &out, false)...)
	return out
}

// applyApp copies what the API reports onto the model. The client secret is
// left as it is: the API answers it once, at create.
func applyApp(a *skycloak.App, m *projectAppModel) {
	m.ID = types.StringValue(a.ID)
	m.ProjectID = types.StringValue(a.ProjectID)
	m.Name = types.StringValue(a.Name)
	m.ClientType = types.StringValue(a.ClientType)
	m.GrantTypes = stringSet(a.GrantTypes)
	m.RedirectURIs = stringSet(a.RedirectURIs)
	m.PostLogoutRedirectURIs = stringSet(a.PostLogoutRedirectURIs)
	m.BackchannelLogoutURI = types.StringNull()
	if a.BackchannelLogoutURI != "" {
		m.BackchannelLogoutURI = types.StringValue(a.BackchannelLogoutURI)
	}
	m.BackchannelLogoutSessionRequired = types.BoolValue(a.BackchannelLogoutSessionRequired)
	m.RequirePar = types.BoolValue(a.RequirePar)
	m.RequireDpop = types.BoolValue(a.RequireDpop)
	m.AllowedResources = stringSet(a.AllowedResources)
	m.ClientID = types.StringValue(a.ClientID)
	m.CreatedAt = types.StringValue(a.CreatedAt)
}

func (r *projectAppResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_project_app"
}

func (r *projectAppResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	useState := []planmodifier.String{stringplanmodifier.UseStateForUnknown()}
	emptySet := setdefault.StaticValue(types.SetValueMust(types.StringType, nil))
	resp.Schema = schema.Schema{
		MarkdownDescription: "An OpenID Connect and OAuth 2.1 app registered in a Skycloak Platform project. " +
			"Changing `project_id` or `client_type` replaces the app. A confidential app's `client_secret` is answered once, " +
			"when the app is created, and Terraform keeps it in the state from then on. To get a new secret, replace the app.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "App ID (UUID).",
				PlanModifiers:       useState,
			},
			"project_id": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "ID of the project the app belongs to. Changing it replaces the app.",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"name": schema.StringAttribute{
				Required:            true,
				Validators:          []validator.String{stringvalidator.LengthBetween(1, 100)},
				MarkdownDescription: "The app's name, shown to users on the sign-in page. 1 to 100 characters.",
			},
			"client_type": schema.StringAttribute{
				Required:            true,
				Validators:          []validator.String{stringvalidator.OneOf("confidential", "public")},
				MarkdownDescription: "Whether the app holds a client secret: `confidential` or `public`. Changing it replaces the app.",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"grant_types": schema.SetAttribute{
				Required:    true,
				ElementType: types.StringType,
				Validators: []validator.Set{
					setvalidator.SizeAtLeast(1),
					setvalidator.ValueStringsAre(stringvalidator.OneOf("authorization_code", "refresh_token", "client_credentials")),
				},
				MarkdownDescription: "The grants the app may use: `authorization_code`, `refresh_token` and `client_credentials`.",
			},
			"redirect_uris": schema.SetAttribute{
				Required:            true,
				ElementType:         types.StringType,
				MarkdownDescription: "The exact addresses the project may send users back to after sign-in.",
			},
			"post_logout_redirect_uris": schema.SetAttribute{
				Optional:            true,
				Computed:            true,
				ElementType:         types.StringType,
				Default:             emptySet,
				MarkdownDescription: "The exact addresses the project may send users back to after sign-out. Defaults to none.",
			},
			"backchannel_logout_uri": schema.StringAttribute{
				Optional: true,
				MarkdownDescription: "The https address the project posts a logout token to when a session of the app ends " +
					"(OpenID Connect Back-Channel Logout 1.0). Remove the argument to remove the address.",
			},
			"backchannel_logout_session_required": schema.BoolAttribute{
				Optional:            true,
				Computed:            true,
				Default:             booldefault.StaticBool(false),
				MarkdownDescription: "Whether the logout token always carries the `sid` claim. Only meaningful with `backchannel_logout_uri`. Defaults to `false`.",
			},
			"require_par": schema.BoolAttribute{
				Optional: true,
				Computed: true,
				Default:  booldefault.StaticBool(false),
				MarkdownDescription: "Whether the project refuses an authorization request the app did not first push to its " +
					"pushed authorization request endpoint (RFC 9126). Defaults to `false`.",
			},
			"require_dpop": schema.BoolAttribute{
				Optional: true,
				Computed: true,
				Default:  booldefault.StaticBool(false),
				MarkdownDescription: "Whether the project refuses a token request from the app without a DPoP proof (RFC 9449). " +
					"Defaults to `false`.",
			},
			"allowed_resources": schema.SetAttribute{
				Optional:    true,
				Computed:    true,
				ElementType: types.StringType,
				Default:     emptySet,
				MarkdownDescription: "The resource indicators (RFC 8707) the app may ask tokens for: absolute URIs with no fragment. " +
					"Defaults to none.",
			},
			"client_id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The OAuth client ID the app sends to the project's address.",
				PlanModifiers:       useState,
			},
			"client_secret": schema.StringAttribute{
				Computed:  true,
				Sensitive: true,
				MarkdownDescription: "The client secret of a confidential app. It is answered once, when the app is created, and kept " +
					"in the state from then on. Null for a public app and for an imported app.",
				PlanModifiers: useState,
			},
			"created_at": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "When the app was created, as an RFC 3339 time.",
				PlanModifiers:       useState,
			},
		},
	}
}

func (r *projectAppResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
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

func (r *projectAppResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan projectAppModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	created, err := r.client.CreateApp(ctx, plan.ProjectID.ValueString(), skycloak.AppCreate{
		Name:                             plan.Name.ValueString(),
		ClientType:                       plan.ClientType.ValueString(),
		GrantTypes:                       setStrings(ctx, plan.GrantTypes, &resp.Diagnostics),
		RedirectURIs:                     setStrings(ctx, plan.RedirectURIs, &resp.Diagnostics),
		PostLogoutRedirectURIs:           setStrings(ctx, plan.PostLogoutRedirectURIs, &resp.Diagnostics),
		BackchannelLogoutURI:             plan.BackchannelLogoutURI.ValueString(),
		BackchannelLogoutSessionRequired: plan.BackchannelLogoutSessionRequired.ValueBool(),
		RequirePar:                       plan.RequirePar.ValueBool(),
		RequireDpop:                      plan.RequireDpop.ValueBool(),
		AllowedResources:                 setStrings(ctx, plan.AllowedResources, &resp.Diagnostics),
	})
	if resp.Diagnostics.HasError() {
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Unable to create app", err.Error())
		return
	}
	applyApp(created, &plan)
	// The secret is answered now and never again, so it is stored before anything
	// else can fail. A public app has none.
	plan.ClientSecret = types.StringNull()
	if created.ClientSecret != "" {
		plan.ClientSecret = types.StringValue(created.ClientSecret)
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *projectAppResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state projectAppModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	a, err := r.client.GetApp(ctx, state.ProjectID.ValueString(), state.ID.ValueString())
	if err != nil {
		if skycloak.IsNotFound(err) {
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.AddError("Unable to read app", err.Error())
		return
	}
	applyApp(a, &state)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *projectAppResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state projectAppModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Only send what changed.
	var in skycloak.AppUpdate
	if !plan.Name.Equal(state.Name) {
		in.Name = plan.Name.ValueStringPointer()
	}
	setChange := func(p, s types.Set) *[]string {
		if p.Equal(s) {
			return nil
		}
		v := setStrings(ctx, p, &resp.Diagnostics)
		return &v
	}
	in.GrantTypes = setChange(plan.GrantTypes, state.GrantTypes)
	in.RedirectURIs = setChange(plan.RedirectURIs, state.RedirectURIs)
	in.PostLogoutRedirectURIs = setChange(plan.PostLogoutRedirectURIs, state.PostLogoutRedirectURIs)
	in.AllowedResources = setChange(plan.AllowedResources, state.AllowedResources)
	if !plan.BackchannelLogoutURI.Equal(state.BackchannelLogoutURI) {
		if plan.BackchannelLogoutURI.IsNull() {
			in.RemoveBackchannelLogoutURI = true
		} else {
			in.BackchannelLogoutURI = plan.BackchannelLogoutURI.ValueStringPointer()
		}
	}
	if !plan.BackchannelLogoutSessionRequired.Equal(state.BackchannelLogoutSessionRequired) {
		in.BackchannelLogoutSessionRequired = plan.BackchannelLogoutSessionRequired.ValueBoolPointer()
	}
	if !plan.RequirePar.Equal(state.RequirePar) {
		in.RequirePar = plan.RequirePar.ValueBoolPointer()
	}
	if !plan.RequireDpop.Equal(state.RequireDpop) {
		in.RequireDpop = plan.RequireDpop.ValueBoolPointer()
	}
	if resp.Diagnostics.HasError() {
		return
	}

	updated, err := r.client.UpdateApp(ctx, state.ProjectID.ValueString(), state.ID.ValueString(), in)
	if err != nil {
		resp.Diagnostics.AddError("Unable to update app", err.Error())
		return
	}
	applyApp(updated, &state)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *projectAppResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state projectAppModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	if err := r.client.DeleteApp(ctx, state.ProjectID.ValueString(), state.ID.ValueString()); err != nil {
		if skycloak.IsNotFound(err) {
			return
		}
		resp.Diagnostics.AddError("Unable to delete app", err.Error())
	}
}

func (r *projectAppResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	projectID, appID, ok := strings.Cut(req.ID, "/")
	if !ok || projectID == "" || appID == "" || strings.Contains(appID, "/") {
		resp.Diagnostics.AddError("Invalid import ID", "expected the project ID and the app ID, as project_id/app_id")
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("project_id"), projectID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), appID)...)
}
