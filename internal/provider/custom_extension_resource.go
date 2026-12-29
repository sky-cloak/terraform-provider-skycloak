package provider

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/sky-cloak/terraform-provider-skycloak/internal/skycloak"
)

var (
	_ resource.Resource                = (*customExtensionResource)(nil)
	_ resource.ResourceWithConfigure   = (*customExtensionResource)(nil)
	_ resource.ResourceWithImportState = (*customExtensionResource)(nil)
	_ resource.ResourceWithModifyPlan  = (*customExtensionResource)(nil)
)

// extensionScanTimeout bounds the wait for a malware scan when wait_for is "scan".
// Tests may shorten it.
var extensionScanTimeout = 15 * time.Minute

// Values of the wait_for attribute.
const (
	extensionWaitNone = "none"
	extensionWaitScan = "scan"
)

// extensionVersionAttrTypes is the shape of one available_versions entry.
var extensionVersionAttrTypes = map[string]attr.Type{
	"version":    types.StringType,
	"created_at": types.StringType,
}

type customExtensionResource struct {
	client *skycloak.Client
}

// NewCustomExtensionResource returns the skycloak_custom_extension resource.
func NewCustomExtensionResource() resource.Resource { return &customExtensionResource{} }

type paramOptionModel struct {
	Label types.String `tfsdk:"label"`
	Value types.String `tfsdk:"value"`
}

type paramModel struct {
	Key          types.String       `tfsdk:"key"`
	Label        types.String       `tfsdk:"label"`
	Type         types.String       `tfsdk:"type"`
	Required     types.Bool         `tfsdk:"required"`
	DefaultValue types.String       `tfsdk:"default_value"`
	IsSensitive  types.Bool         `tfsdk:"is_sensitive"`
	Options      []paramOptionModel `tfsdk:"options"`
}

type customExtensionModel struct {
	ID              types.String `tfsdk:"id"`
	Jar             types.String `tfsdk:"jar"`
	ContentSHA256   types.String `tfsdk:"content_sha256"`
	Name            types.String `tfsdk:"name"`
	KeycloakVersion types.String `tfsdk:"keycloak_version"`
	Version         types.String `tfsdk:"version"`
	Description     types.String `tfsdk:"description"`
	IconURL         types.String `tfsdk:"icon_url"`
	RepositoryURL   types.String `tfsdk:"repository_url"`
	ParameterType   types.String `tfsdk:"parameter_type"`
	Parameters      []paramModel `tfsdk:"parameters"`
	Source          types.String `tfsdk:"source"`
	ScanStatus      types.String `tfsdk:"scan_status"`
	ScanMessage     types.String `tfsdk:"scan_message"`
	WaitFor         types.String `tfsdk:"wait_for"`
	LatestVersion   types.String `tfsdk:"latest_available_version"`
	Versions        types.List   `tfsdk:"available_versions"`
	CreatedAt       types.String `tfsdk:"created_at"`
	UpdatedAt       types.String `tfsdk:"updated_at"`
}

func (r *customExtensionResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_custom_extension"
}

func (r *customExtensionResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Uploads a custom Keycloak extension JAR to the workspace catalog. Changing the JAR contents or `version` publishes a new version; other metadata updates in place. Install it on a cluster with `skycloak_cluster_extension`.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Extension ID.",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"jar": schema.StringAttribute{Required: true, MarkdownDescription: "Path to the extension JAR file."},
			"content_sha256": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "SHA-256 of the uploaded JAR. Recomputed each plan; a change publishes a new version.",
			},
			"name":             schema.StringAttribute{Required: true, MarkdownDescription: "Extension name."},
			"keycloak_version": schema.StringAttribute{Required: true, MarkdownDescription: "Keycloak major version this JAR targets (e.g. `26`)."},
			"version":          schema.StringAttribute{Required: true, MarkdownDescription: "Semantic version (e.g. `1.0.0`). Bump it together with the JAR to publish a new version."},
			"description":      schema.StringAttribute{Optional: true, MarkdownDescription: "Extension description.", Validators: []validator.String{stringvalidator.LengthAtLeast(1)}},
			"icon_url":         schema.StringAttribute{Optional: true, MarkdownDescription: "Icon URL.", Validators: []validator.String{stringvalidator.LengthAtLeast(1)}},
			"repository_url":   schema.StringAttribute{Optional: true, MarkdownDescription: "Source repository URL.", Validators: []validator.String{stringvalidator.LengthAtLeast(1)}},
			"parameter_type":   schema.StringAttribute{Optional: true, MarkdownDescription: "How parameters are supplied to the extension."},
			"parameters": schema.ListNestedAttribute{
				Optional:            true,
				MarkdownDescription: "Configuration parameter schema exposed when installing the extension.",
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"key":           schema.StringAttribute{Required: true, MarkdownDescription: "Unique parameter identifier."},
						"label":         schema.StringAttribute{Required: true, MarkdownDescription: "Human-readable label."},
						"type":          schema.StringAttribute{Required: true, MarkdownDescription: "Field type: `text`, `password`, `number`, `checkbox`, or `dropdown`."},
						"required":      schema.BoolAttribute{Optional: true, MarkdownDescription: "Whether the parameter must be supplied."},
						"default_value": schema.StringAttribute{Optional: true, MarkdownDescription: "Default value."},
						"is_sensitive":  schema.BoolAttribute{Optional: true, MarkdownDescription: "Whether the value is write-only/secret."},
						"options": schema.ListNestedAttribute{
							Optional:            true,
							MarkdownDescription: "Choices for a `dropdown` parameter.",
							NestedObject: schema.NestedAttributeObject{
								Attributes: map[string]schema.Attribute{
									"label": schema.StringAttribute{Required: true, MarkdownDescription: "Option label."},
									"value": schema.StringAttribute{Required: true, MarkdownDescription: "Option value."},
								},
							},
						},
					},
				},
			},
			"wait_for": schema.StringAttribute{
				Optional:            true,
				Computed:            true,
				Default:             stringdefault.StaticString(extensionWaitNone),
				MarkdownDescription: "What to wait for after the JAR is uploaded or a new version is published: `none` (default) returns as soon as the API accepts the upload, `scan` waits until the malware scan is `ready`. A scan that ends `rejected` or `failed` fails the apply with the scan message, and the extension stays in state. The wait gives up after 15 minutes; a read that fails on the network or with a 429 or 5xx is retried within that time. If another publish replaces the JAR before its scan ends, the apply fails, because the scan status from then on belongs to the other JAR; after an update the next plan shows the publish again, and it needs a new `version` because the API accepts each version once. Changing only `wait_for` or the `jar` path (same contents) sends nothing to the API. If the scan fails during create, the extension stays in state but is marked for replacement on the next plan. If it fails during an update, the rejected version stays active and a new `version` is needed to try again. Install the extension on a cluster only once the scan is `ready`.",
				Validators:          []validator.String{stringvalidator.OneOf(extensionWaitNone, extensionWaitScan)},
			},
			"source": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Extension source (always `custom` for this resource).",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"scan_status":  schema.StringAttribute{Computed: true, MarkdownDescription: "Malware scan result: `scanning`, `ready`, `rejected` or `failed`."},
			"scan_message": schema.StringAttribute{Computed: true, MarkdownDescription: "Explanation of a `rejected` or `failed` scan. Null when the scan has not ended in either."},
			"latest_available_version": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The active version of the extension in the catalog, as the API reports it. Read it to follow what is published, for example when choosing the version to install.",
			},
			"available_versions": schema.ListNestedAttribute{
				Computed:            true,
				MarkdownDescription: "Versions published for this extension, newest first. The first entry is the active version.",
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"version":    schema.StringAttribute{Computed: true, MarkdownDescription: "Version."},
						"created_at": schema.StringAttribute{Computed: true, MarkdownDescription: "When a later publish replaced this version (RFC 3339), as the API records it. Null for the active version."},
					},
				},
			},
			"created_at": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Creation timestamp (RFC 3339).",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"updated_at": schema.StringAttribute{Computed: true, MarkdownDescription: "Last update timestamp (RFC 3339)."},
		},
	}
}

func (r *customExtensionResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	client, ok := req.ProviderData.(*skycloak.Client)
	if !ok {
		resp.Diagnostics.AddError("Unexpected provider data", fmt.Sprintf("expected *skycloak.Client, got %T", req.ProviderData))
		return
	}
	r.client = client
}

func (r *customExtensionResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() {
		return
	}
	var plan customExtensionModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() || plan.Jar.IsUnknown() || plan.Jar.IsNull() {
		return
	}
	hash, err := fileSHA256(plan.Jar.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Unable to read extension JAR", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("content_sha256"), hash)...)

	// New bytes at an unchanged path and version leave config and state
	// identical, so the framework does not mark the API-owned attributes
	// unknown. Mark them here, or the values Update reads back would contradict
	// the plan. Unchanged bytes and version are left alone, otherwise every plan
	// would show a diff. A create has no state and its computed attributes are
	// already unknown.
	if req.State.Raw.IsNull() {
		return
	}
	var state customExtensionModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if state.ContentSHA256.ValueString() == hash && state.Version.Equal(plan.Version) {
		return
	}
	for _, name := range []string{"scan_status", "scan_message", "updated_at", "latest_available_version"} {
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root(name), types.StringUnknown())...)
	}
	resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("available_versions"), types.ListUnknown(types.ObjectType{AttrTypes: extensionVersionAttrTypes}))...)
}

// uploadRequest builds the facade request from the plan (excluding the JAR bytes).
func (m *customExtensionModel) uploadRequest() skycloak.UploadExtensionRequest {
	return skycloak.UploadExtensionRequest{
		Name:            m.Name.ValueString(),
		KeycloakVersion: m.KeycloakVersion.ValueString(),
		Description:     m.Description.ValueString(),
		IconURL:         m.IconURL.ValueString(),
		RepositoryURL:   m.RepositoryURL.ValueString(),
		Version:         m.Version.ValueString(),
		ParameterType:   m.ParameterType.ValueString(),
		Parameters:      toFacadeParams(m.Parameters),
	}
}

func toFacadeParams(in []paramModel) []skycloak.ExtensionParameterDef {
	out := make([]skycloak.ExtensionParameterDef, 0, len(in))
	for _, p := range in {
		def := skycloak.ExtensionParameterDef{
			Key: p.Key.ValueString(), Label: p.Label.ValueString(), Type: p.Type.ValueString(),
			Required: p.Required.ValueBool(), DefaultValue: p.DefaultValue.ValueString(), IsSensitive: p.IsSensitive.ValueBool(),
		}
		for _, o := range p.Options {
			def.Options = append(def.Options, skycloak.ExtensionParameterOption{Label: o.Label.ValueString(), Value: o.Value.ValueString()})
		}
		out = append(out, def)
	}
	return out
}

func (r *customExtensionResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan customExtensionModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	jar, err := readFile(plan.Jar.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Unable to read extension JAR", err.Error())
		return
	}
	body := plan.uploadRequest()
	body.JarFileName = filepath.Base(plan.Jar.ValueString())
	body.Jar = jar
	ext, err := r.client.UploadExtension(ctx, body)
	if err != nil {
		resp.Diagnostics.AddError("Unable to upload extension", err.Error())
		return
	}
	r.finishWrite(ctx, ext, ext, &plan, nil, &resp.Diagnostics, &resp.State)
}

// finishWrite stores the extension a write returned. written is what the API
// returned for a new JAR (nil when none was uploaded); when wait_for is "scan"
// the scan of that JAR is waited for first. A scan that fails or does not
// finish still saves what the API holds before the error is reported, so the
// extension stays tracked and nothing is leaked. When another publish replaced
// the JAR during an update, prior's version and content hash are kept, so the
// next plan shows the publish again instead of reporting no change.
func (r *customExtensionResource) finishWrite(ctx context.Context, ext, written *skycloak.ExtensionInfo, plan, prior *customExtensionModel, diags *diag.Diagnostics, state *tfsdk.State) {
	if written != nil && plan.WaitFor.ValueString() == extensionWaitScan {
		waitCtx, cancel := context.WithTimeout(ctx, extensionScanTimeout)
		defer cancel()
		waited, err := r.client.WaitForExtensionScan(waitCtx, written)
		if waited != nil {
			ext = waited
		}
		if err != nil {
			diags.Append(applyExtensionToModel(ext, plan)...)
			if prior != nil && errors.Is(err, skycloak.ErrExtensionSuperseded) {
				plan.Version, plan.ContentSHA256 = prior.Version, prior.ContentSHA256
			}
			diags.Append(state.Set(ctx, plan)...)
			diags.AddError("Extension scan not ready", err.Error())
			return
		}
	}
	diags.Append(applyExtensionToModel(ext, plan)...)
	diags.Append(state.Set(ctx, plan)...)
}

func (r *customExtensionResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state customExtensionModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	ext, err := r.client.GetExtension(ctx, state.ID.ValueString())
	if err != nil {
		if skycloak.IsNotFound(err) {
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.AddError("Unable to read extension", err.Error())
		return
	}
	// State written before wait_for existed, and an import, hold no value.
	if state.WaitFor.IsNull() || state.WaitFor.IsUnknown() {
		state.WaitFor = types.StringValue(extensionWaitNone)
	}
	resp.Diagnostics.Append(applyExtensionToModel(ext, &state)...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *customExtensionResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state customExtensionModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// A changed JAR or version publishes a new version.
	published := plan.ContentSHA256.ValueString() != state.ContentSHA256.ValueString() || plan.Version.ValueString() != state.Version.ValueString()

	// wait_for and the JAR path live only in Terraform, and the request does not
	// tell an omitted value from false, "" or an empty list. When the request is
	// unchanged there is nothing to send: store the planned values and keep what
	// the API reported last.
	if !published && reflect.DeepEqual(plan.uploadRequest(), state.uploadRequest()) {
		plan.ID, plan.Source, plan.CreatedAt, plan.UpdatedAt = state.ID, state.Source, state.CreatedAt, state.UpdatedAt
		plan.ScanStatus, plan.ScanMessage = state.ScanStatus, state.ScanMessage
		plan.LatestVersion, plan.Versions = state.LatestVersion, state.Versions
		resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
		return
	}

	var written *skycloak.ExtensionInfo
	if published {
		jar, err := readFile(plan.Jar.ValueString())
		if err != nil {
			resp.Diagnostics.AddError("Unable to read extension JAR", err.Error())
			return
		}
		written, err = r.client.PublishExtensionVersion(ctx, plan.ID.ValueString(), plan.Version.ValueString(), filepath.Base(plan.Jar.ValueString()), jar)
		if err != nil {
			resp.Diagnostics.AddError("Unable to publish extension version", err.Error())
			return
		}
	}

	ext, err := r.client.UpdateExtensionMetadata(ctx, plan.ID.ValueString(), plan.uploadRequest())
	if err != nil {
		resp.Diagnostics.AddError("Unable to update extension", err.Error())
		// The publish already happened and the API accepts each version once,
		// so record it or the next apply would publish it again. That apply
		// publishes nothing and so would not wait: wait for the scan now.
		if published {
			recorded := state
			recorded.Version, recorded.ContentSHA256, recorded.WaitFor = plan.Version, plan.ContentSHA256, plan.WaitFor
			r.finishWrite(ctx, written, written, &recorded, &state, &resp.Diagnostics, &resp.State)
		}
		return
	}
	r.finishWrite(ctx, ext, written, &plan, &state, &resp.Diagnostics, &resp.State)
}

func (r *customExtensionResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state customExtensionModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.client.DeleteExtension(ctx, state.ID.ValueString()); err != nil && !skycloak.IsNotFound(err) {
		resp.Diagnostics.AddError("Unable to delete extension", err.Error())
	}
}

func (r *customExtensionResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}

// applyExtensionToModel copies returned metadata into the model. The JAR path,
// content hash, version, keycloak_version, and parameters are managed from
// config and left untouched.
func applyExtensionToModel(e *skycloak.ExtensionInfo, m *customExtensionModel) diag.Diagnostics {
	versions := make([]attr.Value, 0, len(e.PreviousVersions)+1)
	versions = append(versions, extensionVersionValue(e.Version, ""))
	for _, v := range slices.Backward(e.PreviousVersions) {
		versions = append(versions, extensionVersionValue(v.Version, v.CreatedAt))
	}
	list, diags := types.ListValue(types.ObjectType{AttrTypes: extensionVersionAttrTypes}, versions)
	m.Versions = list
	m.LatestVersion = types.StringValue(e.Version)
	m.ScanMessage = optionalString(e.ScanMessage)
	m.ID = types.StringValue(e.ID)
	m.Name = types.StringValue(e.Name)
	m.Description = optionalString(e.Description)
	m.IconURL = optionalString(e.IconURL)
	m.RepositoryURL = optionalString(e.RepositoryURL)
	m.ParameterType = optionalString(e.ParameterType)
	m.Source = types.StringValue(e.Source)
	m.ScanStatus = optionalString(e.ScanStatus)
	m.CreatedAt = types.StringValue(e.CreatedAt)
	m.UpdatedAt = types.StringValue(e.UpdatedAt)
	return diags
}

func extensionVersionValue(version, createdAt string) attr.Value {
	return types.ObjectValueMust(extensionVersionAttrTypes, map[string]attr.Value{
		"version":    types.StringValue(version),
		"created_at": optionalString(createdAt),
	})
}
