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
