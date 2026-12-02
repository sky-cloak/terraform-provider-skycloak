package provider

import (
	"fmt"
	"os"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
)

// previousReleaseVersion is a released provider version that only has api_key.
const previousReleaseVersion = "0.9.1"

// TestAccAPIKeyOnlyUpgradePlansNoChanges covers upgrades from releases that
// only had api_key: a managed resource is created with the previous release,
// then the same configuration, which sets that one provider argument and none
// of the Platform ones, plans no changes with this build.
func TestAccAPIKeyOnlyUpgradePlansNoChanges(t *testing.T) {
	t.Setenv("SKYCLOAK_PLATFORM_API_KEY", "")
	t.Setenv("SKYCLOAK_PLATFORM_ENDPOINT", "")
	clusterID := testAccClusterID(t)
	hostname := testAccVerifiedDomain(t, clusterID)
	config := fmt.Sprintf(`
provider "skycloak" {
  api_key = %q
}

resource "skycloak_captcha_domain" "test" {
  cluster_id = %q
  hostname   = %q
}
`, os.Getenv("SKYCLOAK_API_KEY"), clusterID, hostname)

	resource.Test(t, resource.TestCase{
		PreCheck: func() { testAccPreCheck(t) },
		Steps: []resource.TestStep{
			{
				ExternalProviders: map[string]resource.ExternalProvider{
					"skycloak": {Source: "sky-cloak/skycloak", VersionConstraint: previousReleaseVersion},
				},
				Config: config,
				Check:  resource.TestCheckResourceAttr("skycloak_captcha_domain.test", "hostname", hostname),
			},
			{
				ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
				Config:                   config,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
			},
		},
	})
}
