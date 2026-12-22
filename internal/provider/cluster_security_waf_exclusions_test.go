package provider

import (
	"fmt"
	"testing"

	testresource "github.com/hashicorp/terraform-plugin-testing/helper/resource"
)

// TestAccClusterSecurityWAFExclusions sets pattern paths and per-target
// exclusions on a pre-provisioned cluster, changes and clears them, and
// imports the stored values.
func TestAccClusterSecurityWAFExclusions(t *testing.T) {
	testAccPreCheck(t)
	clusterID := testAccClusterID(t)
	config := func(waf string) string {
		return fmt.Sprintf(`
resource "skycloak_cluster_security" "test" {
  cluster_id = %q
  waf = {
    enabled        = true
    mode           = "detect"
    preset         = "full_crs"
    paranoia_level = 1
%s
  }
}`, clusterID, waf)
	}
	const res = "skycloak_cluster_security.test"
	testresource.Test(t, testresource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []testresource.TestStep{
			{
				Config: config(`
    exclusion_paths           = ["/realms/*/protocol/openid-connect/auth"]
    exclusion_path_match_type = "pattern"
    rule_exclusions = [{
      rule_ids = ["942100"]
      paths    = ["/realms"]
    }]
    target_exclusions = [{
      rule_ids = ["931100", "931120"]
      target   = "ARGS"
      name     = "redirect_uri"
      paths    = ["/realms/*/protocol/openid-connect/token"]
    }]`),
				Check: testresource.ComposeAggregateTestCheckFunc(
					testresource.TestCheckResourceAttr(res, "waf.exclusion_path_match_type", "pattern"),
					testresource.TestCheckResourceAttr(res, "waf.rule_exclusions.0.match_type", "prefix"),
					testresource.TestCheckResourceAttr(res, "waf.target_exclusions.#", "1"),
					testresource.TestCheckResourceAttr(res, "waf.target_exclusions.0.target", "ARGS"),
					testresource.TestCheckResourceAttr(res, "waf.target_exclusions.0.name", "redirect_uri"),
					testresource.TestCheckResourceAttr(res, "waf.target_exclusions.0.match_type", "prefix"),
					testresource.TestCheckResourceAttr(res, "waf.target_exclusions.0.rule_ids.#", "2"),
				),
			},
			{ResourceName: res, ImportState: true, ImportStateId: clusterID, ImportStateVerify: true, ImportStateVerifyIdentifierAttribute: "cluster_id"},
			{
				Config: config(`
    exclusion_paths           = ["/realms/*/protocol/openid-connect/auth"]
    exclusion_path_match_type = "pattern"
    rule_exclusions = [{
      rule_ids = ["942100"]
      paths    = ["/realms"]
    }]
    target_exclusions = [{
      rule_ids   = ["942540"]
      target     = "REQUEST_COOKIES"
      name       = "session"
      match_type = "pattern"
      paths      = ["/app/*"]
    }]`),
				Check: testresource.ComposeAggregateTestCheckFunc(
					testresource.TestCheckResourceAttr(res, "waf.exclusion_paths.#", "1"),
					testresource.TestCheckResourceAttr(res, "waf.exclusion_path_match_type", "pattern"),
					testresource.TestCheckResourceAttr(res, "waf.rule_exclusions.#", "1"),
					testresource.TestCheckResourceAttr(res, "waf.target_exclusions.#", "1"),
					testresource.TestCheckResourceAttr(res, "waf.target_exclusions.0.target", "REQUEST_COOKIES"),
					testresource.TestCheckResourceAttr(res, "waf.target_exclusions.0.match_type", "pattern"),
				),
			},
			{
				Config: config(""),
				Check: testresource.ComposeAggregateTestCheckFunc(
					testresource.TestCheckNoResourceAttr(res, "waf.exclusion_paths.#"),
					testresource.TestCheckNoResourceAttr(res, "waf.rule_exclusions.#"),
					testresource.TestCheckNoResourceAttr(res, "waf.target_exclusions.#"),
					testresource.TestCheckResourceAttr(res, "waf.exclusion_path_match_type", "prefix"),
				),
			},
		},
	})
}
