package provider

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/ephemeral"
	"github.com/hashicorp/terraform-plugin-framework/ephemeral/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/sky-cloak/terraform-provider-skycloak/internal/skycloak"
)

var (
	_ ephemeral.EphemeralResource              = (*projectAppEphemeral)(nil)
	_ ephemeral.EphemeralResourceWithConfigure = (*projectAppEphemeral)(nil)
	_ ephemeral.EphemeralResourceWithClose     = (*projectAppEphemeral)(nil)
)

// projectAppEphemeral registers a confidential app whose secret reaches the
// configuration without being written to the plan or the state.
type projectAppEphemeral struct {
	client *skycloak.PlatformClient
}

// NewProjectAppEphemeralResource returns the skycloak_project_app ephemeral resource.
func NewProjectAppEphemeralResource() ephemeral.EphemeralResource {
	return &projectAppEphemeral{}
}

type projectAppEphemeralModel struct {
	ID               types.String `tfsdk:"id"`
	ProjectID        types.String `tfsdk:"project_id"`
	Name             types.String `tfsdk:"name"`
	GrantTypes       types.Set    `tfsdk:"grant_types"`
	RedirectURIs     types.Set    `tfsdk:"redirect_uris"`
	RequirePar       types.Bool   `tfsdk:"require_par"`
	RequireDpop      types.Bool   `tfsdk:"require_dpop"`
	AllowedResources types.Set    `tfsdk:"allowed_resources"`
	ClientID         types.String `tfsdk:"client_id"`
	ClientSecret     types.String `tfsdk:"client_secret"`
}

func (r *projectAppEphemeral) Metadata(_ context.Context, req ephemeral.MetadataRequest, resp *ephemeral.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_project_app"
}

func (r *projectAppEphemeral) Schema(_ context.Context, _ ephemeral.SchemaRequest, resp *ephemeral.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "A confidential app of a Skycloak Platform project that lives for one Terraform run. Opening it " +
			"registers an app and gives its client secret to the configuration; the secret is never written to the plan or " +
			"the state. The app is deleted when the run closes it. " +
			"Terraform can open it during plan as well as apply, so each can register and delete an app, each with a different secret. " +
			"To keep an app, manage it with the `skycloak_project_app` resource.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{Computed: true, MarkdownDescription: "App ID (UUID)."},
			"project_id": schema.StringAttribute{
				Required: true,
				Validators: []validator.String{stringvalidator.RegexMatches(uuidPattern,
					"must be a project ID (UUID in lower case)")},
				MarkdownDescription: "ID of the project the app belongs to.",
			},
			"name": schema.StringAttribute{
				Required:            true,
				Validators:          []validator.String{stringvalidator.LengthBetween(1, 100)},
				MarkdownDescription: "The app's name, shown to users on the sign-in page. 1 to 100 characters.",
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
				Optional:            true,
				ElementType:         types.StringType,
				MarkdownDescription: "The exact addresses the project may send users back to after sign-in. Defaults to none.",
			},
			"require_par": schema.BoolAttribute{
				Optional:            true,
				MarkdownDescription: "Whether the app must push its authorization requests first (RFC 9126). Defaults to `false`.",
			},
			"require_dpop": schema.BoolAttribute{
				Optional:            true,
				MarkdownDescription: "Whether the app must send a DPoP proof with token requests (RFC 9449). Defaults to `false`.",
			},
			"allowed_resources": schema.SetAttribute{
				Optional:    true,
				ElementType: types.StringType,
				MarkdownDescription: "The resource indicators (RFC 8707) the app may ask tokens for: absolute URIs with no fragment. " +
					"Defaults to none.",
			},
			"client_id": schema.StringAttribute{Computed: true, MarkdownDescription: "The OAuth client ID the app sends to the project's address."},
			"client_secret": schema.StringAttribute{
				Computed:            true,
				Sensitive:           true,
				MarkdownDescription: "The app's client secret.",
			},
		},
	}
}

func (r *projectAppEphemeral) Configure(ctx context.Context, req ephemeral.ConfigureRequest, resp *ephemeral.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	var meta ephemeral.MetadataResponse
	r.Metadata(ctx, ephemeral.MetadataRequest{ProviderTypeName: "skycloak"}, &meta)
	client, summary, detail := resolve(req.ProviderData, platformProduct, meta.TypeName)
	if client == nil {
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	c, ok := client.(*skycloak.PlatformClient)
	if !ok {
		resp.Diagnostics.AddError("Unexpected provider data", fmt.Sprintf("expected *skycloak.PlatformClient, got %T", client))
		return
	}
	r.client = c
}

const ephemeralAppKey = "app"

// ephemeralApp is what Close needs to delete the app Open registered.
type ephemeralApp struct {
	ProjectID string `json:"project_id"`
	ID        string `json:"id"`
}

func (r *projectAppEphemeral) Open(ctx context.Context, req ephemeral.OpenRequest, resp *ephemeral.OpenResponse) {
	var cfg projectAppEphemeralModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	in := skycloak.AppCreate{
		Name:             cfg.Name.ValueString(),
		ClientType:       skycloak.AppClientTypeConfidential,
		GrantTypes:       setStrings(ctx, cfg.GrantTypes, &resp.Diagnostics),
		RedirectURIs:     setStrings(ctx, cfg.RedirectURIs, &resp.Diagnostics),
		RequirePar:       cfg.RequirePar.ValueBool(),
		RequireDpop:      cfg.RequireDpop.ValueBool(),
		AllowedResources: setStrings(ctx, cfg.AllowedResources, &resp.Diagnostics),
	}
	if resp.Diagnostics.HasError() {
		return
	}
	created, err := r.client.CreateApp(ctx, cfg.ProjectID.ValueString(), in)
	if err != nil {
		resp.Diagnostics.AddError("Unable to create app", err.Error())
		return
	}
	private, err := json.Marshal(ephemeralApp{ProjectID: cfg.ProjectID.ValueString(), ID: created.ID})
	if err != nil {
		resp.Diagnostics.AddError("Unable to create app", err.Error())
		return
	}
	cfg.ID = types.StringValue(created.ID)
	cfg.ClientID = types.StringValue(created.ClientID)
	cfg.ClientSecret = types.StringValue(created.ClientSecret)
	resp.Diagnostics.Append(resp.Result.Set(ctx, &cfg)...)
	resp.Diagnostics.Append(resp.Private.SetKey(ctx, ephemeralAppKey, private)...)
}

func (r *projectAppEphemeral) Close(ctx context.Context, req ephemeral.CloseRequest, resp *ephemeral.CloseResponse) {
	private, diags := req.Private.GetKey(ctx, ephemeralAppKey)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() || len(private) == 0 {
		return
	}
	var app ephemeralApp
	if err := json.Unmarshal(private, &app); err != nil {
		resp.Diagnostics.AddError("Unable to delete app", "the stored app ID is unreadable: "+err.Error())
		return
	}
	if err := r.client.DeleteApp(ctx, app.ProjectID, app.ID); err != nil && !skycloak.IsNotFound(err) {
		resp.Diagnostics.AddError("Unable to delete app", err.Error())
	}
}
