package provider

import (
	"context"
	"net/netip"
	"slices"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/sky-cloak/terraform-provider-skycloak/internal/skycloak"
)

// securityFromModel converts the Terraform model into the facade request.
func securityFromModel(ctx context.Context, m *clusterSecurityModel, diags *diag.Diagnostics) *skycloak.ClusterSecurity {
	sec := &skycloak.ClusterSecurity{}

	{
		// The deny list is always sent: a removed attribute sends [].
		ipc := &skycloak.IPAccessControl{DenyIPsOrCIDRs: []string{}}
		if !m.DenyIPsOrCIDRs.IsNull() && !m.DenyIPsOrCIDRs.IsUnknown() {
			diags.Append(m.DenyIPsOrCIDRs.ElementsAs(ctx, &ipc.DenyIPsOrCIDRs, false)...)
		}
		if !m.IPAccessControlEnabled.IsNull() && !m.IPAccessControlEnabled.IsUnknown() {
			enabled := m.IPAccessControlEnabled.ValueBool()
			ipc.Enabled = &enabled
		}
		for _, r := range m.IPAccessControl {
			ipc.PathRules = append(ipc.PathRules, skycloak.IPPathRule{
				Path: r.Path.ValueString(), Description: r.Description.ValueString(),
				AllowedIPs: stringListToSlice(ctx, r.AllowedIPs, diags), AllowedCIDRs: stringListToSlice(ctx, r.AllowedCIDRs, diags),
			})
		}
		sec.IPAccessControl = ipc
	}

	if rl := m.RateLimiting; rl != nil {
		out := &skycloak.RateLimiting{Enabled: rl.Enabled.ValueBool(), GlobalRPM: rl.GlobalRPM.ValueInt64()}
		if !rl.PerIPRPM.IsNull() && !rl.PerIPRPM.IsUnknown() {
			p := rl.PerIPRPM.ValueInt64()
			out.PerIPRPM = &p
		}
		for _, e := range rl.EndpointLimits {
			out.EndpointLimits = append(out.EndpointLimits, skycloak.EndpointLimit{Path: e.Path.ValueString(), RPM: e.RPM.ValueInt64(), Scope: e.Scope.ValueString()})
		}
		if !rl.TrustedIPsOrCIDRs.IsNull() && !rl.TrustedIPsOrCIDRs.IsUnknown() {
			out.TrustedIPsOrCIDRs = []string{}
			diags.Append(rl.TrustedIPsOrCIDRs.ElementsAs(ctx, &out.TrustedIPsOrCIDRs, false)...)
		}
		if lp := rl.LoginProtection; lp != nil {
			cfg := &skycloak.LoginProtection{Enabled: lp.Enabled.ValueBool()}
			if !lp.FormRPM.IsNull() && !lp.FormRPM.IsUnknown() {
				v := lp.FormRPM.ValueInt64()
				cfg.FormRPM = &v
			}
			if !lp.AuthorizationRPM.IsNull() && !lp.AuthorizationRPM.IsUnknown() {
				v := lp.AuthorizationRPM.ValueInt64()
				cfg.AuthorizationRPM = &v
			}
			if !lp.ExcludedRealms.IsNull() && !lp.ExcludedRealms.IsUnknown() {
				cfg.ExcludedRealms = []string{}
				diags.Append(lp.ExcludedRealms.ElementsAs(ctx, &cfg.ExcludedRealms, false)...)
			}
			out.LoginProtection = cfg
		}
		sec.RateLimiting = out
	}

	if w := m.WAF; w != nil {
		out := &skycloak.WAF{
			Enabled: w.Enabled.ValueBool(), Mode: w.Mode.ValueString(), Preset: w.Preset.ValueString(), ParanoiaLevel: w.ParanoiaLevel.ValueInt64(),
			ExclusionPaths:         stringListToSlice(ctx, w.ExclusionPaths, diags),
			ExclusionPathMatchType: w.ExclusionPathMatchType.ValueString(),
		}
		if c := w.Categories; c != nil {
			out.Categories = &skycloak.WAFCategories{
				CrossSiteScripting: c.CrossSiteScripting.ValueBool(), DataLeakage: c.DataLeakage.ValueBool(), JavaAttacks: c.JavaAttacks.ValueBool(),
				LocalFileInclusion: c.LocalFileInclusion.ValueBool(), PhpInjection: c.PhpInjection.ValueBool(), ProtocolAttacks: c.ProtocolAttacks.ValueBool(),
				ProtocolEnforcement: c.ProtocolEnforcement.ValueBool(), RemoteCodeExecution: c.RemoteCodeExecution.ValueBool(), RemoteFileInclusion: c.RemoteFileInclusion.ValueBool(),
				SessionFixation: c.SessionFixation.ValueBool(), SQLInjection: c.SQLInjection.ValueBool(), WebshellDetection: c.WebshellDetection.ValueBool(),
			}
		}
		for _, re := range w.RuleExclusions {
			out.RuleExclusions = append(out.RuleExclusions, skycloak.WAFRuleExclusion{
				RuleIDs: stringListToSlice(ctx, re.RuleIDs, diags), Paths: stringListToSlice(ctx, re.Paths, diags), MatchType: re.MatchType.ValueString(),
			})
		}
		for _, te := range w.TargetExclusions {
			out.TargetExclusions = append(out.TargetExclusions, skycloak.WAFTargetExclusion{
				RuleIDs: stringListToSlice(ctx, te.RuleIDs, diags), Target: te.Target.ValueString(), Name: te.Name.ValueString(),
				Paths: stringListToSlice(ctx, te.Paths, diags), MatchType: te.MatchType.ValueString(),
			})
		}
		sec.WAF = out
	}

	if g := m.GeoBlocking; g != nil {
		sec.GeoBlocking = &skycloak.GeoBlocking{Enabled: g.Enabled.ValueBool(), Mode: g.Mode.ValueString(), Countries: stringListToSlice(ctx, g.Countries, diags), ExceptionIPsOrCIDRs: stringListToSlice(ctx, g.GeoExceptionIPsOrCIDRs, diags)}
	}

	if b := m.BotManagement; b != nil {
		sec.BotManagement = &skycloak.BotManagement{
			Enabled: b.Enabled.ValueBool(), Mode: b.Mode.ValueString(), ChallengeMode: b.ChallengeMode.ValueString(),
			WhitelistedAgents: stringListToSlice(ctx, b.WhitelistedAgents, diags), BlacklistedAgents: stringListToSlice(ctx, b.BlacklistedAgents, diags),
		}
	}

	if c := m.CAPTCHA; c != nil {
		sec.CAPTCHA = &skycloak.CAPTCHA{
			Enabled: c.Enabled.ValueBool(), EnabledRealms: stringListToSlice(ctx, c.EnabledRealms, diags),
		}
	}

	return sec
}

func denyPrefix(entry string) netip.Prefix {
	addr, bits, isCIDR, err := parseIPOrCIDR(entry)
	if err != nil {
		return netip.Prefix{}
	}
	if !isCIDR {
		bits = addr.BitLen()
	}
	return netip.PrefixFrom(addr, bits).Masked()
}

// Terraform compares set elements as strings. Reserve exact matches first,
// then use each remaining planned spelling at most once.
func denyListSpellings(entries []string, prior types.Set) []string {
	if prior.IsNull() || prior.IsUnknown() {
		return entries
	}
	returned := make(map[string]bool, len(entries))
	for _, entry := range entries {
		returned[entry] = true
	}
	exact := make(map[string]bool)
	byPrefix := make(map[netip.Prefix][]string)
	for _, elem := range prior.Elements() {
		entry := elem.(types.String).ValueString()
		if returned[entry] {
			exact[entry] = true
		} else if prefix := denyPrefix(entry); prefix.IsValid() {
			byPrefix[prefix] = append(byPrefix[prefix], entry)
		}
	}
	result := slices.Clone(entries)
	for i, entry := range result {
		if exact[entry] {
			continue
		}
		prefix := denyPrefix(entry)
		if matches := byPrefix[prefix]; len(matches) > 0 {
			result[i] = matches[0]
			byPrefix[prefix] = matches[1:]
		}
	}
	return result
}

// applySecurityToModel copies the facade state back into the Terraform model.
func applySecurityToModel(ctx context.Context, sec *skycloak.ClusterSecurity, m *clusterSecurityModel, diags *diag.Diagnostics) {
	m.ID = types.StringValue(m.ClusterID.ValueString() + "/security")

	m.IPAccessControl = nil
	m.IPAccessControlEnabled = types.BoolValue(sec.IPAccessControl != nil && sec.IPAccessControl.Enabled != nil && *sec.IPAccessControl.Enabled)
	var deny []string
	if sec.IPAccessControl != nil {
		deny = sec.IPAccessControl.DenyIPsOrCIDRs
	}
	switch {
	case len(deny) > 0:
		v, d := types.SetValueFrom(ctx, types.StringType, denyListSpellings(deny, m.DenyIPsOrCIDRs))
		diags.Append(d...)
		m.DenyIPsOrCIDRs = v
	case !m.DenyIPsOrCIDRs.IsNull() && !m.DenyIPsOrCIDRs.IsUnknown() && len(m.DenyIPsOrCIDRs.Elements()) == 0:
		// An empty set in the configuration stays an empty set rather than null.
		m.DenyIPsOrCIDRs = types.SetValueMust(types.StringType, []attr.Value{})
	default:
		m.DenyIPsOrCIDRs = types.SetNull(types.StringType)
	}
	if sec.IPAccessControl != nil {
		for _, r := range sec.IPAccessControl.PathRules {
			m.IPAccessControl = append(m.IPAccessControl, ipPathRuleModel{
				Path: types.StringValue(r.Path), Description: optionalString(r.Description),
				AllowedIPs: sliceToStringList(ctx, r.AllowedIPs, diags), AllowedCIDRs: sliceToStringList(ctx, r.AllowedCIDRs, diags),
			})
		}
	}

	prior := m.RateLimiting
	if rl := sec.RateLimiting; rl != nil {
		out := &rateLimitingModel{Enabled: types.BoolValue(rl.Enabled), GlobalRPM: optionalInt64(rl.GlobalRPM), PerIPRPM: perIPRPMToModel(rl.PerIPRPM, prior)}
		for _, e := range rl.EndpointLimits {
			out.EndpointLimits = append(out.EndpointLimits, endpointLimitModel{Path: types.StringValue(e.Path), RPM: types.Int64Value(e.RPM), Scope: types.StringValue(e.Scope)})
		}
		out.TrustedIPsOrCIDRs = trustedIPsToModel(ctx, rl.TrustedIPsOrCIDRs, prior, diags)
		out.LoginProtection = loginProtectionToModel(ctx, rl.LoginProtection, prior, diags)
		m.RateLimiting = out
	} else {
		m.RateLimiting = nil
	}

	if w := sec.WAF; w != nil {
		out := &wafModel{
			Enabled: types.BoolValue(w.Enabled), Mode: types.StringValue(w.Mode), Preset: types.StringValue(w.Preset), ParanoiaLevel: types.Int64Value(w.ParanoiaLevel),
			ExclusionPaths:         sliceToStringList(ctx, w.ExclusionPaths, diags),
			ExclusionPathMatchType: types.StringValue(orPrefix(w.ExclusionPathMatchType)),
		}
		if c := w.Categories; c != nil {
			out.Categories = &wafCategoriesModel{
				CrossSiteScripting: types.BoolValue(c.CrossSiteScripting), DataLeakage: types.BoolValue(c.DataLeakage), JavaAttacks: types.BoolValue(c.JavaAttacks),
				LocalFileInclusion: types.BoolValue(c.LocalFileInclusion), PhpInjection: types.BoolValue(c.PhpInjection), ProtocolAttacks: types.BoolValue(c.ProtocolAttacks),
				ProtocolEnforcement: types.BoolValue(c.ProtocolEnforcement), RemoteCodeExecution: types.BoolValue(c.RemoteCodeExecution), RemoteFileInclusion: types.BoolValue(c.RemoteFileInclusion),
				SessionFixation: types.BoolValue(c.SessionFixation), SQLInjection: types.BoolValue(c.SQLInjection), WebshellDetection: types.BoolValue(c.WebshellDetection),
			}
		}
		for _, re := range w.RuleExclusions {
			out.RuleExclusions = append(out.RuleExclusions, wafRuleExclusionModel{
				RuleIDs: sliceToStringList(ctx, re.RuleIDs, diags), Paths: sliceToStringList(ctx, re.Paths, diags), MatchType: types.StringValue(orPrefix(re.MatchType)),
			})
		}
		for _, te := range w.TargetExclusions {
			out.TargetExclusions = append(out.TargetExclusions, wafTargetExclusionModel{
				RuleIDs: sliceToStringList(ctx, te.RuleIDs, diags), Target: types.StringValue(te.Target), Name: types.StringValue(te.Name),
				Paths: sliceToStringList(ctx, te.Paths, diags), MatchType: types.StringValue(orPrefix(te.MatchType)),
			})
		}
		m.WAF = out
	} else {
		m.WAF = nil
	}

	if g := sec.GeoBlocking; g != nil {
		exceptions := sliceToStringList(ctx, g.ExceptionIPsOrCIDRs, diags)
		// An empty list in the configuration stays an empty list rather than null.
		if len(g.ExceptionIPsOrCIDRs) == 0 && m.GeoBlocking != nil &&
			!m.GeoBlocking.GeoExceptionIPsOrCIDRs.IsNull() && !m.GeoBlocking.GeoExceptionIPsOrCIDRs.IsUnknown() &&
			len(m.GeoBlocking.GeoExceptionIPsOrCIDRs.Elements()) == 0 {
			exceptions = types.ListValueMust(types.StringType, []attr.Value{})
		}
		m.GeoBlocking = &geoBlockingModel{Enabled: types.BoolValue(g.Enabled), Mode: types.StringValue(g.Mode), Countries: sliceToStringList(ctx, g.Countries, diags), GeoExceptionIPsOrCIDRs: exceptions}
	} else {
		m.GeoBlocking = nil
	}

	if b := sec.BotManagement; b != nil {
		m.BotManagement = &botManagementModel{
			Enabled: types.BoolValue(b.Enabled), Mode: types.StringValue(b.Mode), ChallengeMode: types.StringValue(b.ChallengeMode),
			WhitelistedAgents: sliceToStringList(ctx, b.WhitelistedAgents, diags), BlacklistedAgents: sliceToStringList(ctx, b.BlacklistedAgents, diags),
		}
	} else {
		m.BotManagement = nil
	}

	// The API always returns the server's CAPTCHA config, but the block is only
	// reflected into state when the configuration manages it; an omitted block
	// stays omitted so unmanaged server settings never surface as drift.
	if m.CAPTCHA != nil && sec.CAPTCHA != nil {
		m.CAPTCHA = &captchaModel{
			Enabled: types.BoolValue(sec.CAPTCHA.Enabled), EnabledRealms: sliceToStringList(ctx, sec.CAPTCHA.EnabledRealms, diags),
		}
	} else {
		m.CAPTCHA = nil
	}
}

func optionalInt64(v int64) types.Int64 {
	if v == 0 {
		return types.Int64Null()
	}
	return types.Int64Value(v)
}

// perIPRPMToModel maps the per-IP ceiling read from the API. The API leaves
// the field out when the limit is disabled, so a 0 set in the configuration
// is kept as 0 instead of becoming null.
func perIPRPMToModel(v *int64, prior *rateLimitingModel) types.Int64 {
	if v != nil && *v != 0 {
		return types.Int64Value(*v)
	}
	if prior != nil && !prior.PerIPRPM.IsNull() && !prior.PerIPRPM.IsUnknown() && prior.PerIPRPM.ValueInt64() == 0 {
		return types.Int64Value(0)
	}
	return types.Int64Null()
}

// trustedIPsToModel maps the trusted list read from the API. An empty list
// stays an empty set when the configuration declares one, and is null
// otherwise.
func trustedIPsToModel(ctx context.Context, trusted []string, prior *rateLimitingModel, diags *diag.Diagnostics) types.Set {
	if len(trusted) > 0 {
		v, d := types.SetValueFrom(ctx, types.StringType, trusted)
		diags.Append(d...)
		return v
	}
	if prior != nil && !prior.TrustedIPsOrCIDRs.IsNull() && !prior.TrustedIPsOrCIDRs.IsUnknown() && len(prior.TrustedIPsOrCIDRs.Elements()) == 0 {
		return types.SetValueMust(types.StringType, []attr.Value{})
	}
	return types.SetNull(types.StringType)
}

// loginProtectionToModel maps the Login protection block read from the API.
// When state already holds rate limiting, the block is only reflected into
// state if the configuration manages it, so a stored setting the configuration
// omits never surfaces as drift. With no prior rate limiting (an import) the
// stored block is read in full. Limits the
// server leaves out stay null.
func loginProtectionToModel(ctx context.Context, lp *skycloak.LoginProtection, prior *rateLimitingModel, diags *diag.Diagnostics) *loginProtectionModel {
	if lp == nil || (prior != nil && prior.LoginProtection == nil) {
		return nil
	}
	out := &loginProtectionModel{Enabled: types.BoolValue(lp.Enabled), FormRPM: types.Int64Null(), AuthorizationRPM: types.Int64Null()}
	if lp.FormRPM != nil {
		out.FormRPM = types.Int64Value(*lp.FormRPM)
	}
	if lp.AuthorizationRPM != nil {
		out.AuthorizationRPM = types.Int64Value(*lp.AuthorizationRPM)
	}
	prev := types.SetNull(types.StringType)
	if prior != nil {
		prev = prior.LoginProtection.ExcludedRealms
	}
	switch {
	case len(lp.ExcludedRealms) > 0:
		v, d := types.SetValueFrom(ctx, types.StringType, lp.ExcludedRealms)
		diags.Append(d...)
		out.ExcludedRealms = v
	case !prev.IsNull() && !prev.IsUnknown() && len(prev.Elements()) == 0:
		// An empty set in the configuration stays an empty set rather than null.
		out.ExcludedRealms = types.SetValueMust(types.StringType, []attr.Value{})
	default:
		out.ExcludedRealms = types.SetNull(types.StringType)
	}
	return out
}

// orPrefix reads an empty match type as the default, prefix.
func orPrefix(s string) string {
	if s == "" {
		return "prefix"
	}
	return s
}
