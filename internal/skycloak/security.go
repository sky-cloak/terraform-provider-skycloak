package skycloak

import (
	"context"

	"github.com/sky-cloak/terraform-provider-skycloak/internal/apiclient"
)

// ClusterSecurity is the edge-security configuration for a cluster (IP access
// control, rate limiting, WAF, geo-blocking, bot management, CAPTCHA). A nil
// CAPTCHA leaves the server-side CAPTCHA config untouched on update.
type ClusterSecurity struct {
	IPAccessControl *IPAccessControl
	RateLimiting    *RateLimiting
	WAF             *WAF
	GeoBlocking     *GeoBlocking
	BotManagement   *BotManagement
	CAPTCHA         *CAPTCHA
}

// CAPTCHA toggles login-flow CAPTCHA challenges per realm. Domains are managed
// separately via the CAPTCHA domain endpoints.
type CAPTCHA struct {
	Enabled       bool
	EnabledRealms []string
}

// IPPathRule restricts a URL path to a set of IPs/CIDRs.
type IPPathRule struct {
	Path         string
	Description  string
	AllowedIPs   []string
	AllowedCIDRs []string
}

// IPAccessControl holds per-path IP allow rules, the stored deny list and the
// switch that turns both on.
type IPAccessControl struct {
	// Enabled is always set when read. On update a nil value keeps the stored
	// switch; the API reads an absent value as off, so the stored value is sent
	// explicitly rather than left out.
	Enabled   *bool
	PathRules []IPPathRule
	// DenyIPsOrCIDRs is the list blocked on every path. On update a nil value
	// keeps the stored list; a non-nil value replaces it, and an empty one
	// clears it.
	DenyIPsOrCIDRs []string
}

// EndpointLimit caps requests-per-minute on a path.
type EndpointLimit struct {
	Path  string
	RPM   int64
	Scope string
}

// RateLimiting configures request-rate ceilings.
type RateLimiting struct {
	Enabled   bool
	GlobalRPM int64
	// PerIPRPM is nil when unset. A pointer to 0 means the per-IP limit is
	// disabled explicitly.
	PerIPRPM       *int64
	EndpointLimits []EndpointLimit

	// TrustedIPsOrCIDRs is nil when the list is not managed: the stored list is
	// then left as it is. An empty slice clears it.
	TrustedIPsOrCIDRs []string

	// LoginProtection is nil when the block is not managed: the stored setting
	// is then left as it is.
	LoginProtection *LoginProtection
}

// LoginProtection holds the per-client-IP limits on the sign-in forms and the
// authorization endpoint. A nil limit leaves the server default in place.
type LoginProtection struct {
	Enabled          bool
	FormRPM          *int64
	AuthorizationRPM *int64
	// ExcludedRealms is nil when unset; an empty slice clears the list.
	ExcludedRealms []string
}

// WAFCategories toggles OWASP CRS rule categories (used when preset is custom).
type WAFCategories struct {
	CrossSiteScripting  bool
	DataLeakage         bool
	JavaAttacks         bool
	LocalFileInclusion  bool
	PhpInjection        bool
	ProtocolAttacks     bool
	ProtocolEnforcement bool
	RemoteCodeExecution bool
	RemoteFileInclusion bool
	SessionFixation     bool
	SQLInjection        bool
	WebshellDetection   bool
}

// WAFRuleExclusion disables specific CRS rules, optionally scoped to paths.
type WAFRuleExclusion struct {
	RuleIDs   []string
	Paths     []string
	MatchType string
}

// WAFTargetExclusion removes CRS rules from one named parameter, cookie or
// header, optionally scoped to paths.
type WAFTargetExclusion struct {
	RuleIDs   []string
	Target    string
	Name      string
	Paths     []string
	MatchType string
}

// WAF configures the web application firewall.
type WAF struct {
	Enabled        bool
	Mode           string
	Preset         string
	ParanoiaLevel  int64
	Categories     *WAFCategories
	ExclusionPaths []string
	// ExclusionPathMatchType is "prefix" or "pattern"; empty means prefix.
	ExclusionPathMatchType string
	RuleExclusions         []WAFRuleExclusion
	TargetExclusions       []WAFTargetExclusion
}

// GeoBlocking restricts access by country.
type GeoBlocking struct {
	Enabled   bool
	Mode      string
	Countries []string
	// ExceptionIPsOrCIDRs skip only the country check.
	ExceptionIPsOrCIDRs []string
}

// BotManagement configures bot detection and challenges.
type BotManagement struct {
	Enabled           bool
	Mode              string
	ChallengeMode     string
	WhitelistedAgents []string
	BlacklistedAgents []string
}

func derefIntStar(p *int) int64 {
	if p == nil {
		return 0
	}
	return int64(*p)
}

func derefSlice(p *[]string) []string {
	if p == nil {
		return nil
	}
	return *p
}

func securityFromAPI(c *apiclient.ClusterSecurityConfig) *ClusterSecurity {
	out := &ClusterSecurity{}
	if c.IpAccessControl != nil {
		enabled := c.IpAccessControl.Enabled != nil && *c.IpAccessControl.Enabled
		ipc := &IPAccessControl{Enabled: &enabled, DenyIPsOrCIDRs: derefSlice(c.IpAccessControl.DenyIpsOrCidrs)}
		for _, r := range c.IpAccessControl.PathRules {
			ipc.PathRules = append(ipc.PathRules, IPPathRule{
				Path: r.Path, Description: strDerefPtr(r.Description),
				AllowedIPs: derefSlice(r.AllowedIps), AllowedCIDRs: derefSlice(r.AllowedCidrs),
			})
		}
		out.IPAccessControl = ipc
	}
	if c.RateLimiting != nil {
		rl := &RateLimiting{Enabled: c.RateLimiting.Enabled, GlobalRPM: derefIntStar(c.RateLimiting.GlobalRpm)}
		if c.RateLimiting.PerIpRpm != nil {
			p := int64(*c.RateLimiting.PerIpRpm)
			rl.PerIPRPM = &p
		}
		if c.RateLimiting.EndpointLimits != nil {
			for _, e := range *c.RateLimiting.EndpointLimits {
				rl.EndpointLimits = append(rl.EndpointLimits, EndpointLimit{Path: e.Path, RPM: int64(e.Rpm), Scope: endpointScopeFromAPI(e.Scope)})
			}
		}
		rl.TrustedIPsOrCIDRs = derefSlice(c.RateLimiting.TrustedIpsOrCidrs)
		if lp := c.RateLimiting.LoginProtection; lp != nil {
			lpOut := &LoginProtection{Enabled: lp.Enabled, ExcludedRealms: derefSlice(lp.ExcludedRealms)}
			if lp.FormRpm != nil {
				v := int64(*lp.FormRpm)
				lpOut.FormRPM = &v
			}
			if lp.AuthorizationRpm != nil {
				v := int64(*lp.AuthorizationRpm)
				lpOut.AuthorizationRPM = &v
			}
			rl.LoginProtection = lpOut
		}
		out.RateLimiting = rl
	}
	if c.Waf != nil {
		w := &WAF{Enabled: c.Waf.Enabled, Mode: string(c.Waf.Mode), Preset: string(c.Waf.Preset), ParanoiaLevel: int64(c.Waf.ParanoiaLevel)}
		if cat := c.Waf.EnabledCategories; cat != nil {
			w.Categories = &WAFCategories{
				CrossSiteScripting: cat.CrossSiteScripting, DataLeakage: cat.DataLeakage, JavaAttacks: cat.JavaAttacks,
				LocalFileInclusion: cat.LocalFileInclusion, PhpInjection: cat.PhpInjection, ProtocolAttacks: cat.ProtocolAttacks,
				ProtocolEnforcement: cat.ProtocolEnforcement, RemoteCodeExecution: cat.RemoteCodeExecution, RemoteFileInclusion: cat.RemoteFileInclusion,
				SessionFixation: cat.SessionFixation, SQLInjection: cat.SqlInjection, WebshellDetection: cat.WebshellDetection,
			}
		}
		if ex := c.Waf.Exclusions; ex != nil {
			w.ExclusionPaths = derefSlice(ex.Paths)
			w.ExclusionPathMatchType = matchTypeString(ex.PathMatchType)
			if ex.Rules != nil {
				for _, re := range *ex.Rules {
					w.RuleExclusions = append(w.RuleExclusions, WAFRuleExclusion{RuleIDs: re.RuleIds, Paths: derefSlice(re.Paths), MatchType: matchTypeString(re.MatchType)})
				}
			}
			if ex.Targets != nil {
				for _, te := range *ex.Targets {
					w.TargetExclusions = append(w.TargetExclusions, WAFTargetExclusion{
						RuleIDs: te.RuleIds, Target: string(te.Target), Name: te.Name,
						Paths: derefSlice(te.Paths), MatchType: matchTypeString(te.MatchType),
					})
				}
			}
		}
		out.WAF = w
	}
	if c.GeoBlocking != nil {
		out.GeoBlocking = &GeoBlocking{Enabled: c.GeoBlocking.Enabled, Mode: string(c.GeoBlocking.Mode), Countries: c.GeoBlocking.Countries, ExceptionIPsOrCIDRs: derefSlice(c.GeoBlocking.GeoExceptionIpsOrCidrs)}
	}
	if c.BotManagement != nil {
		out.BotManagement = &BotManagement{
			Enabled: c.BotManagement.Enabled, Mode: string(c.BotManagement.Mode), ChallengeMode: string(c.BotManagement.ChallengeMode),
			WhitelistedAgents: derefSlice(c.BotManagement.WhitelistedAgents), BlacklistedAgents: derefSlice(c.BotManagement.BlacklistedAgents),
		}
	}
	if c.Captcha != nil {
		out.CAPTCHA = &CAPTCHA{Enabled: c.Captcha.Enabled, EnabledRealms: derefSlice(c.Captcha.EnabledRealms)}
	}
	return out
}

// applyToAPI overlays the managed sections onto an existing API config,
// leaving any field this facade does not manage (e.g. captcha) untouched.
//
// stored is the IP access control section as it was before the update; its
// switch and deny list carry over when the desired state does not set them.
func (s *ClusterSecurity) applyToAPI(c *apiclient.ClusterSecurityConfig, stored *apiclient.IPAccessControlConfig) {
	if s.IPAccessControl != nil || stored != nil {
		desired := s.IPAccessControl
		if desired == nil {
			desired = &IPAccessControl{}
		}
		rules := make([]apiclient.IPPathRule, 0, len(desired.PathRules))
		for _, r := range desired.PathRules {
			rule := apiclient.IPPathRule{Path: r.Path}
			rule.Description = strPtr(r.Description)
			if len(r.AllowedIPs) > 0 {
				ips := r.AllowedIPs
				rule.AllowedIps = &ips
			}
			if len(r.AllowedCIDRs) > 0 {
				cidrs := r.AllowedCIDRs
				rule.AllowedCidrs = &cidrs
			}
			rules = append(rules, rule)
		}
		ip := &apiclient.IPAccessControlConfig{PathRules: rules}
		enabled := stored != nil && stored.Enabled != nil && *stored.Enabled
		switch {
		case desired.Enabled != nil:
			enabled = *desired.Enabled
		case len(desired.PathRules) > 0:
			// Path rules only take effect while the switch is on.
			enabled = true
		}
		ip.Enabled = &enabled
		if desired.DenyIPsOrCIDRs != nil {
			deny := desired.DenyIPsOrCIDRs
			ip.DenyIpsOrCidrs = &deny
		} else if stored != nil {
			ip.DenyIpsOrCidrs = stored.DenyIpsOrCidrs
		}
		c.IpAccessControl = ip
	}
	if s.RateLimiting != nil {
		rl := &apiclient.RateLimitingConfig{Enabled: s.RateLimiting.Enabled}
		if s.RateLimiting.GlobalRPM > 0 {
			g := int(s.RateLimiting.GlobalRPM)
			rl.GlobalRpm = &g
		}
		if s.RateLimiting.PerIPRPM != nil {
			p := int(*s.RateLimiting.PerIPRPM)
			rl.PerIpRpm = &p
		}
		if len(s.RateLimiting.EndpointLimits) > 0 {
			lims := make([]apiclient.EndpointRateLimit, 0, len(s.RateLimiting.EndpointLimits))
			for _, e := range s.RateLimiting.EndpointLimits {
				lim := apiclient.EndpointRateLimit{Path: e.Path, Rpm: int(e.RPM)}
				if e.Scope != "" {
					scope := apiclient.EndpointRateLimitScope(e.Scope)
					lim.Scope = &scope
				}
				lims = append(lims, lim)
			}
			rl.EndpointLimits = &lims
		}
		if s.RateLimiting.TrustedIPsOrCIDRs != nil {
			trusted := s.RateLimiting.TrustedIPsOrCIDRs
			rl.TrustedIpsOrCidrs = &trusted
		}
		if lp := s.RateLimiting.LoginProtection; lp != nil {
			cfg := &apiclient.LoginProtectionConfig{Enabled: lp.Enabled}
			if lp.FormRPM != nil {
				v := int(*lp.FormRPM)
				cfg.FormRpm = &v
			}
			if lp.AuthorizationRPM != nil {
				v := int(*lp.AuthorizationRPM)
				cfg.AuthorizationRpm = &v
			}
			if lp.ExcludedRealms != nil {
				realms := lp.ExcludedRealms
				cfg.ExcludedRealms = &realms
			}
			rl.LoginProtection = cfg
		}
		c.RateLimiting = rl
	}
	if s.WAF != nil {
		w := &apiclient.WAFConfig{Enabled: s.WAF.Enabled, Mode: apiclient.SecurityMode(s.WAF.Mode), Preset: apiclient.WAFPreset(s.WAF.Preset), ParanoiaLevel: int(s.WAF.ParanoiaLevel)}
		if cat := s.WAF.Categories; cat != nil {
			w.EnabledCategories = &apiclient.WAFCategories{
				CrossSiteScripting: cat.CrossSiteScripting, DataLeakage: cat.DataLeakage, JavaAttacks: cat.JavaAttacks,
				LocalFileInclusion: cat.LocalFileInclusion, PhpInjection: cat.PhpInjection, ProtocolAttacks: cat.ProtocolAttacks,
				ProtocolEnforcement: cat.ProtocolEnforcement, RemoteCodeExecution: cat.RemoteCodeExecution, RemoteFileInclusion: cat.RemoteFileInclusion,
				SessionFixation: cat.SessionFixation, SqlInjection: cat.SQLInjection, WebshellDetection: cat.WebshellDetection,
			}
		}
		ex := &apiclient.WAFExclusions{}
		if len(s.WAF.ExclusionPaths) > 0 {
			p := s.WAF.ExclusionPaths
			ex.Paths = &p
		}
		ex.PathMatchType = matchTypePtr(s.WAF.ExclusionPathMatchType)
		if len(s.WAF.RuleExclusions) > 0 {
			rules := make([]apiclient.WAFRuleExclusion, 0, len(s.WAF.RuleExclusions))
			for _, re := range s.WAF.RuleExclusions {
				rule := apiclient.WAFRuleExclusion{RuleIds: re.RuleIDs, MatchType: matchTypePtr(re.MatchType)}
				if len(re.Paths) > 0 {
					p := re.Paths
					rule.Paths = &p
				}
				rules = append(rules, rule)
			}
			ex.Rules = &rules
		}
		// The list is always sent: an empty list clears stored target
		// exclusions, while leaving it out would keep them.
		targets := make([]apiclient.WAFTargetExclusion, 0, len(s.WAF.TargetExclusions))
		for _, te := range s.WAF.TargetExclusions {
			t := apiclient.WAFTargetExclusion{
				RuleIds: te.RuleIDs, Target: apiclient.WAFExclusionTarget(te.Target), Name: te.Name,
				MatchType: matchTypePtr(te.MatchType),
			}
			if len(te.Paths) > 0 {
				p := te.Paths
				t.Paths = &p
			}
			targets = append(targets, t)
		}
		ex.Targets = &targets
		w.Exclusions = ex
		c.Waf = w
	}
	if s.GeoBlocking != nil {
		exceptions := append([]string{}, s.GeoBlocking.ExceptionIPsOrCIDRs...)
		c.GeoBlocking = &apiclient.GeoBlockingConfig{Enabled: s.GeoBlocking.Enabled, Mode: apiclient.GeoBlockingMode(s.GeoBlocking.Mode), Countries: s.GeoBlocking.Countries, GeoExceptionIpsOrCidrs: &exceptions}
	}
	if s.BotManagement != nil {
		b := &apiclient.BotManagementConfig{Enabled: s.BotManagement.Enabled, Mode: apiclient.SecurityMode(s.BotManagement.Mode), ChallengeMode: apiclient.BotChallengeMode(s.BotManagement.ChallengeMode)}
		if len(s.BotManagement.WhitelistedAgents) > 0 {
			w := s.BotManagement.WhitelistedAgents
			b.WhitelistedAgents = &w
		}
		if len(s.BotManagement.BlacklistedAgents) > 0 {
			bl := s.BotManagement.BlacklistedAgents
			b.BlacklistedAgents = &bl
		}
		c.BotManagement = b
	}
	if s.CAPTCHA != nil {
		cc := &apiclient.CAPTCHAConfig{Enabled: s.CAPTCHA.Enabled}
		if len(s.CAPTCHA.EnabledRealms) > 0 {
			realms := s.CAPTCHA.EnabledRealms
			cc.EnabledRealms = &realms
		}
		c.Captcha = cc
	}
}

// GetClusterSecurity returns a cluster's edge-security configuration.
func (c *Client) GetClusterSecurity(ctx context.Context, clusterID string) (*ClusterSecurity, error) {
	resp, err := c.gen.GetClusterSecurityWithResponse(ctx, cid(clusterID), &apiclient.GetClusterSecurityParams{APIVersion: c.ver()})
	if err != nil {
		return nil, err
	}
	if resp.JSON200 == nil {
		return nil, statusError(resp.HTTPResponse, resp.Body)
	}
	return securityFromAPI(resp.JSON200), nil
}

// UpdateClusterSecurity overlays the managed sections onto the cluster's current
// security config (preserving CAPTCHA and any unmanaged fields) and saves it.
func (c *Client) UpdateClusterSecurity(ctx context.Context, clusterID string, sec *ClusterSecurity) (*ClusterSecurity, error) {
	cur, err := c.gen.GetClusterSecurityWithResponse(ctx, cid(clusterID), &apiclient.GetClusterSecurityParams{APIVersion: c.ver()})
	if err != nil {
		return nil, err
	}
	body := apiclient.ClusterSecurityConfig{}
	if cur.JSON200 != nil {
		body = *cur.JSON200
	}
	// Clear the sections this facade manages, then re-apply from the desired
	// state. CAPTCHA is cleared only when managed (sec.CAPTCHA set); otherwise
	// the server value is preserved.
	stored := body.IpAccessControl
	body.IpAccessControl, body.RateLimiting, body.Waf, body.GeoBlocking, body.BotManagement = nil, nil, nil, nil, nil
	if sec.CAPTCHA != nil {
		body.Captcha = nil
	}
	sec.applyToAPI(&body, stored)

	resp, err := c.gen.UpdateClusterSecurityWithResponse(ctx, cid(clusterID), &apiclient.UpdateClusterSecurityParams{APIVersion: c.ver()}, apiclient.UpdateClusterSecurityJSONRequestBody(body))
	if err != nil {
		return nil, err
	}
	if resp.JSON200 == nil {
		return nil, statusError(resp.HTTPResponse, resp.Body)
	}
	return securityFromAPI(resp.JSON200), nil
}

// endpointScopeFromAPI reads an endpoint limit scope; a limit stored without
// one counts per client IP.
func endpointScopeFromAPI(s *apiclient.EndpointRateLimitScope) string {
	if s == nil || *s == "" {
		return string(apiclient.PerIp)
	}
	return string(*s)
}

func matchTypeString(m *apiclient.WAFPathMatchType) string {
	if m == nil || *m == "" {
		return "prefix"
	}
	return string(*m)
}

func matchTypePtr(s string) *apiclient.WAFPathMatchType {
	if s == "" {
		return nil
	}
	m := apiclient.WAFPathMatchType(s)
	return &m
}
