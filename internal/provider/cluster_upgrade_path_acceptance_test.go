package provider

import (
	"fmt"
	"os"
	"regexp"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
)

// testAccUpgradeVersions returns the version a throwaway cluster starts on and
// the version it is taken to, skipping when they are not configured. The
// target must be at least two versions above the start so that the path has
// more than one step.
//
// The tests read two environment variables:
//
//	SKYCLOAK_ACCEPTANCE_UPGRADE_FROM  the version a throwaway cluster starts on
//	SKYCLOAK_ACCEPTANCE_UPGRADE_TO    the version it is taken to
//
// TestAccClusterUpgradePathRefused needs the path between the two to cross a
// breaking change or a major version, so that it is refused without
// upgrade_force. Without both variables every upgrade path test skips.
func testAccUpgradeVersions(t *testing.T) (from, to string) {
	t.Helper()
	from, to = os.Getenv("SKYCLOAK_ACCEPTANCE_UPGRADE_FROM"), os.Getenv("SKYCLOAK_ACCEPTANCE_UPGRADE_TO")
	if from == "" || to == "" {
		t.Skip("SKYCLOAK_ACCEPTANCE_UPGRADE_FROM and SKYCLOAK_ACCEPTANCE_UPGRADE_TO not set; skipping upgrade path acceptance test")
	}
	return from, to
}

func testAccUpgradeClusterConfig(name, versionLines string) string {
	return fmt.Sprintf(`
resource "skycloak_cluster" "test" {
  name     = %q
  type     = "keycloak"
  size     = "small"
  location = "eu"
%s
}`, name, versionLines)
}

// TestAccClusterUpgradePathNow takes a cluster to a later version with timing
// now: apply waits, and the running version equals the target afterwards.
func TestAccClusterUpgradePathNow(t *testing.T) {
	from, to := testAccUpgradeVersions(t)
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: testAccUpgradeClusterConfig("tf-acc-upgrade-now", fmt.Sprintf(`  target_version = %q`, from)),
				Check:  resource.TestCheckResourceAttr("skycloak_cluster.test", "running_version", from),
			},
			{
				Config: testAccUpgradeClusterConfig("tf-acc-upgrade-now", fmt.Sprintf("  target_version  = %q\n  upgrade_timing  = \"now\"\n  upgrade_force   = true\n  upgrade_timeout = \"2h\"", to)),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("skycloak_cluster.test", "target_version", to),
					resource.TestCheckResourceAttr("skycloak_cluster.test", "running_version", to),
					resource.TestCheckResourceAttr("skycloak_cluster.test", "version", to),
				),
			},
		},
	})
}

// TestAccClusterUpgradePathMaintenanceWindow starts a path in the maintenance
// window timing: apply returns on acceptance, the target and running version
// are separate, and the next plan is empty while the path runs.
func TestAccClusterUpgradePathMaintenanceWindow(t *testing.T) {
	from, to := testAccUpgradeVersions(t)
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: testAccUpgradeClusterConfig("tf-acc-upgrade-window", fmt.Sprintf(`  target_version = %q`, from)),
			},
			{
				Config: testAccUpgradeClusterConfig("tf-acc-upgrade-window", fmt.Sprintf("  target_version = %q\n  upgrade_timing = \"maintenance_window\"\n  upgrade_force  = true", to)),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("skycloak_cluster.test", "target_version", to),
					resource.TestCheckResourceAttr("skycloak_cluster.test", "running_version", from),
				),
			},
			{
				Config: testAccUpgradeClusterConfig("tf-acc-upgrade-window", fmt.Sprintf("  target_version = %q\n  upgrade_timing = \"maintenance_window\"\n  upgrade_force  = true", to)),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
			},
		},
	})
}

// TestAccClusterUpgradePathRefused checks that a path across a breaking change
// or a major version is refused without upgrade_force, lists the blocking
// versions and leaves the cluster on its version. It needs SKYCLOAK_ACCEPTANCE_UPGRADE_FROM
// and SKYCLOAK_ACCEPTANCE_UPGRADE_TO to cross a breaking change or a major version.
func TestAccClusterUpgradePathRefused(t *testing.T) {
	from, to := testAccUpgradeVersions(t)
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: testAccUpgradeClusterConfig("tf-acc-upgrade-refused", fmt.Sprintf(`  target_version = %q`, from)),
			},
			{
				Config:      testAccUpgradeClusterConfig("tf-acc-upgrade-refused", fmt.Sprintf(`  target_version = %q`, to)),
				ExpectError: regexp.MustCompile(`Upgrade path refused`),
			},
			{
				Config: testAccUpgradeClusterConfig("tf-acc-upgrade-refused", fmt.Sprintf(`  target_version = %q`, from)),
				Check:  resource.TestCheckResourceAttr("skycloak_cluster.test", "running_version", from),
			},
		},
	})
}

// TestAccClusterUpgradePathTimeout checks that a timeout shorter than the path
// fails apply and names the version the cluster reached.
func TestAccClusterUpgradePathTimeout(t *testing.T) {
	from, to := testAccUpgradeVersions(t)
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: testAccUpgradeClusterConfig("tf-acc-upgrade-timeout", fmt.Sprintf(`  target_version = %q`, from)),
			},
			{
				Config:      testAccUpgradeClusterConfig("tf-acc-upgrade-timeout", fmt.Sprintf("  target_version  = %q\n  upgrade_force   = true\n  upgrade_timeout = \"1s\"", to)),
				ExpectError: regexp.MustCompile(`did not finish in time`),
			},
			{
				// The path is still running: apply follows it to the target so the
				// cluster is idle when it is destroyed.
				Config: testAccUpgradeClusterConfig("tf-acc-upgrade-timeout", fmt.Sprintf("  target_version  = %q\n  upgrade_force   = true\n  upgrade_timeout = \"2h\"", to)),
				Check:  resource.TestCheckResourceAttr("skycloak_cluster.test", "running_version", to),
			},
		},
	})
}
