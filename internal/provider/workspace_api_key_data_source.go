package provider

import (
	"context"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/sky-cloak/terraform-provider-skycloak/internal/skycloak"
)

var (
	_ datasource.DataSource              = (*workspaceAPIKeyDataSource)(nil)
	_ datasource.DataSourceWithConfigure = (*workspaceAPIKeyDataSource)(nil)
)

type workspaceAPIKeyDataSource struct{ client *skycloak.PlatformClient }

// NewWorkspaceAPIKeyDataSource returns the skycloak_workspace_api_key data source.
func NewWorkspaceAPIKeyDataSource() datasource.DataSource { return &workspaceAPIKeyDataSource{} }

type workspaceAPIKeyDataSourceModel struct {
	ID          types.String `tfsdk:"id"`
	WorkspaceID types.String `tfsdk:"workspace_id"`
	Name        types.String `tfsdk:"name"`
	Scopes      types.Set    `tfsdk:"scopes"`
	ProjectID   types.String `tfsdk:"project_id"`
	ExpiresAt   types.String `tfsdk:"expires_at"`
	Prefix      types.String `tfsdk:"prefix"`
	CreatedAt   types.String `tfsdk:"created_at"`
	LastUsedAt  types.String `tfsdk:"last_used_at"`
}

func (d *workspaceAPIKeyDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_workspace_api_key"
}

func (d *workspaceAPIKeyDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Look up one Skycloak Platform API key of the workspace by ID. The secret is shown only when a key is created, so this data source never returns it.",
		Attributes: map[string]schema.Attribute{
			"id":           schema.StringAttribute{Required: true, MarkdownDescription: "API key ID (UUID)."},
			"workspace_id": schema.StringAttribute{Computed: true, MarkdownDescription: "ID of the workspace the key belongs to."},
			"name":         schema.StringAttribute{Computed: true, MarkdownDescription: "What the key is for."},
			"scopes":       schema.SetAttribute{Computed: true, ElementType: types.StringType, MarkdownDescription: "What the key may do, for example `projects:read`."},
			"project_id":   schema.StringAttribute{Computed: true, MarkdownDescription: "The one project the key may act on. Not set when the key covers the whole workspace."},
			"expires_at":   schema.StringAttribute{Computed: true, MarkdownDescription: "When the key stops working, as an RFC 3339 date and time. Not set when it never expires."},
			"prefix":       schema.StringAttribute{Computed: true, MarkdownDescription: "The first characters of the secret, to tell keys apart."},
			"created_at":   schema.StringAttribute{Computed: true, MarkdownDescription: "When the key was created, as an RFC 3339 date and time."},
			"last_used_at": schema.StringAttribute{Computed: true, MarkdownDescription: "When the key last called the API. Not set if it never has."},
		},
	}
}

func (d *workspaceAPIKeyDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	client, ok := req.ProviderData.(*skycloak.PlatformClient)
	if !ok {
		resp.Diagnostics.AddError("Unexpected provider data", fmt.Sprintf("expected *skycloak.PlatformClient, got %T", req.ProviderData))
		return
	}
	d.client = client
}

func (d *workspaceAPIKeyDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var cfg workspaceAPIKeyDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}

	k, err := d.client.GetWorkspaceAPIKey(ctx, cfg.ID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Unable to read API key", err.Error())
		return
	}
	cfg.ID = types.StringValue(k.ID)
	cfg.WorkspaceID = types.StringValue(k.WorkspaceID)
	cfg.Name = types.StringValue(k.Name)
	cfg.Scopes = scopeSet(k.Scopes)
	cfg.ProjectID = nullIfEmpty(k.ProjectID)
	cfg.ExpiresAt = nullIfEmpty(k.ExpiresAt)
	cfg.Prefix = types.StringValue(k.Prefix)
	cfg.CreatedAt = types.StringValue(k.CreatedAt)
	cfg.LastUsedAt = nullIfEmpty(k.LastUsedAt)
	resp.Diagnostics.Append(resp.State.Set(ctx, &cfg)...)
}
