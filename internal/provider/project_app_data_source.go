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
	_ datasource.DataSource              = (*projectAppDataSource)(nil)
	_ datasource.DataSourceWithConfigure = (*projectAppDataSource)(nil)
)

type projectAppDataSource struct{ client *skycloak.PlatformClient }

// NewProjectAppDataSource returns the skycloak_project_app data source.
func NewProjectAppDataSource() datasource.DataSource { return &projectAppDataSource{} }

// The data source never holds the client secret, which only a create answers.
type projectAppDataSourceModel struct {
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
	CreatedAt                        types.String `tfsdk:"created_at"`
}

func (d *projectAppDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_project_app"
}

func (d *projectAppDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	strs := func(desc string) schema.Attribute {
		return schema.SetAttribute{Computed: true, ElementType: types.StringType, MarkdownDescription: desc}
	}
	resp.Schema = schema.Schema{
		MarkdownDescription: "Look up one app of a Skycloak Platform project by ID. The client secret is never returned.",
		Attributes: map[string]schema.Attribute{
			"id":                                  schema.StringAttribute{Required: true, MarkdownDescription: "App ID (UUID)."},
			"project_id":                          schema.StringAttribute{Required: true, MarkdownDescription: "ID of the project the app belongs to."},
			"name":                                schema.StringAttribute{Computed: true, MarkdownDescription: "The app's name, shown to users on the sign-in page."},
			"client_type":                         schema.StringAttribute{Computed: true, MarkdownDescription: "Whether the app holds a client secret: `confidential` or `public`."},
			"grant_types":                         strs("The grants the app may use."),
			"redirect_uris":                       strs("The exact addresses the project may send users back to after sign-in."),
			"post_logout_redirect_uris":           strs("The exact addresses the project may send users back to after sign-out."),
			"backchannel_logout_uri":              schema.StringAttribute{Computed: true, MarkdownDescription: "The https address the project posts a logout token to when a session of the app ends. Null when the app has none."},
			"backchannel_logout_session_required": schema.BoolAttribute{Computed: true, MarkdownDescription: "Whether the logout token always carries the `sid` claim."},
			"require_par":                         schema.BoolAttribute{Computed: true, MarkdownDescription: "Whether the app must push its authorization requests first (RFC 9126)."},
			"require_dpop":                        schema.BoolAttribute{Computed: true, MarkdownDescription: "Whether the app must send a DPoP proof with token requests (RFC 9449)."},
			"allowed_resources":                   strs("The resource indicators (RFC 8707) the app may ask tokens for."),
			"client_id":                           schema.StringAttribute{Computed: true, MarkdownDescription: "The OAuth client ID the app sends to the project's address."},
			"created_at":                          schema.StringAttribute{Computed: true, MarkdownDescription: "When the app was created, as an RFC 3339 time."},
		},
	}
}

func (d *projectAppDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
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

func (d *projectAppDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var cfg projectAppDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}

	a, err := d.client.GetApp(ctx, cfg.ProjectID.ValueString(), cfg.ID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Unable to read app", err.Error())
		return
	}
	m := projectAppModel{}
	applyApp(a, &m)
	cfg = projectAppDataSourceModel{
		ID: m.ID, ProjectID: m.ProjectID, Name: m.Name, ClientType: m.ClientType, GrantTypes: m.GrantTypes,
		RedirectURIs: m.RedirectURIs, PostLogoutRedirectURIs: m.PostLogoutRedirectURIs,
		BackchannelLogoutURI:             m.BackchannelLogoutURI,
		BackchannelLogoutSessionRequired: m.BackchannelLogoutSessionRequired,
		RequirePar:                       m.RequirePar, RequireDpop: m.RequireDpop, AllowedResources: m.AllowedResources,
		ClientID: m.ClientID, CreatedAt: m.CreatedAt,
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &cfg)...)
}
