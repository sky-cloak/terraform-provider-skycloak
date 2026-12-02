package provider

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/ephemeral"
	"github.com/hashicorp/terraform-plugin-framework/ephemeral/schema"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/sky-cloak/terraform-provider-skycloak/internal/skycloak"
)

var (
	_ ephemeral.EphemeralResource              = (*workspaceAPIKeyEphemeral)(nil)
	_ ephemeral.EphemeralResourceWithConfigure = (*workspaceAPIKeyEphemeral)(nil)
	_ ephemeral.EphemeralResourceWithClose     = (*workspaceAPIKeyEphemeral)(nil)
)

// workspaceAPIKeyEphemeral issues a key whose secret reaches the configuration
// without being written to the plan or the state.
type workspaceAPIKeyEphemeral struct {
	client *skycloak.PlatformClient
}

// NewWorkspaceAPIKeyEphemeralResource returns the skycloak_workspace_api_key ephemeral resource.
func NewWorkspaceAPIKeyEphemeralResource() ephemeral.EphemeralResource {
	return &workspaceAPIKeyEphemeral{}
}

type workspaceAPIKeyEphemeralModel struct {
	ID        types.String `tfsdk:"id"`
	Name      types.String `tfsdk:"name"`
	Scopes    types.Set    `tfsdk:"scopes"`
	ProjectID types.String `tfsdk:"project_id"`
	ExpiresAt types.String `tfsdk:"expires_at"`
	Prefix    types.String `tfsdk:"prefix"`
	Secret    types.String `tfsdk:"secret"`
}

func (r *workspaceAPIKeyEphemeral) Metadata(_ context.Context, req ephemeral.MetadataRequest, resp *ephemeral.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_workspace_api_key"
}

func (r *workspaceAPIKeyEphemeral) Schema(_ context.Context, _ ephemeral.SchemaRequest, resp *ephemeral.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "A Skycloak Platform API key that lives for one Terraform run. Opening it issues a key and " +
			"gives its secret to the configuration; the secret is never written to the plan or the state. " +
			"The key is revoked when the run closes it. To keep a key, manage it with the `skycloak_workspace_api_key` resource.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{Computed: true, MarkdownDescription: "API key ID (UUID)."},
			"name": schema.StringAttribute{
				Required:            true,
				Validators:          []validator.String{stringvalidator.LengthBetween(1, 100)},
				MarkdownDescription: "What the key is for. 1 to 100 characters.",
			},
			"scopes": schema.SetAttribute{
				Optional:    true,
				ElementType: types.StringType,
				MarkdownDescription: "What the key may do, for example `projects:read`. Left out, the key gets every read scope. " +
					"A key made by a key can never hold a scope its maker lacks.",
			},
			"project_id": schema.StringAttribute{
				Optional: true,
				Validators: []validator.String{stringvalidator.RegexMatches(uuidPattern,
					"must be a project ID (UUID in lower case)")},
				MarkdownDescription: "The one project the key may act on. Left out, the key covers the whole workspace.",
			},
			"expires_at": schema.StringAttribute{
				Optional: true,
				Validators: []validator.String{stringvalidator.RegexMatches(rfc3339Pattern,
					"must be a UTC or offset date and time in RFC 3339 form, for example 2027-01-31T00:00:00Z")},
				MarkdownDescription: "When the key stops working, as an RFC 3339 date and time such as `2027-01-31T00:00:00Z`. Left out, the key never expires.",
			},
			"prefix": schema.StringAttribute{Computed: true, MarkdownDescription: "The first characters of the secret, to tell keys apart."},
			"secret": schema.StringAttribute{
				Computed:            true,
				Sensitive:           true,
				MarkdownDescription: "The key's secret, sent as a bearer token.",
			},
		},
	}
}

func (r *workspaceAPIKeyEphemeral) Configure(ctx context.Context, req ephemeral.ConfigureRequest, resp *ephemeral.ConfigureResponse) {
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

const ephemeralKeyIDKey = "api_key_id"

func (r *workspaceAPIKeyEphemeral) Open(ctx context.Context, req ephemeral.OpenRequest, resp *ephemeral.OpenResponse) {
	var cfg workspaceAPIKeyEphemeralModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	in := skycloak.WorkspaceAPIKeyCreate{Name: cfg.Name.ValueString(), ProjectID: cfg.ProjectID.ValueString()}
	if !cfg.Scopes.IsNull() {
		var scopes []string
		resp.Diagnostics.Append(cfg.Scopes.ElementsAs(ctx, &scopes, false)...)
		if resp.Diagnostics.HasError() {
			return
		}
		in.Scopes = scopes
	}
	if !cfg.ExpiresAt.IsNull() {
		t, err := time.Parse(time.RFC3339, cfg.ExpiresAt.ValueString())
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
	cfg.ID = types.StringValue(created.ID)
	cfg.Prefix = types.StringValue(created.Prefix)
	cfg.Secret = types.StringValue(created.Secret)
	resp.Diagnostics.Append(resp.Result.Set(ctx, &cfg)...)
	resp.Diagnostics.Append(resp.Private.SetKey(ctx, ephemeralKeyIDKey, []byte(strconv.Quote(created.ID)))...)
}

func (r *workspaceAPIKeyEphemeral) Close(ctx context.Context, req ephemeral.CloseRequest, resp *ephemeral.CloseResponse) {
	id, diags := req.Private.GetKey(ctx, ephemeralKeyIDKey)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() || len(id) == 0 {
		return
	}
	keyID, err := strconv.Unquote(string(id))
	if err != nil {
		resp.Diagnostics.AddError("Unable to revoke API key", "the stored key ID is unreadable: "+err.Error())
		return
	}
	if err := r.client.RevokeWorkspaceAPIKey(ctx, keyID); err != nil && !skycloak.IsNotFound(err) {
		resp.Diagnostics.AddError("Unable to revoke API key", err.Error())
	}
}
