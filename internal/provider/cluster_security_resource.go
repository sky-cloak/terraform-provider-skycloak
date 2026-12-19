package provider

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/listvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/setplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/sky-cloak/terraform-provider-skycloak/internal/skycloak"
)

var (
	_ resource.Resource                   = (*clusterSecurityResource)(nil)
	_ resource.ResourceWithConfigure      = (*clusterSecurityResource)(nil)
	_ resource.ResourceWithImportState    = (*clusterSecurityResource)(nil)
	_ resource.ResourceWithValidateConfig = (*clusterSecurityResource)(nil)
	_ resource.ResourceWithModifyPlan     = (*clusterSecurityResource)(nil)
)

// wafRuleIDPattern matches one numeric CRS rule ID.
var wafRuleIDPattern = regexp.MustCompile(`^[0-9]+$`)

const wafPatternDescription = " In pattern mode, each path must start with `/`. Only `*` can be used as a wildcard. Percent escapes and `**` are not allowed."

type clusterSecurityResource struct {
	client *skycloak.Client
}

// NewClusterSecurityResource returns the skycloak_cluster_security resource.
func NewClusterSecurityResource() resource.Resource { return &clusterSecurityResource{} }

type ipPathRuleModel struct {
	Path         types.String `tfsdk:"path"`
	Description  types.String `tfsdk:"description"`
	AllowedIPs   types.List   `tfsdk:"allowed_ips"`
	AllowedCIDRs types.List   `tfsdk:"allowed_cidrs"`
}

type endpointLimitModel struct {
	Path  types.String `tfsdk:"path"`
	RPM   types.Int64  `tfsdk:"rpm"`
	Scope types.String `tfsdk:"scope"`
}

type rateLimitingModel struct {
	Enabled           types.Bool            `tfsdk:"enabled"`
	GlobalRPM         types.Int64           `tfsdk:"global_rpm"`
	PerIPRPM          types.Int64           `tfsdk:"per_ip_rpm"`
	EndpointLimits    []endpointLimitModel  `tfsdk:"endpoint_limits"`
	TrustedIPsOrCIDRs types.Set             `tfsdk:"trusted_ips_or_cidrs"`
	LoginProtection   *loginProtectionModel `tfsdk:"login_protection"`
}

type loginProtectionModel struct {
	Enabled          types.Bool  `tfsdk:"enabled"`
	FormRPM          types.Int64 `tfsdk:"form_rpm"`
	AuthorizationRPM types.Int64 `tfsdk:"authorization_rpm"`
	ExcludedRealms   types.Set   `tfsdk:"excluded_realms"`
}

type wafCategoriesModel struct {
	CrossSiteScripting  types.Bool `tfsdk:"cross_site_scripting"`
	DataLeakage         types.Bool `tfsdk:"data_leakage"`
	JavaAttacks         types.Bool `tfsdk:"java_attacks"`
	LocalFileInclusion  types.Bool `tfsdk:"local_file_inclusion"`
	PhpInjection        types.Bool `tfsdk:"php_injection"`
	ProtocolAttacks     types.Bool `tfsdk:"protocol_attacks"`
	ProtocolEnforcement types.Bool `tfsdk:"protocol_enforcement"`
	RemoteCodeExecution types.Bool `tfsdk:"remote_code_execution"`
	RemoteFileInclusion types.Bool `tfsdk:"remote_file_inclusion"`
	SessionFixation     types.Bool `tfsdk:"session_fixation"`
	SQLInjection        types.Bool `tfsdk:"sql_injection"`
	WebshellDetection   types.Bool `tfsdk:"webshell_detection"`
}

type wafRuleExclusionModel struct {
	RuleIDs   types.List   `tfsdk:"rule_ids"`
	Paths     types.List   `tfsdk:"paths"`
	MatchType types.String `tfsdk:"match_type"`
}

type wafTargetExclusionModel struct {
	RuleIDs   types.List   `tfsdk:"rule_ids"`
	Target    types.String `tfsdk:"target"`
	Name      types.String `tfsdk:"name"`
	Paths     types.List   `tfsdk:"paths"`
	MatchType types.String `tfsdk:"match_type"`
}

type wafModel struct {
	Enabled                types.Bool                `tfsdk:"enabled"`
	Mode                   types.String              `tfsdk:"mode"`
	Preset                 types.String              `tfsdk:"preset"`
	ParanoiaLevel          types.Int64               `tfsdk:"paranoia_level"`
	Categories             *wafCategoriesModel       `tfsdk:"categories"`
	ExclusionPaths         types.List                `tfsdk:"exclusion_paths"`
	ExclusionPathMatchType types.String              `tfsdk:"exclusion_path_match_type"`
	RuleExclusions         []wafRuleExclusionModel   `tfsdk:"rule_exclusions"`
	TargetExclusions       []wafTargetExclusionModel `tfsdk:"target_exclusions"`
}

type geoBlockingModel struct {
	Enabled                types.Bool   `tfsdk:"enabled"`
	Mode                   types.String `tfsdk:"mode"`
	Countries              types.List   `tfsdk:"countries"`
	GeoExceptionIPsOrCIDRs types.List   `tfsdk:"geo_exception_ips_or_cidrs"`
}

type botManagementModel struct {
	Enabled           types.Bool   `tfsdk:"enabled"`
	Mode              types.String `tfsdk:"mode"`
	ChallengeMode     types.String `tfsdk:"challenge_mode"`
	WhitelistedAgents types.List   `tfsdk:"whitelisted_agents"`
	BlacklistedAgents types.List   `tfsdk:"blacklisted_agents"`
}

type captchaModel struct {
	Enabled       types.Bool `tfsdk:"enabled"`
	EnabledRealms types.List `tfsdk:"enabled_realms"`
}

type clusterSecurityModel struct {
	ID                     types.String        `tfsdk:"id"`
	ClusterID              types.String        `tfsdk:"cluster_id"`
	IPAccessControl        []ipPathRuleModel   `tfsdk:"ip_access_control"`
	IPAccessControlEnabled types.Bool          `tfsdk:"ip_access_control_enabled"`
	DenyIPsOrCIDRs         types.Set           `tfsdk:"deny_ips_or_cidrs"`
	RateLimiting           *rateLimitingModel  `tfsdk:"rate_limiting"`
	WAF                    *wafModel           `tfsdk:"waf"`
	GeoBlocking            *geoBlockingModel   `tfsdk:"geo_blocking"`
	BotManagement          *botManagementModel `tfsdk:"bot_management"`
	CAPTCHA                *captchaModel       `tfsdk:"captcha"`
}

func (r *clusterSecurityResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_cluster_security"
}

func (r *clusterSecurityResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Edge-security configuration for a cluster: IP allow-listing, rate limiting, WAF, geo-blocking, bot management, and CAPTCHA. A singleton per cluster. When the `captcha` block is omitted, the server's CAPTCHA settings are left untouched. CAPTCHA hostnames are registered via `skycloak_captcha_domain`.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "`cluster_id/security`.",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"cluster_id": schema.StringAttribute{
				Required: true, MarkdownDescription: "Cluster ID. Immutable.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"ip_access_control": schema.ListNestedAttribute{
				Optional:            true,
				MarkdownDescription: "Per-path IP allow rules.",
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"path":          schema.StringAttribute{Required: true, MarkdownDescription: "URL path prefix to restrict."},
						"description":   schema.StringAttribute{Optional: true, MarkdownDescription: "Rule description."},
						"allowed_ips":   schema.ListAttribute{Optional: true, ElementType: types.StringType, MarkdownDescription: "Individual IPs to allow."},
						"allowed_cidrs": schema.ListAttribute{Optional: true, ElementType: types.StringType, MarkdownDescription: "CIDR ranges to allow."},
					},
				},
			},
			"ip_access_control_enabled": schema.BoolAttribute{
				Optional:            true,
				Computed:            true,
				MarkdownDescription: "Whether IP access control is on. When it is off, the path rules and `deny_ips_or_cidrs` are stored but not enforced. When unset, the stored value is kept; setting `ip_access_control` rules with it unset turns it on. It cannot be `false` while `ip_access_control` has path rules. Removing all path rules with it unset leaves it on; set it to `false` to turn it off.",
				PlanModifiers:       []planmodifier.Bool{boolplanmodifier.UseStateForUnknown()},
			},
			"deny_ips_or_cidrs": schema.SetAttribute{
				Optional:            true,
				ElementType:         types.StringType,
				Validators:          []validator.Set{denyListEntries()},
				MarkdownDescription: "IPv4 and IPv6 addresses and CIDRs blocked on every path of the cluster. It only applies while IP access control is on (see `ip_access_control_enabled`). The list is managed in full: a deny list stored outside Terraform is cleared on the next apply unless it is declared here, and removing the attribute clears it. At most 1000 entries. `0.0.0.0/0` and `::/0` are rejected, IPv4 CIDRs must be `/8` or narrower and IPv6 CIDRs `/32` or narrower. IPv4-mapped IPv6 entries such as `::ffff:192.0.2.1` are rejected; use the IPv4 form.",
			},
			"rate_limiting": schema.SingleNestedAttribute{
				Optional:            true,
				MarkdownDescription: "Request-rate ceilings.",
				Attributes: map[string]schema.Attribute{
					"enabled":    schema.BoolAttribute{Required: true, MarkdownDescription: "Whether rate limiting is enabled."},
					"global_rpm": schema.Int64Attribute{Optional: true, MarkdownDescription: "Global requests-per-minute ceiling."},
					"per_ip_rpm": schema.Int64Attribute{
						Optional:            true,
						MarkdownDescription: "Per-source-IP requests-per-minute ceiling. `0` turns the per-IP limit off; otherwise the value must be at least `60`.",
						Validators:          []validator.Int64{int64validator.Any(int64validator.OneOf(0), int64validator.AtLeast(60))},
					},
					"endpoint_limits": schema.ListNestedAttribute{
						Optional:            true,
						MarkdownDescription: "Per-path request limits. A path is matched exactly, ignoring the query string.",
						NestedObject: schema.NestedAttributeObject{
							Attributes: map[string]schema.Attribute{
								"path": schema.StringAttribute{Required: true, MarkdownDescription: "URL path."},
								"rpm":  schema.Int64Attribute{Required: true, MarkdownDescription: "Max requests per minute."},
								"scope": schema.StringAttribute{
									Optional:            true,
									Computed:            true,
									Default:             stringdefault.StaticString("per_ip"),
									MarkdownDescription: "How the limit counts requests: `per_ip` counts each client IP separately, `shared` counts all clients together. Defaults to `per_ip`.",
									Validators:          []validator.String{stringvalidator.OneOf("per_ip", "shared")},
								},
							},
						},
					},
					"trusted_ips_or_cidrs": schema.SetAttribute{
						Optional:            true,
						Computed:            true,
						ElementType:         types.StringType,
						PlanModifiers:       []planmodifier.Set{setplanmodifier.UseStateForUnknown()},
						Validators:          []validator.Set{trustedIPsEntries()},
						MarkdownDescription: "IPv4 and IPv6 addresses and CIDRs whose requests skip every rate limit, including the cluster-wide ceiling. Part of Advanced Rate Limiting: it needs the rate limiting plan feature. At most 20 entries. IPv4 CIDRs must be `/16` or narrower and IPv6 CIDRs `/32` or narrower. A bare address is a single host, and the same host or range may not be listed twice. IPv4-mapped IPv6 entries such as `::ffff:192.0.2.1` are rejected; use the IPv4 form. Trusted addresses skip rate limits only; IP access control and geo-blocking still apply to them. Omit the attribute to leave the stored list as it is; set it to an empty set to clear it.",
					},
					"login_protection": schema.SingleNestedAttribute{
						Optional:            true,
						MarkdownDescription: "Per-client-IP limits on the sign-in, sign-up and password reset forms and on the authorization endpoint. Part of Advanced Rate Limiting: it needs the rate limiting plan feature and is enforced only while rate limiting is enabled. Off until turned on. Omit the block to leave the stored setting as it is: a block left out of the configuration is not managed, and its stored settings stay on the server.",
						Attributes: map[string]schema.Attribute{
							"enabled": schema.BoolAttribute{Required: true, MarkdownDescription: "Whether Login protection is enabled."},
							"form_rpm": schema.Int64Attribute{
								Optional:            true,
								Computed:            true,
								PlanModifiers:       []planmodifier.Int64{int64planmodifier.UseStateForUnknown()},
								MarkdownDescription: "Requests per minute per client IP for each of the sign-in, sign-up and reset form posts. Each form counts on its own and the count is shared by all protected realms. The server default is `20`.",
								Validators:          []validator.Int64{int64validator.AtLeast(1)},
							},
							"authorization_rpm": schema.Int64Attribute{
								Optional:            true,
								Computed:            true,
								PlanModifiers:       []planmodifier.Int64{int64planmodifier.UseStateForUnknown()},
								MarkdownDescription: "Requests per minute per client IP for the authorization endpoint. The server default is `120`.",
								Validators:          []validator.Int64{int64validator.AtLeast(1)},
							},
							"excluded_realms": schema.SetAttribute{
								Optional:            true,
								Computed:            true,
								ElementType:         types.StringType,
								PlanModifiers:       []planmodifier.Set{setplanmodifier.UseStateForUnknown()},
								MarkdownDescription: "Names of realms that Login protection does not count. Removing the attribute keeps the stored list; only an empty set clears it.",
							},
						},
					},
				},
			},
			"waf": schema.SingleNestedAttribute{
				Optional:            true,
				MarkdownDescription: "Web application firewall.",
				Attributes: map[string]schema.Attribute{
					"enabled":        schema.BoolAttribute{Required: true, MarkdownDescription: "Whether the WAF is enabled."},
					"mode":           schema.StringAttribute{Required: true, MarkdownDescription: "`block` or `detect`."},
					"preset":         schema.StringAttribute{Required: true, MarkdownDescription: "`owasp_top_10`, `full_crs`, or `custom`."},
					"paranoia_level": schema.Int64Attribute{Required: true, MarkdownDescription: "Detection sensitivity (1-4)."},
					"categories": schema.SingleNestedAttribute{
						Optional:            true,
						MarkdownDescription: "Active rule categories (required when `preset` is `custom`).",
						Attributes: map[string]schema.Attribute{
							"cross_site_scripting":  schema.BoolAttribute{Required: true},
							"data_leakage":          schema.BoolAttribute{Required: true},
							"java_attacks":          schema.BoolAttribute{Required: true},
							"local_file_inclusion":  schema.BoolAttribute{Required: true},
							"php_injection":         schema.BoolAttribute{Required: true},
							"protocol_attacks":      schema.BoolAttribute{Required: true},
							"protocol_enforcement":  schema.BoolAttribute{Required: true},
							"remote_code_execution": schema.BoolAttribute{Required: true},
							"remote_file_inclusion": schema.BoolAttribute{Required: true},
							"session_fixation":      schema.BoolAttribute{Required: true},
							"sql_injection":         schema.BoolAttribute{Required: true},
							"webshell_detection":    schema.BoolAttribute{Required: true},
						},
					},
					"exclusion_paths":           schema.ListAttribute{Optional: true, ElementType: types.StringType, MarkdownDescription: "URL paths exempt from inspection." + wafPatternDescription},
					"exclusion_path_match_type": schema.StringAttribute{MarkdownDescription: "How paths are matched: `prefix` (the request path starts with the path) or `pattern` (`*` matches exactly one path segment, everything else is literal, and the pattern must match the whole path). Defaults to `prefix`.", Optional: true, Computed: true, Default: stringdefault.StaticString("prefix"), Validators: []validator.String{stringvalidator.OneOf("prefix", "pattern")}},
					"rule_exclusions": schema.ListNestedAttribute{
						Optional:            true,
						MarkdownDescription: "CRS rules to disable.",
						NestedObject: schema.NestedAttributeObject{
							Attributes: map[string]schema.Attribute{
								"rule_ids":   schema.ListAttribute{Required: true, ElementType: types.StringType, MarkdownDescription: "OWASP CRS rule IDs to disable."},
								"paths":      schema.ListAttribute{Optional: true, ElementType: types.StringType, MarkdownDescription: "Restrict the exclusion to these paths." + wafPatternDescription},
								"match_type": schema.StringAttribute{MarkdownDescription: "How paths are matched: `prefix` (the request path starts with the path) or `pattern` (`*` matches exactly one path segment, everything else is literal, and the pattern must match the whole path). Defaults to `prefix`.", Optional: true, Computed: true, Default: stringdefault.StaticString("prefix"), Validators: []validator.String{stringvalidator.OneOf("prefix", "pattern")}},
							},
						},
					},
					"target_exclusions": schema.ListNestedAttribute{
						Optional:            true,
						MarkdownDescription: "Remove CRS rules from one named parameter, cookie or header only, optionally on given paths. The list is managed in full: removing it clears the stored exclusions.",
						NestedObject: schema.NestedAttributeObject{
							Attributes: map[string]schema.Attribute{
								"rule_ids":   schema.ListAttribute{Required: true, ElementType: types.StringType, MarkdownDescription: "Single OWASP CRS rule IDs (digits only, no ranges) to remove from the target.", Validators: []validator.List{listvalidator.SizeAtLeast(1), listvalidator.ValueStringsAre(stringvalidator.RegexMatches(wafRuleIDPattern, "must be a single rule ID made of digits"))}},
								"target":     schema.StringAttribute{Required: true, MarkdownDescription: "The part of the request: `ARGS`, `ARGS_GET`, `ARGS_POST`, `REQUEST_COOKIES`, `REQUEST_COOKIES_NAMES` or `REQUEST_HEADERS`.", Validators: []validator.String{stringvalidator.OneOf("ARGS", "ARGS_GET", "ARGS_POST", "REQUEST_COOKIES", "REQUEST_COOKIES_NAMES", "REQUEST_HEADERS")}},
								"name":       schema.StringAttribute{Required: true, MarkdownDescription: "Literal name of the parameter, cookie or header (1 to 500 characters).", Validators: []validator.String{stringvalidator.LengthBetween(1, 500)}},
								"paths":      schema.ListAttribute{Optional: true, ElementType: types.StringType, MarkdownDescription: "Restrict the exclusion to these paths. It applies to every path when omitted." + wafPatternDescription},
								"match_type": schema.StringAttribute{MarkdownDescription: "How paths are matched: `prefix` (the request path starts with the path) or `pattern` (`*` matches exactly one path segment, everything else is literal, and the pattern must match the whole path). Defaults to `prefix`.", Optional: true, Computed: true, Default: stringdefault.StaticString("prefix"), Validators: []validator.String{stringvalidator.OneOf("prefix", "pattern")}},
							},
						},
					},
				},
			},
			"geo_blocking": schema.SingleNestedAttribute{
				Optional:            true,
				MarkdownDescription: "Country-based access control.",
				Attributes: map[string]schema.Attribute{
					"enabled":   schema.BoolAttribute{Required: true, MarkdownDescription: "Whether geo-blocking is enabled."},
					"mode":      schema.StringAttribute{Required: true, MarkdownDescription: "`allowlist` or `blocklist`."},
					"countries": schema.ListAttribute{Required: true, ElementType: types.StringType, MarkdownDescription: "ISO 3166-1 alpha-2 country codes."},
					"geo_exception_ips_or_cidrs": schema.ListAttribute{
						Optional:            true,
						ElementType:         types.StringType,
						Validators:          []validator.List{geoExceptionEntries()},
						MarkdownDescription: "IPv4 and IPv6 addresses and CIDRs that skip only the country check. Bypasses, the cluster deny list and path rules still apply to them first. At most 50 entries. IPv4 CIDRs must be `/16` or narrower and IPv6 CIDRs `/48` or narrower. IPv4-mapped IPv6 entries such as `::ffff:192.0.2.1` are rejected; use the IPv4 form. Removing the attribute clears the list.",
					},
				},
			},
			"bot_management": schema.SingleNestedAttribute{
				Optional:            true,
				MarkdownDescription: "Bot detection and challenges.",
				Attributes: map[string]schema.Attribute{
					"enabled":            schema.BoolAttribute{Required: true, MarkdownDescription: "Whether bot management is enabled."},
					"mode":               schema.StringAttribute{Required: true, MarkdownDescription: "`block` or `detect`."},
					"challenge_mode":     schema.StringAttribute{Required: true, MarkdownDescription: "`none`, `javascript`, or `captcha`."},
					"whitelisted_agents": schema.ListAttribute{Optional: true, ElementType: types.StringType, MarkdownDescription: "User-agent regex patterns to always allow."},
					"blacklisted_agents": schema.ListAttribute{Optional: true, ElementType: types.StringType, MarkdownDescription: "User-agent regex patterns to always block."},
				},
			},
			"captcha": schema.SingleNestedAttribute{
				Optional:            true,
				MarkdownDescription: "Login-flow CAPTCHA challenges. Omit to leave the server's CAPTCHA settings unmanaged.",
				Attributes: map[string]schema.Attribute{
					"enabled": schema.BoolAttribute{Required: true, MarkdownDescription: "Whether CAPTCHA challenges are presented."},
					"enabled_realms": schema.ListAttribute{
						Optional: true, ElementType: types.StringType,
						MarkdownDescription: "Realm IDs where challenges are presented during login.",
					},
				},
			},
		},
	}
}

func (r *clusterSecurityResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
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

func (r *clusterSecurityResource) save(ctx context.Context, plan *clusterSecurityModel, diags *diag.Diagnostics) (*skycloak.ClusterSecurity, error) {
	return r.client.UpdateClusterSecurity(ctx, plan.ClusterID.ValueString(), securityFromModel(ctx, plan, diags))
}

func (r *clusterSecurityResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan clusterSecurityModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	sec, err := r.save(ctx, &plan, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Unable to configure cluster security", err.Error())
		return
	}
	applySecurityToModel(ctx, sec, &plan, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *clusterSecurityResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state clusterSecurityModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	sec, err := r.client.GetClusterSecurity(ctx, state.ClusterID.ValueString())
	if err != nil {
		if skycloak.IsNotFound(err) {
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.AddError("Unable to read cluster security", err.Error())
		return
	}
	applySecurityToModel(ctx, sec, &state, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *clusterSecurityResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan clusterSecurityModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	sec, err := r.save(ctx, &plan, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Unable to update cluster security", err.Error())
		return
	}
	applySecurityToModel(ctx, sec, &plan, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Delete turns off IP access control and removes the path rules. The write
// omits rate limiting, WAF, geo-blocking and bot management, and keeps the
// stored deny list and CAPTCHA.
func (r *clusterSecurityResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state clusterSecurityModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	off := false
	if _, err := r.client.UpdateClusterSecurity(ctx, state.ClusterID.ValueString(), &skycloak.ClusterSecurity{IPAccessControl: &skycloak.IPAccessControl{Enabled: &off}}); err != nil && !skycloak.IsNotFound(err) {
		resp.Diagnostics.AddError("Unable to reset cluster security", err.Error())
	}
}

func (r *clusterSecurityResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("cluster_id"), req.ID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), req.ID+"/security")...)
}

var wafPatternPath = regexp.MustCompile(`^/[A-Za-z0-9/_.~:@!$&'()+,;=*-]*$`)

func validateWAFPaths(paths types.List, matchType types.String, p path.Path, diags *diag.Diagnostics) {
	if matchType.ValueString() != "pattern" {
		return
	}
	for i, elem := range paths.Elements() {
		if elem.IsUnknown() {
			continue
		}
		pattern := elem.(types.String).ValueString()
		var detail string
		switch {
		case strings.TrimSpace(pattern) == "":
			detail = "A path pattern cannot be empty."
		case !strings.HasPrefix(pattern, "/"):
			detail = "A path pattern must start with /."
		case !wafPatternPath.MatchString(pattern):
			detail = "Use only URL path characters and * as the wildcard. Percent escapes are not allowed."
		case strings.Contains(pattern, "**"):
			detail = "Use * to match one path segment. ** is not supported."
		default:
			continue
		}
		diags.AddAttributeError(p.AtListIndex(i), "Invalid WAF path pattern", detail)
	}
}

func validateWAFExclusions(waf types.Object, diags *diag.Diagnostics) {
	if waf.IsNull() || waf.IsUnknown() {
		return
	}
	attrs := waf.Attributes()
	root := path.Root("waf")
	validateWAFPaths(attrs["exclusion_paths"].(types.List), attrs["exclusion_path_match_type"].(types.String), root.AtName("exclusion_paths"), diags)
	for _, name := range []string{"rule_exclusions", "target_exclusions"} {
		for i, entry := range attrs[name].(types.List).Elements() {
			if entry.IsUnknown() || entry.IsNull() {
				continue
			}
			fields := entry.(types.Object).Attributes()
			validateWAFPaths(fields["paths"].(types.List), fields["match_type"].(types.String), root.AtName(name).AtListIndex(i).AtName("paths"), diags)
		}
	}
}

func (r *clusterSecurityResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var waf types.Object
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("waf"), &waf)...)
	validateWAFExclusions(waf, &resp.Diagnostics)

	// The API switches IP access control on whenever path rules exist.
	var enabled types.Bool
	var rules types.List
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("ip_access_control_enabled"), &enabled)...)
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("ip_access_control"), &rules)...)
	if resp.Diagnostics.HasError() || enabled.IsNull() || enabled.IsUnknown() || rules.IsNull() || rules.IsUnknown() {
		return
	}
	if !enabled.ValueBool() && len(rules.Elements()) > 0 {
		resp.Diagnostics.AddAttributeError(path.Root("ip_access_control_enabled"),
			"Path rules require IP access control to be on",
			"ip_access_control_enabled is false while ip_access_control has path rules. Path rules require IP access control to be on: set ip_access_control_enabled to true or leave it out, or remove the path rules.")
	}
}

// ModifyPlan plans IP access control as on when path rules are configured and
// the switch is left unset, which is the state the API stores for them.
func (r *clusterSecurityResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() {
		return
	}
	var enabled types.Bool
	var rules types.List
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("ip_access_control_enabled"), &enabled)...)
	resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, path.Root("ip_access_control"), &rules)...)
	if resp.Diagnostics.HasError() || !enabled.IsNull() || rules.IsNull() {
		return
	}
	if rules.IsUnknown() {
		// Whether the rules turn the switch on is not known yet, so the
		// planned value cannot be the stored one.
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("ip_access_control_enabled"), types.BoolUnknown())...)
		return
	}
	if len(rules.Elements()) == 0 {
		return
	}
	resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("ip_access_control_enabled"), types.BoolValue(true))...)
}
