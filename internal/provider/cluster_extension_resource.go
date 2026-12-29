package provider

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/mapvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/mapplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/sky-cloak/terraform-provider-skycloak/internal/skycloak"
)

var (
	_ resource.Resource                = (*clusterExtensionResource)(nil)
	_ resource.ResourceWithConfigure   = (*clusterExtensionResource)(nil)
	_ resource.ResourceWithImportState = (*clusterExtensionResource)(nil)
	_ resource.ResourceWithModifyPlan  = (*clusterExtensionResource)(nil)
)

// clusterExtensionTimeout bounds the waits for an install, an upgrade or an
// uninstall to finish. It is a variable so tests can shorten it.
var clusterExtensionTimeout = 30 * time.Minute

const (
	clusterExtensionWaitNone   = "none"
	clusterExtensionWaitActive = "active"
)

type clusterExtensionResource struct {
	client *skycloak.Client
}

// NewClusterExtensionResource returns the skycloak_cluster_extension resource.
func NewClusterExtensionResource() resource.Resource { return &clusterExtensionResource{} }

type clusterExtensionModel struct {
	ID          types.String `tfsdk:"id"`
	ClusterID   types.String `tfsdk:"cluster_id"`
	ExtensionID types.String `tfsdk:"extension_id"`
	Parameters  types.Map    `tfsdk:"parameters"`
	// ParametersWO is always null in the plan and state; the values are read
	// from the configuration on create.
	ParametersWO        types.Map    `tfsdk:"parameters_wo"`
	ParametersWOVersion types.Int64  `tfsdk:"parameters_wo_version"`
	Version             types.String `tfsdk:"version"`
	WaitFor             types.String `tfsdk:"wait_for"`
	ExtensionName       types.String `tfsdk:"extension_name"`
	Source              types.String `tfsdk:"source"`
	InstalledVersion    types.String `tfsdk:"installed_version"`
	AvailableVersion    types.String `tfsdk:"available_version"`
	Status              types.String `tfsdk:"status"`
	UpgradeAvailable    types.Bool   `tfsdk:"upgrade_available"`
	InstalledAt         types.String `tfsdk:"installed_at"`
}

func (r *clusterExtensionResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_cluster_extension"
}

func (r *clusterExtensionResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	requiresReplace := []planmodifier.String{stringplanmodifier.RequiresReplace()}
	useState := []planmodifier.String{stringplanmodifier.UseStateForUnknown()}
	resp.Schema = schema.Schema{
		MarkdownDescription: "Installs a platform or custom extension on a cluster. Installation is asynchronous; the `status` reflects provisioning progress, and `wait_for` makes the apply wait for it. Changing `extension_id`, `parameters` or `parameters_wo_version` reinstalls the extension: it is uninstalled and installed again. Whatever `wait_for` is, an install that is still `removing` is waited for (up to 30 minutes) before the new one starts. Changing `version` upgrades it in place. " +
			"A create that fails, or installs a version other than `version`, leaves the extension in state marked as tainted, so the next apply uninstalls and reinstalls it. " +
			"A failed upgrade does not taint it: the previous `version` stays in state, with the status the API reported, and the next plan retries the upgrade.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Composite ID `cluster_id/extension_id`.",
				PlanModifiers:       useState,
			},
			"cluster_id":   schema.StringAttribute{Required: true, MarkdownDescription: "Cluster ID. Immutable.", PlanModifiers: requiresReplace},
			"extension_id": schema.StringAttribute{Required: true, MarkdownDescription: "Catalog extension ID (see the `skycloak_extensions` data source). Immutable.", PlanModifiers: requiresReplace},
			"parameters": schema.MapAttribute{
				Optional:            true,
				ElementType:         types.StringType,
				Sensitive:           true,
				DeprecationMessage:  "The values are stored in the Terraform state. Use parameters_wo and parameters_wo_version instead. parameters will be removed in 2.0.0.",
				MarkdownDescription: "Parameter values keyed by parameter `key`. **Deprecated:** the values are stored in the Terraform state; use `parameters_wo` and `parameters_wo_version` instead. `parameters` will be removed in 2.0.0. They are never read back from the API. Changing this reinstalls the extension, so moving to `parameters_wo` uninstalls and reinstalls it once. Conflicts with `parameters_wo`.",
				PlanModifiers:       []planmodifier.Map{mapplanmodifier.RequiresReplace()},
				Validators:          []validator.Map{mapvalidator.ConflictsWith(path.MatchRoot("parameters_wo"))},
			},
			"parameters_wo": schema.MapAttribute{
				Optional:            true,
				WriteOnly:           true,
				Sensitive:           true,
				ElementType:         types.StringType,
				MarkdownDescription: "Parameter values keyed by parameter `key`, sent with the install and never stored in the Terraform state or plan. Requires Terraform 1.11 or later. Terraform cannot see a change to write-only values, so set `parameters_wo_version` with it and change that to reinstall the extension with new values. Conflicts with `parameters`.",
				Validators:          []validator.Map{mapvalidator.AlsoRequires(path.MatchRoot("parameters_wo_version"))},
			},
			"parameters_wo_version": schema.Int64Attribute{
				Optional:            true,
				MarkdownDescription: "A number you change, for example by one, to reinstall the extension with the current `parameters_wo` values. It is stored in state; the values are not. Moving from `parameters` to `parameters_wo`, or setting this after an import, uninstalls and reinstalls the extension once. Requires `parameters_wo`.",
				PlanModifiers:       []planmodifier.Int64{int64planmodifier.RequiresReplace()},
				Validators:          []validator.Int64{int64validator.AlsoRequires(path.MatchRoot("parameters_wo"))},
			},
			"version": schema.StringAttribute{
				Optional: true,
				MarkdownDescription: "The version the extension should run. Changing it upgrades the installed extension in place; removing it never changes the installed version. " +
					"The Skycloak API installs and upgrades an extension only to its latest available version (`available_version`), so any other version is refused at plan time. " +
					"Every change of `version` is checked against a fresh read of the install, and the new `version` is saved only once the API confirms it. An upgrade is refused at apply when the extension is not `active`, is pinned by Skycloak support, when the cluster is not `available` (for example while it restarts after another extension change), or when `version` is no longer the latest available version because a newer one was published after the plan, and the previous `version` stays in state. An operation already in progress, for example an upgrade a previous apply started and gave up waiting for, is waited for only with `wait_for = \"active\"` and when the API reports `version` as its `available_version`, the version an upgrade lands on; otherwise it is refused. The API reports no target for an operation in progress, so `version` is saved only once the wait sees it installed. An install that is `failed`, even on `version`, is not upgraded and its `version` is not saved. An upgrade the API refuses with a conflict succeeds only if the extension is already `active` on `version`, and an upgrade the API accepts towards another version fails the apply. " +
					"A custom extension's `available_version` becomes the version you publish last. The plan checks a known `version` against what is already published, so a literal value, or `skycloak_custom_extension.version`, naming a version that the same apply would publish fails at plan: publish first, and change `version` in a later apply. For platform extensions, `installed_version` and `available_version` can be `unknown`, so `version` is meant for custom extensions. " +
					"Changed `parameters` or `parameters_wo_version` reinstall the extension, and the reinstall is refused at plan time when `version` is not the latest available version. When `parameters` are not known until apply, the version is checked only after the install. A changed `cluster_id` or `extension_id` is a different install, so it is checked only after the install, as on create. " +
					"On create with `wait_for = \"active\"`, the apply fails if the installed version is not this one. With `wait_for = \"none\"` the installed version is not known yet, so the apply fails only if the API reports a different `available_version`. " +
					"A create that fails this check leaves the extension in state marked as tainted, so the next apply reinstalls it. It is not read back from the API, so it is empty after an import.",
			},
			"wait_for": schema.StringAttribute{
				Optional: true,
				Computed: true,
				Default:  stringdefault.StaticString(clusterExtensionWaitNone),
				MarkdownDescription: "What the apply waits for. With `none` (the default), the apply ends as soon as Skycloak accepts the install, upgrade or removal, so `status` can still be `installing`. " +
					"With `active`, the apply waits until the extension is `active`, and after a change of `version` until Skycloak reports it as installed and the cluster is `available` again. On destroy, it waits until the extension is removed. An install or a removal does not wait for the cluster to be `available` again, so the cluster can still be restarting when the apply ends. " +
					"The wait ends with an error when the status is `failed`, when an upgrade ends on a version other than the previous or the requested one, when the cluster is `failed`, `stopped` or `deleting` after a change of `version`, or after 30 minutes. Reads that fail on the network or with a 429 or a 5xx are retried until then. If a create fails, the extension stays in state marked as tainted, and the next apply reinstalls it. If an upgrade fails, the previous `version` stays in state, and the next plan tries the upgrade again. With `none`, the only status check is the read right after the upgrade is accepted: an upgrade already `failed` then keeps the previous `version`, but a failure after the apply is not retried, because the new `version` is already saved; use `active` to catch it. Changing only `wait_for` does not change anything on the cluster.",
				Validators: []validator.String{stringvalidator.OneOf(clusterExtensionWaitNone, clusterExtensionWaitActive)},
			},
			"extension_name":    schema.StringAttribute{Computed: true, MarkdownDescription: "Extension display name."},
			"source":            schema.StringAttribute{Computed: true, MarkdownDescription: "Extension source (`platform`, `custom`).", PlanModifiers: useState},
			"installed_version": schema.StringAttribute{Computed: true, MarkdownDescription: "Version currently running on the cluster."},
			"available_version": schema.StringAttribute{Computed: true, MarkdownDescription: "Latest available version, the one an upgrade installs."},
			"status":            schema.StringAttribute{Computed: true, MarkdownDescription: "Installation status (`installing`, `active`, `failed`, `removing`)."},
			"upgrade_available": schema.BoolAttribute{Computed: true, MarkdownDescription: "Whether an upgrade would install a different version. Always `false` unless the status is `active`."},
			"installed_at":      schema.StringAttribute{Computed: true, MarkdownDescription: "Install timestamp (RFC 3339)."},
		},
	}
}

func (r *clusterExtensionResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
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

func (r *clusterExtensionResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan clusterExtensionModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	// Write-only values exist only in the configuration.
	var paramsWO types.Map
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("parameters_wo"), &paramsWO)...)
	source := plan.Parameters
	if !paramsWO.IsNull() {
		source = paramsWO
	}
	params := stringMapToMap(ctx, source, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	clusterID, extensionID := plan.ClusterID.ValueString(), plan.ExtensionID.ValueString()
	// A reinstall runs Delete with the old wait_for, which may not have waited
	// for the removal. Installing while it is still removing would race it.
	existing, err := r.client.GetClusterExtension(ctx, clusterID, extensionID)
	switch {
	case skycloak.IsNotFound(err):
	case err != nil:
		resp.Diagnostics.AddError("Unable to read cluster extension", "Before installing, the provider checks whether an earlier removal is still running: "+err.Error())
		return
	case existing.Status == skycloak.ClusterExtensionRemoving:
		waitCtx, cancel := context.WithTimeout(ctx, clusterExtensionTimeout)
		err := r.client.WaitForClusterExtensionGone(waitCtx, clusterID, extensionID)
		cancel()
		if err != nil {
			resp.Diagnostics.AddError("Extension is still being removed", err.Error())
			return
		}
	}
	ext, err := r.client.InstallExtension(ctx, clusterID, extensionID, params)
	if err != nil {
		resp.Diagnostics.AddError("Unable to install extension", err.Error())
		return
	}

	// The install exists from here on, so every outcome below is saved to
	// state before an error is raised: a failed install must not be leaked.
	var waitErr error
	if plan.WaitFor.ValueString() == clusterExtensionWaitActive {
		waitCtx, cancel := context.WithTimeout(ctx, clusterExtensionTimeout)
		defer cancel()
		// No version is passed: an install lands on the latest version, so
		// waiting for a different one would only run into the timeout. The
		// version is checked once the install is active.
		waited, err := r.client.WaitForClusterExtension(waitCtx, clusterID, extensionID, "", "")
		if waited != nil {
			ext = waited
		}
		waitErr = err
	}
	applyClusterExtensionToModel(ext, &plan)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
	if waitErr != nil {
		resp.Diagnostics.AddError("Extension did not become active",
			waitErr.Error()+". The extension is saved in state and marked as tainted, so the next apply uninstalls and reinstalls it.")
		return
	}
	if plan.Version.IsNull() || plan.Version.IsUnknown() {
		return
	}
	// With a wait the install is active and reports the version it runs. Without
	// one the installed version is not specified yet, so only the version the
	// install lands on is compared.
	want := plan.Version.ValueString()
	got := ext.AvailableVersion
	if plan.WaitFor.ValueString() == clusterExtensionWaitActive {
		got = ext.InstalledVersion
	}
	if got != "" && got != want {
		resp.Diagnostics.AddAttributeError(path.Root("version"), "Installed version does not match",
			fmt.Sprintf("Skycloak installs version %q, not the configured version %q. The Skycloak API installs the latest available version. Set version to %q, or publish version %q first. The extension is saved in state and marked as tainted, so the next apply uninstalls and reinstalls it.",
				got, want, got, want))
	}
}

func (r *clusterExtensionResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state clusterExtensionModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	ext, err := r.client.GetClusterExtension(ctx, state.ClusterID.ValueString(), state.ExtensionID.ValueString())
	if err != nil {
		if skycloak.IsNotFound(err) {
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.AddError("Unable to read cluster extension", err.Error())
		return
	}
	applyClusterExtensionToModel(ext, &state)
	// State from a release without wait_for, and imports, have no value.
	if state.WaitFor.IsNull() {
		state.WaitFor = types.StringValue(clusterExtensionWaitNone)
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// ModifyPlan refuses a version change the API cannot make. The API upgrades an
// installed extension to its latest available version and to nothing else, so
// the check reads the install: a different version is refused here instead of
// failing, or silently installing another version, at apply.
func (r *clusterExtensionResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() || req.State.Raw.IsNull() || r.client == nil {
		return
	}
	var plan, state clusterExtensionModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if plan.Version.IsNull() || plan.Version.IsUnknown() || plan.ClusterID.IsUnknown() || plan.ExtensionID.IsUnknown() {
		return
	}
	// A new cluster or extension is a different install: the one in state says
	// nothing about it, so the create-time check handles it.
	if !plan.ClusterID.Equal(state.ClusterID) || !plan.ExtensionID.Equal(state.ExtensionID) {
		return
	}
	// Changed parameters reinstall the extension, which lands on the latest
	// available version whatever version is set, so the check always applies.
	// Parameters that are not all known yet may end up unchanged, so only known
	// ones are compared; the version is then checked after the install.
	// A changed parameters_wo_version reinstalls too.
	reinstall := (parametersKnown(plan.Parameters) && parametersKnown(state.Parameters) && !plan.Parameters.Equal(state.Parameters)) ||
		(!plan.ParametersWOVersion.IsUnknown() && !plan.ParametersWOVersion.Equal(state.ParametersWOVersion))
	want := plan.Version.ValueString()
	if !reinstall && plan.Version.Equal(state.Version) {
		return
	}
	// A changed version is checked against a fresh read, not installed_version
	// in state, which may be stale.
	ext, err := r.client.GetClusterExtension(ctx, state.ClusterID.ValueString(), state.ExtensionID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Unable to read cluster extension", err.Error())
		return
	}
	if !reinstall && alreadyOn(ext, want) {
		return // there is nothing to upgrade
	}
	if ext.AvailableVersion == "" {
		resp.Diagnostics.AddAttributeError(path.Root("version"), "Version cannot be upgraded to",
			fmt.Sprintf("The Skycloak API reports no available version for this extension, so it cannot be upgraded to %q.", want))
		return
	}
	if ext.AvailableVersion != want {
		summary, detail := versionNotLatest(want, ext.AvailableVersion)
		resp.Diagnostics.AddAttributeError(path.Root("version"), summary, detail)
		return
	}
	resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("installed_version"), types.StringUnknown())...)
	resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("available_version"), types.StringUnknown())...)
	resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("upgrade_available"), types.BoolUnknown())...)
	resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("status"), types.StringUnknown())...)
	resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("installed_at"), types.StringUnknown())...)
}

// alreadyOn reports whether the install is active on version, so a version
// change needs no upgrade. A failed install does not count, even on that
// version: recording it would hide the failure and stop the next plan from
// retrying.
func alreadyOn(ext *skycloak.ClusterExtension, version string) bool {
	return ext.InstalledVersion == version && ext.Status == skycloak.ClusterExtensionActive
}

// parametersKnown reports whether the map and every value in it is known.
func parametersKnown(m types.Map) bool {
	if m.IsUnknown() {
		return false
	}
	for _, v := range m.Elements() {
		if v.IsUnknown() {
			return false
		}
	}
	return true
}

// versionNotLatest is the refusal for a version that is not the latest the API
// installs and upgrades to.
func versionNotLatest(want, latest string) (summary, detail string) {
	return "Version cannot be upgraded to",
		fmt.Sprintf("The Skycloak API installs and upgrades an extension only to its latest available version, %s. Set version to %s, or publish version %s first.", latest, latest, want)
}

// Update upgrades the installed extension when version changed, and otherwise
// re-reads it: every other attribute is either computed or RequiresReplace.
//
// The upgrade is decided from a fresh read, not from state: the API upgrades to
// the latest published version whatever was planned, so an install that is
// already there is left alone, an upgrade that is still running (an earlier
// apply gave up waiting for it) is waited for instead of started again, and a
// version published after the plan is refused before it is installed.
func (r *clusterExtensionResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state clusterExtensionModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	clusterID, extensionID := plan.ClusterID.ValueString(), plan.ExtensionID.ValueString()
	wantVersion := ""
	if !plan.Version.IsNull() && !plan.Version.IsUnknown() {
		wantVersion = plan.Version.ValueString()
	}

	// waitVersion is the version the wait asks for. It is set only when this
	// apply upgrades, or waits for an upgrade, to wantVersion; otherwise the
	// wait is for the install as it is.
	//
	// Any change of the configured version is checked against a fresh read:
	// installed_version in state may be stale, and the requested version is
	// saved only once the API confirms it. The API reports no target for an
	// operation in progress; it lands on the latest available version, so that
	// is what an operation in progress is compared with.
	waitVersion, fromVersion := "", ""
	versionChanged := wantVersion != "" && !plan.Version.Equal(state.Version)
	if versionChanged {
		// refuse keeps the previous version in state, so the next plan retries.
		refuse := func(current *skycloak.ClusterExtension, summary, detail string) {
			applyClusterExtensionToModel(current, &plan)
			plan.Version = state.Version
			resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
			resp.Diagnostics.AddError(summary, detail)
		}
		refuseStatus := func(current *skycloak.ClusterExtension) {
			detail := fmt.Sprintf("Version %q cannot be installed: the extension is %s at version %q. An upgrade needs an active extension that is not pinned by Skycloak support, and a newer published version. The previous version stays in state, so the next plan retries the upgrade.",
				wantVersion, current.Status, current.InstalledVersion)
			if current.Status == skycloak.ClusterExtensionFailed {
				detail += " A failed install is not upgraded: reinstall it, for example with terraform apply -replace."
			}
			refuse(current, "Extension cannot be upgraded", detail)
		}
		current, err := r.client.GetClusterExtension(ctx, clusterID, extensionID)
		if err != nil {
			resp.Diagnostics.AddError("Unable to read cluster extension", err.Error())
			return
		}
		switch {
		case alreadyOn(current, wantVersion):
			// Already there: nothing to upgrade.
		case current.Status == skycloak.ClusterExtensionInstalling:
			// An upgrade an earlier apply started is waited for, but only when
			// it lands on the requested version. available_version is only a
			// hint (the API reports no target, and the operation may be
			// unrelated), so the version is recorded only once the wait sees
			// it installed; without a wait it is refused.
			if current.AvailableVersion != wantVersion {
				refuse(current, "Extension cannot be upgraded",
					fmt.Sprintf("An operation is in progress on the extension (status %s, installed version %q) and lands on version %q, not the requested %q. The previous version stays in state, so the next plan retries the upgrade.",
						current.Status, current.InstalledVersion, current.AvailableVersion, wantVersion))
				return
			}
			if plan.WaitFor.ValueString() != clusterExtensionWaitActive {
				refuse(current, "Extension cannot be upgraded",
					fmt.Sprintf("An operation is in progress on the extension (status %s, installed version %q), and with wait_for = %q the provider cannot confirm it installs version %q. The previous version stays in state. Apply again once the operation has finished, or set wait_for = %q to wait for it.",
						current.Status, current.InstalledVersion, clusterExtensionWaitNone, wantVersion, clusterExtensionWaitActive))
				return
			}
			waitVersion, fromVersion = wantVersion, current.InstalledVersion
		case current.Status != skycloak.ClusterExtensionActive:
			refuseStatus(current)
			return
		case current.AvailableVersion == "":
			refuse(current, "Version cannot be upgraded to",
				fmt.Sprintf("The Skycloak API reports no available version for this extension, so it cannot be upgraded to %q. The previous version stays in state, so the next plan retries the upgrade.", wantVersion))
			return
		case current.AvailableVersion != wantVersion:
			summary, detail := versionNotLatest(wantVersion, current.AvailableVersion)
			refuse(current, summary, "The latest version changed after the plan. "+detail+" The previous version stays in state, so the next plan retries the upgrade.")
			return
		default:
			accepted, err := r.client.UpgradeClusterExtension(ctx, clusterID, extensionID)
			switch {
			case err == nil:
				// A version published between the read and the upgrade is what
				// the upgrade installs. It is not the requested one.
				if accepted.AvailableVersion != "" && accepted.AvailableVersion != wantVersion {
					refuse(accepted, "Extension upgraded to another version",
						fmt.Sprintf("Skycloak accepted the upgrade, but to version %q, not the requested %q: a newer version was published after the read. The previous version stays in state. Set version to %q to keep that upgrade.",
							accepted.AvailableVersion, wantVersion, accepted.AvailableVersion))
					return
				}
				waitVersion, fromVersion = wantVersion, current.InstalledVersion
			case skycloak.IsConflict(err):
				// The install stopped being upgradable after the read. It is
				// only a success when it already runs the requested version;
				// an install in progress does not show what the refused
				// upgrade would have done.
				again, getErr := r.client.GetClusterExtension(ctx, clusterID, extensionID)
				if getErr != nil {
					resp.Diagnostics.AddError("Unable to read cluster extension", getErr.Error())
					return
				}
				if again.Status != skycloak.ClusterExtensionActive || again.InstalledVersion != wantVersion {
					// An active install can also be refused because the
					// cluster is not available, which its own status does
					// not show.
					if again.Status == skycloak.ClusterExtensionActive {
						if cluster, err := r.client.GetCluster(ctx, clusterID); err == nil && cluster.Status != "available" {
							refuse(again, "Extension cannot be upgraded",
								fmt.Sprintf("Version %q cannot be installed while the cluster is %s. An upgrade needs an available cluster, and a cluster restarts after each extension change on it, for example an upgrade of another extension. Apply again once the cluster is available. The previous version stays in state, so the next plan retries the upgrade.",
									wantVersion, cluster.Status))
							return
						}
					}
					refuseStatus(again)
					return
				}
			default:
				resp.Diagnostics.AddError("Unable to upgrade extension", err.Error())
				return
			}
		}
	}

	var ext *skycloak.ClusterExtension
	var waitErr error
	if plan.WaitFor.ValueString() == clusterExtensionWaitActive {
		waitCtx, cancel := context.WithTimeout(ctx, clusterExtensionTimeout)
		defer cancel()
		ext, waitErr = r.client.WaitForClusterExtension(waitCtx, clusterID, extensionID, waitVersion, fromVersion)
		// The API reports a new version before the cluster has restarted with
		// it, so the version is saved only once the cluster is available.
		if waitErr == nil && versionChanged {
			if err := r.client.WaitForClusterAvailable(waitCtx, clusterID); err != nil {
				applyClusterExtensionToModel(ext, &plan)
				plan.Version = state.Version
				resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
				resp.Diagnostics.AddError("Cluster did not become available",
					fmt.Sprintf("The extension reports version %q, but the cluster did not finish restarting: %s. The previous version stays in state, so the next plan shows the change again, and applying it checks the cluster before saving the version.", wantVersion, err))
				return
			}
		}
	} else {
		var err error
		ext, err = r.client.GetClusterExtension(ctx, clusterID, extensionID)
		if err != nil {
			resp.Diagnostics.AddError("Unable to read cluster extension", err.Error())
			return
		}
		// Without a wait, the read after the upgrade is the only status check:
		// an upgrade that has already failed keeps the previous version, so
		// the next plan retries it.
		if waitVersion != "" && ext.Status == skycloak.ClusterExtensionFailed {
			waitErr = fmt.Errorf("extension %s on cluster %s failed after the upgrade was accepted (installed version %q)", extensionID, clusterID, ext.InstalledVersion)
		}
	}
	if ext == nil {
		resp.Diagnostics.AddError("Unable to read cluster extension", waitErr.Error())
		return
	}
	applyClusterExtensionToModel(ext, &plan)
	if waitErr != nil {
		detail := waitErr.Error() + "."
		if versionChanged {
			// Keep the previous version in state, so the next plan still shows
			// the change as pending instead of claiming it was made. This
			// includes an install already found on the requested version.
			plan.Version = state.Version
			if waitVersion != "" {
				detail += " The previous version stays in state, so the next plan retries the upgrade."
			} else {
				detail += " The previous version stays in state, so the next plan shows the change again."
			}
		}
		resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
		resp.Diagnostics.AddError("Extension did not become active", detail)
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *clusterExtensionResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state clusterExtensionModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	clusterID, extensionID := state.ClusterID.ValueString(), state.ExtensionID.ValueString()
	if err := r.client.UninstallExtension(ctx, clusterID, extensionID); err != nil {
		if !skycloak.IsNotFound(err) {
			resp.Diagnostics.AddError("Unable to uninstall extension", err.Error())
		}
		return
	}
	if state.WaitFor.ValueString() == clusterExtensionWaitActive {
		waitCtx, cancel := context.WithTimeout(ctx, clusterExtensionTimeout)
		defer cancel()
		if err := r.client.WaitForClusterExtensionGone(waitCtx, clusterID, extensionID); err != nil {
			resp.Diagnostics.AddError("Extension was not removed", err.Error())
		}
	}
}

func (r *clusterExtensionResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	parts := strings.Split(req.ID, "/")
	if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
		resp.Diagnostics.AddError("Invalid import ID", "expected import ID in the form cluster_id/extension_id")
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("cluster_id"), parts[0])...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("extension_id"), parts[1])...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), parts[0]+"/"+parts[1])...)
}

// applyClusterExtensionToModel copies API fields into the model. The write-only
// parameters map already in the model is left untouched, since sensitive values
// are never returned.
func applyClusterExtensionToModel(e *skycloak.ClusterExtension, m *clusterExtensionModel) {
	m.ID = types.StringValue(m.ClusterID.ValueString() + "/" + m.ExtensionID.ValueString())
	m.ExtensionName = types.StringValue(e.ExtensionName)
	m.Source = types.StringValue(e.Source)
	m.InstalledVersion = types.StringValue(e.InstalledVersion)
	m.AvailableVersion = optionalString(e.AvailableVersion)
	m.Status = types.StringValue(e.Status)
	m.UpgradeAvailable = types.BoolValue(e.UpgradeAvailable)
	m.InstalledAt = types.StringValue(e.InstalledAt)
}
