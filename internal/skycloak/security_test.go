package skycloak

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func TestClusterSecurityGetUpdate(t *testing.T) {
	path := "/clusters/" + cuid + "/security"
	// Existing config has a captcha block that must survive the update.
	current := `{"captcha":{"enabled":true},"ip_access_control":{"path_rules":[{"path":"/admin","allowed_ips":["1.2.3.4"]}]}}`
	var putBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != path {
			http.NotFound(w, r)
			return
		}
		switch r.Method {
		case http.MethodGet:
			writeJSON(w, 200, current)
		case http.MethodPut, http.MethodPatch:
			raw, _ := io.ReadAll(r.Body)
			putBody = string(raw)
			writeJSON(w, 200, putBody)
		}
	}))
	defer srv.Close()

	c := newTestClient(srv.URL)
	got, err := c.GetClusterSecurity(context.Background(), cuid)
	if err != nil || got.IPAccessControl == nil || len(got.IPAccessControl.PathRules) != 1 {
		t.Fatalf("GetClusterSecurity: %+v, %v", got, err)
	}

	_, err = c.UpdateClusterSecurity(context.Background(), cuid, &ClusterSecurity{
		WAF:          &WAF{Enabled: true, Mode: "block", Preset: "owasp_top_10", ParanoiaLevel: 1},
		GeoBlocking:  &GeoBlocking{Enabled: true, Mode: "blocklist", Countries: []string{"RU", "KP"}},
		RateLimiting: &RateLimiting{Enabled: true, GlobalRPM: 6000},
	})
	if err != nil {
		t.Fatalf("UpdateClusterSecurity: %v", err)
	}
	// CAPTCHA must be preserved, and the new WAF/geo/rate config must be present.
	if !strings.Contains(putBody, `"captcha"`) {
		t.Fatalf("update body dropped captcha: %s", putBody)
	}
	if !strings.Contains(putBody, `"waf"`) || !strings.Contains(putBody, `"geo_blocking"`) {
		t.Fatalf("update body missing managed sections: %s", putBody)
	}
	// The old ip_access_control should have been cleared (not in the new desired state).
	if strings.Contains(putBody, `"/admin"`) {
		t.Fatalf("update body retained a stale ip rule: %s", putBody)
	}
}

func TestClusterSecurityManagedCAPTCHA(t *testing.T) {
	path := "/clusters/" + cuid + "/security"
	current := `{"captcha":{"enabled":true,"enabled_realms":["old"]},"waf":{"enabled":true,"mode":"block","preset":"custom","paranoia_level":1}}`
	var putBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != path {
			http.NotFound(w, r)
			return
		}
		switch r.Method {
		case http.MethodGet:
			writeJSON(w, 200, current)
		case http.MethodPut, http.MethodPatch:
			raw, _ := io.ReadAll(r.Body)
			putBody = string(raw)
			writeJSON(w, 200, putBody)
		}
	}))
	defer srv.Close()

	c := newTestClient(srv.URL)
	got, err := c.GetClusterSecurity(context.Background(), cuid)
	if err != nil || got.CAPTCHA == nil || !got.CAPTCHA.Enabled || got.CAPTCHA.EnabledRealms[0] != "old" {
		t.Fatalf("GetClusterSecurity captcha: %+v, %v", got, err)
	}

	// Managed block replaces the server captcha config instead of preserving it.
	_, err = c.UpdateClusterSecurity(context.Background(), cuid, &ClusterSecurity{
		CAPTCHA: &CAPTCHA{Enabled: false, EnabledRealms: []string{"customers"}},
	})
	if err != nil {
		t.Fatalf("UpdateClusterSecurity: %v", err)
	}
	if !strings.Contains(putBody, `"enabled_realms":["customers"]`) || strings.Contains(putBody, `"old"`) {
		t.Fatalf("managed captcha not applied: %s", putBody)
	}
}

func TestClusterSecurityGeoExceptionList(t *testing.T) {
	const cuid = "11111111-1111-4111-8111-111111111111"
	var putBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			writeJSON(w, 200, `{"geo_blocking":{"enabled":true,"mode":"allowlist","countries":["US"],"geo_exception_ips_or_cidrs":["192.0.2.1","198.51.100.0/24"]}}`)
		default:
			raw, _ := io.ReadAll(r.Body)
			putBody = string(raw)
			writeJSON(w, 200, putBody)
		}
	}))
	defer srv.Close()

	c := newTestClient(srv.URL)
	got, err := c.GetClusterSecurity(context.Background(), cuid)
	if err != nil || got.GeoBlocking == nil {
		t.Fatalf("GetClusterSecurity: %+v, %v", got, err)
	}
	if want := []string{"192.0.2.1", "198.51.100.0/24"}; !reflect.DeepEqual(got.GeoBlocking.ExceptionIPsOrCIDRs, want) {
		t.Fatalf("exception list = %v, want %v", got.GeoBlocking.ExceptionIPsOrCIDRs, want)
	}

	_, err = c.UpdateClusterSecurity(context.Background(), cuid, &ClusterSecurity{
		GeoBlocking: &GeoBlocking{Enabled: true, Mode: "allowlist", Countries: []string{"US"}, ExceptionIPsOrCIDRs: []string{"203.0.113.10", "2001:db8::/48"}},
	})
	if err != nil {
		t.Fatalf("UpdateClusterSecurity: %v", err)
	}
	if !strings.Contains(putBody, `"geo_exception_ips_or_cidrs":["203.0.113.10","2001:db8::/48"]`) {
		t.Fatalf("update body missing the exception list: %s", putBody)
	}

	// A configuration without the list sends an empty one, which clears it.
	_, err = c.UpdateClusterSecurity(context.Background(), cuid, &ClusterSecurity{
		GeoBlocking: &GeoBlocking{Enabled: true, Mode: "allowlist", Countries: []string{"US"}},
	})
	if err != nil {
		t.Fatalf("UpdateClusterSecurity: %v", err)
	}
	if !strings.Contains(putBody, `"geo_exception_ips_or_cidrs":[]`) {
		t.Fatalf("update body does not clear the exception list: %s", putBody)
	}
}

func TestClusterSecurityRateLimitingScopeAndZeroPerIP(t *testing.T) {
	path := "/clusters/" + cuid + "/security"
	var putBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != path {
			http.NotFound(w, r)
			return
		}
		switch r.Method {
		case http.MethodGet:
			writeJSON(w, 200, `{"rate_limiting":{"enabled":true,"endpoint_limits":[{"path":"/a","rpm":10},{"path":"/b","rpm":20,"scope":"shared"}]}}`)
		case http.MethodPut, http.MethodPatch:
			raw, _ := io.ReadAll(r.Body)
			putBody = string(raw)
			writeJSON(w, 200, putBody)
		}
	}))
	defer srv.Close()

	c := newTestClient(srv.URL)
	got, err := c.GetClusterSecurity(context.Background(), cuid)
	if err != nil {
		t.Fatalf("GetClusterSecurity: %v", err)
	}
	lims := got.RateLimiting.EndpointLimits
	if len(lims) != 2 || lims[0].Scope != "per_ip" || lims[1].Scope != "shared" {
		t.Fatalf("scopes: %+v", lims)
	}
	if got.RateLimiting.PerIPRPM != nil {
		t.Fatalf("absent per_ip_rpm should read as nil, got %d", *got.RateLimiting.PerIPRPM)
	}

	zero := int64(0)
	_, err = c.UpdateClusterSecurity(context.Background(), cuid, &ClusterSecurity{
		RateLimiting: &RateLimiting{
			Enabled: true, PerIPRPM: &zero,
			EndpointLimits: []EndpointLimit{{Path: "/a", RPM: 10, Scope: "shared"}, {Path: "/b", RPM: 20}},
		},
	})
	if err != nil {
		t.Fatalf("UpdateClusterSecurity: %v", err)
	}
	if !strings.Contains(putBody, `"per_ip_rpm":0`) {
		t.Fatalf("per_ip_rpm 0 was not sent as 0: %s", putBody)
	}
	if !strings.Contains(putBody, `"scope":"shared"`) {
		t.Fatalf("scope was not sent: %s", putBody)
	}
}

func TestClusterSecurityOmitsUnsetPerIP(t *testing.T) {
	body := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			writeJSON(w, 200, `{}`)
		default:
			raw, _ := io.ReadAll(r.Body)
			body = string(raw)
			writeJSON(w, 200, body)
		}
	}))
	defer srv.Close()
	c := newTestClient(srv.URL)
	if _, err := c.UpdateClusterSecurity(context.Background(), cuid, &ClusterSecurity{RateLimiting: &RateLimiting{Enabled: true}}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(body, "per_ip_rpm") {
		t.Fatalf("unset per_ip_rpm must be left out: %s", body)
	}
}

func TestClusterSecurityIPAccessEnabledAndDenyList(t *testing.T) {
	const cuid = "11111111-1111-4111-8111-111111111111"
	cases := []struct {
		name    string
		current string
		desired *IPAccessControl
		want    []string
		notWant []string
	}{
		{
			name:    "unset switch keeps stored on",
			current: `{"ip_access_control":{"enabled":true,"path_rules":[],"deny_ips_or_cidrs":["192.0.2.10","198.51.100.0/24"]}}`,
			desired: &IPAccessControl{PathRules: []IPPathRule{{Path: "/admin", AllowedCIDRs: []string{"203.0.113.0/24"}}}},
			want:    []string{`"enabled":true`, `"deny_ips_or_cidrs":["192.0.2.10","198.51.100.0/24"]`, `"/admin"`},
		},
		{
			name:    "unset switch keeps stored off and sends it",
			current: `{"ip_access_control":{"enabled":false,"path_rules":[],"deny_ips_or_cidrs":["2001:db8::/32"]}}`,
			desired: &IPAccessControl{},
			want:    []string{`"enabled":false`, `"deny_ips_or_cidrs":["2001:db8::/32"]`},
		},
		{
			name:    "rules with an unset switch and stored off send on",
			current: `{"ip_access_control":{"enabled":false,"path_rules":[],"deny_ips_or_cidrs":["192.0.2.10"]}}`,
			desired: &IPAccessControl{PathRules: []IPPathRule{{Path: "/admin", AllowedIPs: []string{"203.0.113.5"}}}},
			want:    []string{`"enabled":true`, `"/admin"`, `"deny_ips_or_cidrs":["192.0.2.10"]`},
		},
		{
			name:    "destroy body turns the switch off and keeps the deny list",
			current: `{"ip_access_control":{"enabled":true,"path_rules":[{"path":"/admin"}],"deny_ips_or_cidrs":["198.51.100.0/24"]}}`,
			desired: &IPAccessControl{Enabled: boolPtr(false)},
			want:    []string{`"enabled":false`, `"path_rules":[]`, `"deny_ips_or_cidrs":["198.51.100.0/24"]`},
		},
		{
			name:    "stored value absent is sent as off",
			current: `{"ip_access_control":{"path_rules":[]}}`,
			desired: &IPAccessControl{},
			want:    []string{`"enabled":false`},
			notWant: []string{"deny_ips_or_cidrs"},
		},
		{
			name:    "set switch wins and the deny list is kept",
			current: `{"ip_access_control":{"enabled":true,"path_rules":[],"deny_ips_or_cidrs":["192.0.2.10"]}}`,
			desired: &IPAccessControl{Enabled: boolPtr(false)},
			want:    []string{`"enabled":false`, `"deny_ips_or_cidrs":["192.0.2.10"]`},
		},
		{
			name:    "a given deny list replaces the stored one",
			current: `{"ip_access_control":{"enabled":true,"path_rules":[],"deny_ips_or_cidrs":["192.0.2.10"]}}`,
			desired: &IPAccessControl{DenyIPsOrCIDRs: []string{"198.51.100.0/24", "2001:db8::/32"}},
			want:    []string{`"enabled":true`, `"deny_ips_or_cidrs":["198.51.100.0/24","2001:db8::/32"]`},
			notWant: []string{"192.0.2.10"},
		},
		{
			name:    "an empty deny list is sent as [] and clears the stored one",
			current: `{"ip_access_control":{"enabled":true,"path_rules":[],"deny_ips_or_cidrs":["192.0.2.10"]}}`,
			desired: &IPAccessControl{DenyIPsOrCIDRs: []string{}},
			want:    []string{`"deny_ips_or_cidrs":[]`},
			notWant: []string{"192.0.2.10"},
		},
		{
			name:    "no desired section still carries the stored switch and list",
			current: `{"ip_access_control":{"enabled":true,"path_rules":[],"deny_ips_or_cidrs":["192.0.2.10"]}}`,
			want:    []string{`"enabled":true`, `"deny_ips_or_cidrs":["192.0.2.10"]`},
		},
		{
			name:    "no stored section and no desired section sends none",
			current: `{}`,
			notWant: []string{"ip_access_control"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var putBody string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					writeJSON(w, 200, tc.current)
					return
				}
				raw, _ := io.ReadAll(r.Body)
				putBody = string(raw)
				writeJSON(w, 200, putBody)
			}))
			defer srv.Close()

			_, err := newTestClient(srv.URL).UpdateClusterSecurity(context.Background(), cuid, &ClusterSecurity{IPAccessControl: tc.desired})
			if err != nil {
				t.Fatalf("UpdateClusterSecurity: %v", err)
			}
			for _, w := range tc.want {
				if !strings.Contains(putBody, w) {
					t.Errorf("body missing %s: %s", w, putBody)
				}
			}
			for _, w := range tc.notWant {
				if strings.Contains(putBody, w) {
					t.Errorf("body has %s: %s", w, putBody)
				}
			}
		})
	}
}

func TestClusterSecurityReadsIPAccessEnabledAndDenyList(t *testing.T) {
	const cuid = "11111111-1111-4111-8111-111111111111"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, 200, `{"ip_access_control":{"enabled":true,"path_rules":[],"deny_ips_or_cidrs":["192.0.2.10"]}}`)
	}))
	defer srv.Close()
	got, err := newTestClient(srv.URL).GetClusterSecurity(context.Background(), cuid)
	if err != nil || got.IPAccessControl == nil {
		t.Fatalf("GetClusterSecurity: %+v, %v", got, err)
	}
	if got.IPAccessControl.Enabled == nil || !*got.IPAccessControl.Enabled {
		t.Fatalf("enabled = %v", got.IPAccessControl.Enabled)
	}
	if want := []string{"192.0.2.10"}; !reflect.DeepEqual(got.IPAccessControl.DenyIPsOrCIDRs, want) {
		t.Fatalf("deny list = %v, want %v", got.IPAccessControl.DenyIPsOrCIDRs, want)
	}
}

func boolPtr(b bool) *bool { return &b }

func TestClusterSecurityLoginProtection(t *testing.T) {
	body := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			writeJSON(w, 200, `{"rate_limiting":{"enabled":true,"login_protection":{"enabled":true,"form_rpm":20,"excluded_realms":["internal"]}}}`)
		default:
			raw, _ := io.ReadAll(r.Body)
			body = string(raw)
			writeJSON(w, 200, body)
		}
	}))
	defer srv.Close()
	c := newTestClient(srv.URL)

	got, err := c.GetClusterSecurity(context.Background(), cuid)
	if err != nil {
		t.Fatal(err)
	}
	lp := got.RateLimiting.LoginProtection
	if lp == nil || !lp.Enabled || lp.FormRPM == nil || *lp.FormRPM != 20 || lp.AuthorizationRPM != nil {
		t.Fatalf("read login protection: %+v", lp)
	}
	if len(lp.ExcludedRealms) != 1 || lp.ExcludedRealms[0] != "internal" {
		t.Fatalf("excluded realms: %v", lp.ExcludedRealms)
	}

	form, auth := int64(30), int64(200)
	_, err = c.UpdateClusterSecurity(context.Background(), cuid, &ClusterSecurity{RateLimiting: &RateLimiting{
		Enabled:         true,
		LoginProtection: &LoginProtection{Enabled: true, FormRPM: &form, AuthorizationRPM: &auth, ExcludedRealms: []string{}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"login_protection":{`, `"form_rpm":30`, `"authorization_rpm":200`, `"excluded_realms":[]`} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %s in %s", want, body)
		}
	}

	_, err = c.UpdateClusterSecurity(context.Background(), cuid, &ClusterSecurity{RateLimiting: &RateLimiting{Enabled: true}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(body, "login_protection") {
		t.Fatalf("an unmanaged block must be left out: %s", body)
	}
}

func TestClusterSecurityWAFPatternAndTargetExclusions(t *testing.T) {
	body := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			writeJSON(w, 200, `{"waf":{"enabled":true,"mode":"block","preset":"full_crs","paranoia_level":2,"exclusions":{"paths":["/realms/*/protocol/openid-connect/auth"],"path_match_type":"pattern","rules":[{"rule_ids":["942100"],"paths":["/a"]}],"targets":[{"rule_ids":["931100"],"target":"ARGS","name":"redirect_uri","paths":["/realms/*/protocol/openid-connect/token"],"match_type":"pattern"}]}}}`)
		default:
			raw, _ := io.ReadAll(r.Body)
			body = string(raw)
			writeJSON(w, 200, body)
		}
	}))
	defer srv.Close()
	c := newTestClient(srv.URL)

	got, err := c.GetClusterSecurity(context.Background(), cuid)
	if err != nil {
		t.Fatal(err)
	}
	w := got.WAF
	if w.ExclusionPathMatchType != "pattern" {
		t.Fatalf("path match type: %q", w.ExclusionPathMatchType)
	}
	if len(w.RuleExclusions) != 1 || w.RuleExclusions[0].MatchType != "prefix" {
		t.Fatalf("a rule exclusion without a match type reads as prefix: %+v", w.RuleExclusions)
	}
	want := WAFTargetExclusion{RuleIDs: []string{"931100"}, Target: "ARGS", Name: "redirect_uri", Paths: []string{"/realms/*/protocol/openid-connect/token"}, MatchType: "pattern"}
	if len(w.TargetExclusions) != 1 || !reflect.DeepEqual(w.TargetExclusions[0], want) {
		t.Fatalf("target exclusions: %+v", w.TargetExclusions)
	}

	_, err = c.UpdateClusterSecurity(context.Background(), cuid, &ClusterSecurity{WAF: &WAF{
		Enabled: true, Mode: "block", Preset: "full_crs", ParanoiaLevel: 1,
		ExclusionPaths: []string{"/x/*"}, ExclusionPathMatchType: "pattern",
		TargetExclusions: []WAFTargetExclusion{want},
	}})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{`"path_match_type":"pattern"`, `"target":"ARGS"`, `"name":"redirect_uri"`, `"match_type":"pattern"`, `"rule_ids":["931100"]`} {
		if !strings.Contains(body, s) {
			t.Fatalf("missing %s in %s", s, body)
		}
	}

	_, err = c.UpdateClusterSecurity(context.Background(), cuid, &ClusterSecurity{WAF: &WAF{Enabled: true, Mode: "block", Preset: "full_crs", ParanoiaLevel: 1}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body, `"targets":[]`) {
		t.Fatalf("no target exclusions must be sent as an empty list so stored ones are cleared: %s", body)
	}
}

func TestClusterSecurityTrustedIPs(t *testing.T) {
	body := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			writeJSON(w, 200, `{"rate_limiting":{"enabled":true,"trusted_ips_or_cidrs":["192.0.2.10","198.51.100.0/24"]}}`)
		default:
			raw, _ := io.ReadAll(r.Body)
			body = string(raw)
			writeJSON(w, 200, body)
		}
	}))
	defer srv.Close()
	c := newTestClient(srv.URL)

	got, err := c.GetClusterSecurity(context.Background(), cuid)
	if err != nil {
		t.Fatal(err)
	}
	if tr := got.RateLimiting.TrustedIPsOrCIDRs; len(tr) != 2 || tr[0] != "192.0.2.10" || tr[1] != "198.51.100.0/24" {
		t.Fatalf("trusted list: %v", tr)
	}

	_, err = c.UpdateClusterSecurity(context.Background(), cuid, &ClusterSecurity{RateLimiting: &RateLimiting{Enabled: true, TrustedIPsOrCIDRs: []string{"203.0.113.5"}}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body, `"trusted_ips_or_cidrs":["203.0.113.5"]`) {
		t.Fatalf("missing trusted list in %s", body)
	}

	_, err = c.UpdateClusterSecurity(context.Background(), cuid, &ClusterSecurity{RateLimiting: &RateLimiting{Enabled: true, TrustedIPsOrCIDRs: []string{}}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body, `"trusted_ips_or_cidrs":[]`) {
		t.Fatalf("an empty list must be sent to clear it: %s", body)
	}

	_, err = c.UpdateClusterSecurity(context.Background(), cuid, &ClusterSecurity{RateLimiting: &RateLimiting{Enabled: true}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(body, "trusted_ips_or_cidrs") {
		t.Fatalf("an unmanaged list must be left out: %s", body)
	}
}
