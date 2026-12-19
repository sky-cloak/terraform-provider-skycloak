package provider

import (
	"context"
	"fmt"
	"os"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"

	"github.com/sky-cloak/terraform-provider-skycloak/internal/skycloak"
)

// testAccExtensionID is an extension that installs without parameters on the
// acceptance cluster. Skipped when none is configured.
func testAccExtensionID(t *testing.T) string {
	t.Helper()
	id := os.Getenv("SKYCLOAK_ACCEPTANCE_EXTENSION_ID")
	if id == "" {
		t.Skip("SKYCLOAK_ACCEPTANCE_EXTENSION_ID not set; skipping extension acceptance test")
	}
	return id
}

// TestAccClusterExtensionResource installs an extension on a real dev cluster
// with wait_for = "active", imports it and destroys it, so the wait logic and
// the request and response shapes meet the real API, not only the spec-checked
// fake the unit tests use. Needs SKYCLOAK_ACCEPTANCE_CLUSTER_ID and
// SKYCLOAK_ACCEPTANCE_EXTENSION_ID.
func TestAccClusterExtensionResource(t *testing.T) {
	clusterID, extensionID := testAccClusterID(t), testAccExtensionID(t)
	config := fmt.Sprintf(`
resource "skycloak_cluster_extension" "test" {
  cluster_id   = %q
  extension_id = %q
  wait_for     = "active"
}
`, clusterID, extensionID)
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy: func(*terraform.State) error {
			_, err := testAccClient().GetClusterExtension(context.Background(), clusterID, extensionID)
			if err == nil {
				return fmt.Errorf("extension %s is still installed on cluster %s", extensionID, clusterID)
			}
			if !skycloak.IsNotFound(err) {
				return fmt.Errorf("checking extension %s: %w", extensionID, err)
			}
			return nil
		},
		Steps: []resource.TestStep{
			{
				Config: config,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(clusterExtensionAddr, "status", "active"),
					resource.TestCheckResourceAttr(clusterExtensionAddr, "wait_for", "active"),
					resource.TestCheckResourceAttrSet(clusterExtensionAddr, "installed_version"),
				),
			},
			{Config: config, PlanOnly: true},
			{
				ResourceName:            clusterExtensionAddr,
				ImportState:             true,
				ImportStateId:           clusterID + "/" + extensionID,
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"parameters", "version", "wait_for"},
			},
		},
	})
}
