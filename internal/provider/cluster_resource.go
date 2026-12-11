package provider

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-validators/boolvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/sky-cloak/terraform-provider-skycloak/internal/skycloak"
)

// createTimeout bounds the wait for a new cluster to become available.
const createTimeout = 30 * time.Minute

// defaultUpgradeTimeout bounds the wait for an upgrade path with timing now
// when upgrade_timeout is not set.
const defaultUpgradeTimeout = time.Hour

// upgradePollInterval is how often a running upgrade path is read while apply
// waits for it. A variable so tests can shorten it.
var upgradePollInterval = 15 * time.Second

var (
	_ resource.Resource                = (*clusterResource)(nil)
	_ resource.ResourceWithConfigure   = (*clusterResource)(nil)
	_ resource.ResourceWithImportState = (*clusterResource)(nil)
)

type clusterResource struct {
	client *skycloak.Client
}

// NewClusterResource returns the skycloak_cluster resource.
func NewClusterResource() resource.Resource {
	return &clusterResource{}
}

type clusterModel struct {
	ID                 types.String `tfsdk:"id"`
	Name               types.String `tfsdk:"name"`
	Type               types.String `tfsdk:"type"`
	Size               types.String `tfsdk:"size"`
	Version            types.String `tfsdk:"version"`
	Location           types.String `tfsdk:"location"`
	Site               types.String `tfsdk:"site"`
	Status             types.String `tfsdk:"status"`
	URL                types.String `tfsdk:"url"`
	AutoUpgradeEnabled types.Bool   `tfsdk:"auto_upgrade_enabled"`
	TargetVersion      types.String `tfsdk:"target_version"`
	RunningVersion     types.String `tfsdk:"running_version"`
	UpgradeTiming      types.String `tfsdk:"upgrade_timing"`
	UpgradeForce       types.Bool   `tfsdk:"upgrade_force"`
	UpgradeTimeout     types.String `tfsdk:"upgrade_timeout"`
}

func (r *clusterResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_cluster"
}

func (r *clusterResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "A Skycloak managed Keycloak cluster.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Cluster ID (UUID).",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"name": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Human-readable cluster name.",
			},
			"type": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Cluster type (`keycloak` or `tidecloak`). Immutable — changing it replaces the cluster.",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"size": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Instance size (`small`, `medium`, `large`).",
			},
			"version": schema.StringAttribute{
				Optional: true,
				Computed: true,
				MarkdownDescription: "Keycloak version, e.g. `26.1`. A version lower than the one the cluster runs is refused at plan time, because a Keycloak version cannot be downgraded. This includes a cluster that automatic upgrades moved above the configured version: set the version to the current one or higher. " +
					"Set either `version` or `target_version`. When `target_version` is used, leave this out: it is then read back as the version the cluster runs.",
				Validators: []validator.String{
					stringvalidator.ExactlyOneOf(path.MatchRoot("target_version")),
				},
			},
			"target_version": schema.StringAttribute{
				Optional: true,
				MarkdownDescription: "Keycloak version the cluster should end on. When it differs from the version the cluster runs, the cluster is taken there one version at a time, running every version of the upgrade path in order, either right away or one step per maintenance window (see `upgrade_timing`). " +
					"Use it instead of `version`. A new cluster is created on this version. A version lower than the one the cluster runs is refused at plan time.",
			},
			"running_version": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Keycloak version the cluster runs now. With a `target_version` that is not reached yet, it differs from the target.",
			},
			"upgrade_timing": schema.StringAttribute{
				Optional: true,
				MarkdownDescription: "When each step of the path to `target_version` runs: `now` starts each step as soon as the previous one is complete, and apply waits until the cluster is on the target (see `upgrade_timeout`). " +
					"`maintenance_window` runs one step per maintenance window, and apply returns once the path is accepted. Defaults to `now`. It is used when `target_version` changes.",
				Validators: []validator.String{
					stringvalidator.OneOf(skycloak.UpgradeTimingNow, skycloak.UpgradeTimingMaintenanceWindow),
					stringvalidator.AlsoRequires(path.MatchRoot("target_version")),
				},
			},
			"upgrade_force": schema.BoolAttribute{
				Optional: true,
				MarkdownDescription: "Accept breaking changes and major version jumps on the path to `target_version`. Without it, a path that crosses either is refused and the blocking versions are listed. " +
					"It does not override an incompatible extension or an inactive version. Defaults to `false`. A forced path can cross breaking changes with no rollback once the database has migrated.",
				Validators: []validator.Bool{
					boolvalidator.AlsoRequires(path.MatchRoot("target_version")),
				},
			},
			"upgrade_timeout": schema.StringAttribute{
				Optional: true,
				MarkdownDescription: "How long apply waits for the cluster to reach `target_version` with `upgrade_timing` set to `now`, as a duration such as `90m` or `2h`. Defaults to `1h`. " +
					"When it runs out, apply fails naming the version the cluster reached; the path keeps running. It is not used with `maintenance_window`.",
				Validators: []validator.String{
					durationValidator{},
					stringvalidator.AlsoRequires(path.MatchRoot("target_version")),
				},
			},
			"location": schema.StringAttribute{
				Required: true,
				MarkdownDescription: "Region (`us` for US East, `us-west` for US West, `ca`, `eu`, `au`). Immutable: changing it replaces the cluster. " +
					"The one exception is a cluster the API reports as `us-west`: switching its configuration between `us` and `us-west` is applied in place, because both name the same cluster.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplaceIf(
					requiresReplaceUnlessUSWestRelabel,
					"Changing the location replaces the cluster, except relabelling a US West cluster between us and us-west.",
					"Changing the location replaces the cluster, except relabelling a US West cluster between `us` and `us-west`.",
				)},
			},
			"site": schema.StringAttribute{
				Optional: true,
				Computed: true,
				MarkdownDescription: "Site hosting the cluster, a code such as `us-east`. Leave it out to use the location's default site; the site the cluster landed on is then read back. " +
					"Only sites your workspace has been granted can be used. Immutable: changing it replaces the cluster.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
					stringplanmodifier.RequiresReplace(),
				},
			},
			"status": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Lifecycle status (`provisioning`, `available`, ...).",
			},
			"url": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Cluster base URL once available.",
			},
			"auto_upgrade_enabled": schema.BoolAttribute{
				Optional:            true,
				Computed:            true,
				Default:             booldefault.StaticBool(false),
				MarkdownDescription: "Enable automatic patch upgrades, applied inside the cluster's maintenance window. Defaults to `false`.",
			},
		},
	}
}

func (r *clusterResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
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

func (r *clusterResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan clusterModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// A new cluster starts on the target version: there is no path to walk.
	version := plan.Version.ValueString()
	if plan.TargetVersion.ValueString() != "" {
		version = plan.TargetVersion.ValueString()
	}
	autoUpgrade := plan.AutoUpgradeEnabled.ValueBool()
	created, err := r.client.CreateCluster(ctx, skycloak.CreateClusterRequest{
		Name:               plan.Name.ValueString(),
		Type:               plan.Type.ValueString(),
		Size:               plan.Size.ValueString(),
		Version:            version,
		Location:           plan.Location.ValueString(),
		Site:               plan.Site.ValueString(),
		AutoUpgradeEnabled: &autoUpgrade,
	})
	if err != nil {
		resp.Diagnostics.AddError("Unable to create cluster", err.Error())
		return
	}

	// Creation is async (202). Poll until available, bounded by createTimeout.
	waitCtx, cancel := context.WithTimeout(ctx, createTimeout)
	defer cancel()
	final, err := r.client.WaitForClusterReady(waitCtx, created.ID)
	if err != nil {
		resp.Diagnostics.AddError("Cluster did not become available", err.Error())
		// Persist the ID so the half-created cluster is tracked, not leaked.
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), created.ID)...)
		return
	}

	planned := plan.Location.ValueString()
	plannedSite := plan.Site.ValueString()
	applyClusterToModel(final, &plan)
	plan.Location = types.StringValue(reconcileClusterLocation(planned, final.Location, &resp.Diagnostics))
	resp.Diagnostics.Append(setAPILocation(ctx, resp.Private, final.Location)...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
	if plannedSite != "" && final.Site != plannedSite {
		resp.Diagnostics.AddError("Cluster created on a different site",
			fmt.Sprintf("The site %q was requested but the API reports %q. The cluster is saved in state; fix the site or delete the cluster and apply again.", plannedSite, final.Site))
	}
}

func (r *clusterResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state clusterModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	cl, err := r.client.GetCluster(ctx, state.ID.ValueString())
	if err != nil {
		if skycloak.IsNotFound(err) {
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.AddError("Unable to read cluster", err.Error())
		return
	}

	prior := state.Location.ValueString()
	applyClusterToModel(cl, &state)
	state.Location = types.StringValue(reconcileClusterLocation(prior, cl.Location, &resp.Diagnostics))
	resp.Diagnostics.Append(setAPILocation(ctx, resp.Private, cl.Location)...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
	r.warnStoppedUpgradePath(ctx, state, &resp.Diagnostics)
}

// warnStoppedUpgradePath adds a warning when the latest upgrade path to the
// target version in state failed or was cancelled before the cluster got
// there. A maintenance window path runs after apply returned, so this is the
// only place its end shows.
func (r *clusterResource) warnStoppedUpgradePath(ctx context.Context, state clusterModel, diags *diag.Diagnostics) {
	target := state.TargetVersion.ValueString()
	if target == "" || target == state.Version.ValueString() {
		return
	}
	paths, err := r.client.ListClusterUpgradePaths(ctx, state.ID.ValueString())
	if err != nil || len(paths) == 0 {
		return
	}
	latest := paths[0]
	if latest.TargetVersion != target {
		return
	}
	switch latest.Status {
	case skycloak.UpgradePathFailed:
		detail := fmt.Sprintf("The upgrade path to %s stopped on a failed step. The cluster reached %s.", target, latest.ReachedVersion)
		if latest.FailureReason != "" {
			detail += " " + latest.FailureReason
		}
		diags.AddAttributeWarning(path.Root("target_version"), "Upgrade path failed", detail)
	case skycloak.UpgradePathCancelled:
		diags.AddAttributeWarning(path.Root("target_version"), "Upgrade path cancelled",
			fmt.Sprintf("The upgrade path to %s was cancelled. The cluster reached %s.", target, latest.ReachedVersion))
	}
}

func (r *clusterResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state clusterModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	updated := r.applyClusterUpdate(ctx, plan, state, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	planned := plan.Location.ValueString()
	applyClusterToModel(updated, &plan)
	plan.Location = types.StringValue(reconcileClusterLocation(planned, updated.Location, &resp.Diagnostics))
	resp.Diagnostics.Append(setAPILocation(ctx, resp.Private, updated.Location)...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// applyClusterUpdate sends the changes of an update to the API: the cluster
// fields first, then the upgrade path when the target version changed. It
// returns the cluster as last read.
func (r *clusterResource) applyClusterUpdate(ctx context.Context, plan, state clusterModel, diags *diag.Diagnostics) *skycloak.Cluster {
	// version is computed when target_version is used: an unknown plan value
	// is not a change to send.
	versionChanged := !plan.Version.IsUnknown() && !plan.Version.IsNull() && !plan.Version.Equal(state.Version)

	var updated *skycloak.Cluster
	var err error
	if plan.Size.Equal(state.Size) && !versionChanged && plan.AutoUpgradeEnabled.Equal(state.AutoUpgradeEnabled) {
		// Nothing the cluster PATCH can change is different: the us <-> us-west
		// relabel of a US West cluster, the one location change that is not a
		// replacement, or only the upgrade path settings. Read the cluster
		// instead of patching it.
		updated, err = r.client.GetCluster(ctx, plan.ID.ValueString())
	} else {
		size := plan.Size.ValueString()
		autoUpgrade := plan.AutoUpgradeEnabled.ValueBool()
		patch := skycloak.UpdateClusterRequest{Size: &size, AutoUpgradeEnabled: &autoUpgrade}
		if versionChanged {
			version := plan.Version.ValueString()
			patch.Version = &version
		}
		updated, err = r.client.UpdateCluster(ctx, plan.ID.ValueString(), patch)
	}
	if err != nil {
		diags.AddError("Unable to update cluster", err.Error())
		return updated
	}

	if upgradePathNeeded(plan, state) {
		updated = r.runUpgradePath(ctx, plan, updated, diags)
	}
	return updated
}

func (r *clusterResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state clusterModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	if err := r.client.DeleteCluster(ctx, state.ID.ValueString()); err != nil && !skycloak.IsNotFound(err) {
		resp.Diagnostics.AddError("Unable to delete cluster", err.Error())
	}
}

func (r *clusterResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}

// upgradePathNeeded reports whether this update has to start an upgrade path:
// a target version was set or changed and the cluster does not run it yet.
func upgradePathNeeded(plan, state clusterModel) bool {
	target := plan.TargetVersion
	if target.IsNull() || target.IsUnknown() || target.Equal(state.TargetVersion) {
		return false
	}
	return target.ValueString() != state.Version.ValueString()
}

// runUpgradePath starts the path to the planned target version and, with
// timing now, waits until the cluster is on it. It returns the cluster as last
// read. Failures are added to diags and name the version the cluster reached.
func (r *clusterResource) runUpgradePath(ctx context.Context, plan clusterModel, current *skycloak.Cluster, diags *diag.Diagnostics) *skycloak.Cluster {
	target := plan.TargetVersion.ValueString()
	timing := plan.UpgradeTiming.ValueString()
	if timing == "" {
		timing = skycloak.UpgradeTimingNow
	}
	timeout := defaultUpgradeTimeout
	if v := plan.UpgradeTimeout.ValueString(); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			diags.AddAttributeError(path.Root("upgrade_timeout"), "Invalid upgrade timeout", fmt.Sprintf("%q is not a positive duration.", v))
			return current
		}
		timeout = d
	}

	// A path to this target may already hold the cluster, for instance one
	// whose wait ran out earlier: follow it instead of starting a second one.
	var run *skycloak.UpgradePathRun
	if paths, lerr := r.client.ListClusterUpgradePaths(ctx, plan.ID.ValueString()); lerr == nil {
		for _, p := range paths {
			if p.Active() && p.TargetVersion == target {
				run = p
				if p.Timing != timing || p.Force != plan.UpgradeForce.ValueBool() {
					diags.AddAttributeWarning(path.Root("target_version"), "Following the active upgrade path",
						fmt.Sprintf("A path to %s is already running with timing %q and force %t, so those settings apply instead of the planned upgrade_timing %q and upgrade_force %t.",
							target, p.Timing, p.Force, timing, plan.UpgradeForce.ValueBool()))
				}
				timing = p.Timing
				break
			}
		}
	}
	var err error
	if run == nil {
		run, err = r.client.StartClusterUpgradePath(ctx, plan.ID.ValueString(), target, timing, plan.UpgradeForce.ValueBool())
	}
	if err != nil {
		var refused *skycloak.UpgradePathRefusedError
		if errors.As(err, &refused) {
			detail := fmt.Sprintf("The cluster runs %s and is unchanged. %s", current.Version, refused.Error())
			if refused.HasOverridable() && !plan.UpgradeForce.ValueBool() {
				detail += "\nSet upgrade_force to true to accept the versions marked as accepted with force."
			}
			diags.AddAttributeError(path.Root("target_version"), "Upgrade path refused", detail)
			return current
		}
		diags.AddAttributeError(path.Root("target_version"), "Unable to start the upgrade path", fmt.Sprintf("The cluster runs %s. %s", current.Version, err))
		return current
	}

	if timing == skycloak.UpgradeTimingMaintenanceWindow {
		// The steps run one per maintenance window: the path is accepted, and
		// later plans show no change while it runs.
		return current
	}

	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	final, err := r.client.WaitForClusterUpgradePath(waitCtx, plan.ID.ValueString(), run.ID, upgradePollInterval)
	if final == nil {
		final = run
	}
	reached := final.ReachedVersion
	switch {
	case err != nil && waitCtx.Err() != nil && ctx.Err() == nil:
		diags.AddAttributeError(path.Root("target_version"), "Upgrade path did not finish in time",
			fmt.Sprintf("The cluster reached %s of target %s within %s. The path keeps running; raise upgrade_timeout or check its progress in the dashboard.", reached, target, timeout))
	case err != nil:
		diags.AddAttributeError(path.Root("target_version"), "Unable to follow the upgrade path",
			fmt.Sprintf("The cluster reached %s of target %s. %s", reached, target, err))
	case final.Status == skycloak.UpgradePathFailed:
		detail := fmt.Sprintf("The upgrade path stopped on a failed step. The cluster reached %s of target %s.", reached, target)
		if final.FailureReason != "" {
			detail += " " + final.FailureReason
		}
		diags.AddAttributeError(path.Root("target_version"), "Upgrade path failed", detail)
	case final.Status == skycloak.UpgradePathCancelled:
		diags.AddAttributeError(path.Root("target_version"), "Upgrade path cancelled",
			fmt.Sprintf("The upgrade path was cancelled before the target. The cluster reached %s of target %s.", reached, target))
	}
	if diags.HasError() {
		return current
	}

	updated, err := r.client.GetCluster(ctx, plan.ID.ValueString())
	if err != nil {
		diags.AddError("Unable to read cluster", err.Error())
		return current
	}
	return updated
}

// durationValidator checks that a string is a positive Go duration.
type durationValidator struct{}

func (durationValidator) Description(context.Context) string {
	return "value must be a positive duration such as 90m or 2h"
}

func (v durationValidator) MarkdownDescription(ctx context.Context) string { return v.Description(ctx) }

func (durationValidator) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	d, err := time.ParseDuration(req.ConfigValue.ValueString())
	if err != nil || d <= 0 {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid duration",
			fmt.Sprintf("%q is not a positive duration such as 90m or 2h.", req.ConfigValue.ValueString()))
	}
}

func applyClusterToModel(c *skycloak.Cluster, m *clusterModel) {
	m.ID = types.StringValue(c.ID)
	m.Name = types.StringValue(c.Name)
	m.Type = types.StringValue(c.Type)
	m.Size = types.StringValue(c.Size)
	m.Version = types.StringValue(c.Version)
	m.RunningVersion = types.StringValue(c.Version)
	m.Location = types.StringValue(c.Location)
	// An empty site means the API reported none: keep it null, not "".
	if c.Site == "" {
		m.Site = types.StringNull()
	} else {
		m.Site = types.StringValue(c.Site)
	}
	m.Status = types.StringValue(c.Status)
	m.URL = types.StringValue(c.URL)
	m.AutoUpgradeEnabled = types.BoolValue(c.AutoUpgradeEnabled)
}
