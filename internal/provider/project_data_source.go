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
	_ datasource.DataSource              = (*projectDataSource)(nil)
	_ datasource.DataSourceWithConfigure = (*projectDataSource)(nil)
)

type projectDataSource struct{ client *skycloak.PlatformClient }

// NewProjectDataSource returns the skycloak_project data source.
func NewProjectDataSource() datasource.DataSource { return &projectDataSource{} }

type projectDataSourceModel struct {
	ID          types.String `tfsdk:"id"`
	WorkspaceID types.String `tfsdk:"workspace_id"`
	DisplayName types.String `tfsdk:"display_name"`
	Environment types.String `tfsdk:"environment"`
	Region      types.String `tfsdk:"region"`
	Name        types.String `tfsdk:"name"`
	Address     types.String `tfsdk:"address"`
	Issuer      types.String `tfsdk:"issuer"`
	State       types.String `tfsdk:"state"`
}

func (d *projectDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_project"
}

func (d *projectDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Look up one Skycloak Platform project of the workspace by ID.",
		Attributes: map[string]schema.Attribute{
			"id":           schema.StringAttribute{Required: true, MarkdownDescription: "Project ID (UUID)."},
			"workspace_id": schema.StringAttribute{Computed: true, MarkdownDescription: "ID of the workspace the project belongs to."},
			"display_name": schema.StringAttribute{Computed: true, MarkdownDescription: "A name for people."},
			"environment":  schema.StringAttribute{Computed: true, MarkdownDescription: "What the project is for: `production`, `staging` or `development`."},
			"region":       schema.StringAttribute{Computed: true, MarkdownDescription: "The region the project's users live in: `us` or `eu`."},
			"name":         schema.StringAttribute{Computed: true, MarkdownDescription: "The first label of the project's address."},
			"address":      schema.StringAttribute{Computed: true, MarkdownDescription: "The project's sign-in address, `{name}.{region}.skycloakid.com`."},
			"issuer":       schema.StringAttribute{Computed: true, MarkdownDescription: "The project's token issuer."},
			"state":        schema.StringAttribute{Computed: true, MarkdownDescription: "Whether the project serves sign-in: `active`, `suspended` or `deleted`."},
		},
	}
}

func (d *projectDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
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

func (d *projectDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var cfg projectDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}

	p, err := d.client.GetProject(ctx, cfg.ID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Unable to read project", err.Error())
		return
	}
	cfg.ID = types.StringValue(p.ID)
	cfg.WorkspaceID = types.StringValue(p.WorkspaceID)
	cfg.DisplayName = types.StringValue(p.DisplayName)
	cfg.Environment = types.StringValue(p.Environment)
	cfg.Region = types.StringValue(p.Region)
	cfg.Name = types.StringValue(p.Name)
	cfg.Address = types.StringValue(p.Address)
	cfg.Issuer = types.StringValue(p.Issuer)
	cfg.State = types.StringValue(p.State)
	resp.Diagnostics.Append(resp.State.Set(ctx, &cfg)...)
}
