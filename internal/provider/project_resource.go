package provider

import (
	"context"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/sky-cloak/terraform-provider-skycloak/internal/skycloak"
)

var (
	_ resource.Resource                = (*projectResource)(nil)
	_ resource.ResourceWithConfigure   = (*projectResource)(nil)
	_ resource.ResourceWithImportState = (*projectResource)(nil)
)

type projectResource struct{ client *skycloak.PlatformClient }

// NewProjectResource returns the skycloak_project resource.
func NewProjectResource() resource.Resource { return &projectResource{} }

type projectModel struct {
	ID                 types.String `tfsdk:"id"`
	WorkspaceID        types.String `tfsdk:"workspace_id"`
	DisplayName        types.String `tfsdk:"display_name"`
	Environment        types.String `tfsdk:"environment"`
	Region             types.String `tfsdk:"region"`
	DeletionProtection types.Bool   `tfsdk:"deletion_protection"`
	Name               types.String `tfsdk:"name"`
	Address            types.String `tfsdk:"address"`
	Issuer             types.String `tfsdk:"issuer"`
	State              types.String `tfsdk:"state"`
}

// applyProject copies what the API reports onto the model. The Terraform-only
// deletion_protection is left as it is.
func applyProject(p *skycloak.Project, m *projectModel) {
	m.ID = types.StringValue(p.ID)
	m.WorkspaceID = types.StringValue(p.WorkspaceID)
	m.DisplayName = types.StringValue(p.DisplayName)
	m.Environment = types.StringValue(p.Environment)
	m.Region = types.StringValue(p.Region)
	m.Name = types.StringValue(p.Name)
	m.Address = types.StringValue(p.Address)
	m.Issuer = types.StringValue(p.Issuer)
	m.State = types.StringValue(p.State)
}

func (r *projectResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_project"
}

func (r *projectResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	useState := []planmodifier.String{stringplanmodifier.UseStateForUnknown()}
	resp.Schema = schema.Schema{
		MarkdownDescription: "A Skycloak Platform project: one isolated sign-in space with its own apps, users and settings, " +
			"served at a permanent address. The project is created in the workspace the Platform API key belongs to, " +
			"together with a default app that this resource does not manage. Changing `region` replaces the project. " +
			"`deletion_protection` is on by default: set it to `false` and apply before destroying the project.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Project ID (UUID).",
				PlanModifiers:       useState,
			},
			"workspace_id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "ID of the workspace the project belongs to.",
				PlanModifiers:       useState,
			},
			"display_name": schema.StringAttribute{
				Required:            true,
				Validators:          []validator.String{stringvalidator.LengthBetween(1, 100)},
				MarkdownDescription: "A name for people, for example `Production`. 1 to 100 characters.",
			},
			"environment": schema.StringAttribute{
				Optional:            true,
				Computed:            true,
				Default:             stringdefault.StaticString("development"),
				Validators:          []validator.String{stringvalidator.OneOf("production", "staging", "development")},
				MarkdownDescription: "What the project is for: `production`, `staging` or `development`. A label only. Defaults to `development`.",
			},
			"region": schema.StringAttribute{
				Required:            true,
				Validators:          []validator.String{stringvalidator.OneOf("us", "eu")},
				MarkdownDescription: "The region the project's users live in: `us` or `eu`. Changing it replaces the project.",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"deletion_protection": schema.BoolAttribute{
				Optional: true,
				Computed: true,
				Default:  booldefault.StaticBool(true),
				MarkdownDescription: "Whether destroying the project is refused. Defaults to `true`; set it to `false` and apply " +
					"before the project can be destroyed. Kept by Terraform only, never sent to the API.",
			},
			"name": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The first label of the project's address, generated at creation. Permanent.",
				PlanModifiers:       useState,
			},
			"address": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The project's sign-in address, `{name}.{region}.skycloakid.com`. Permanent.",
				PlanModifiers:       useState,
			},
			"issuer": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The project's token issuer, `https://{name}.{region}.skycloakid.com`.",
				PlanModifiers:       useState,
			},
			"state": schema.StringAttribute{
				Computed:            true,
				PlanModifiers:       useState,
				MarkdownDescription: "Whether the project serves sign-in: `active`, `suspended` or `deleted`.",
			},
		},
	}
}

func (r *projectResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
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

func (r *projectResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan projectModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	created, err := r.client.CreateProject(ctx, skycloak.ProjectCreate{
		DisplayName: plan.DisplayName.ValueString(),
		Region:      plan.Region.ValueString(),
		Environment: plan.Environment.ValueString(),
	})
	if err != nil {
		resp.Diagnostics.AddError("Unable to create project", err.Error())
		return
	}
	applyProject(created, &plan)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *projectResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state projectModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	p, err := r.client.GetProject(ctx, state.ID.ValueString())
	if err != nil {
		if skycloak.IsNotFound(err) {
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.AddError("Unable to read project", err.Error())
		return
	}
	// A deleted project is kept by the API for a while and can be restored, but
	// to Terraform it is gone: planning must offer to create it again.
	if p.State == skycloak.ProjectStateDeleted {
		resp.State.RemoveResource(ctx)
		return
	}
	applyProject(p, &state)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *projectResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state projectModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Only send what changed. A change to deletion_protection alone is Terraform's
	// own and needs no call.
	var in skycloak.ProjectUpdate
	if !plan.DisplayName.Equal(state.DisplayName) {
		in.DisplayName = plan.DisplayName.ValueStringPointer()
	}
	if !plan.Environment.Equal(state.Environment) {
		in.Environment = plan.Environment.ValueStringPointer()
	}
	if in.DisplayName != nil || in.Environment != nil {
		updated, err := r.client.UpdateProject(ctx, state.ID.ValueString(), in)
		if err != nil {
			resp.Diagnostics.AddError("Unable to update project", err.Error())
			return
		}
		applyProject(updated, &state)
	}
	state.DeletionProtection = plan.DeletionProtection
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *projectResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state projectModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Deleting a project stops sign-in at its address at once, and its address is
	// never reused. The error leaves the project and its state untouched.
	if state.DeletionProtection.IsNull() || state.DeletionProtection.ValueBool() {
		resp.Diagnostics.AddError("Project has deletion protection",
			fmt.Sprintf("skycloak_project %q cannot be destroyed while deletion_protection is true. "+
				"Set deletion_protection = false, run terraform apply, then destroy it again.", state.DisplayName.ValueString()))
		return
	}
	if err := r.client.DeleteProject(ctx, state.ID.ValueString()); err != nil {
		if skycloak.IsNotFound(err) {
			return
		}
		resp.Diagnostics.AddError("Unable to delete project", err.Error())
	}
}

func (r *projectResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if req.ID == "" {
		resp.Diagnostics.AddError("Invalid import ID", "expected the project ID")
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), req.ID)...)
	// An imported project is protected, as a created one is.
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("deletion_protection"), true)...)
}
