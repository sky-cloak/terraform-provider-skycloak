package provider

import (
	"archive/zip"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-testing/helper/acctest"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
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
			// The removal restarts the cluster that later tests share.
			return testAccWaitForClusterID(clusterID)
		},
		Steps: []resource.TestStep{
			{
				Config: config,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(clusterExtensionAddr, "status", "active"),
					resource.TestCheckResourceAttr(clusterExtensionAddr, "wait_for", "active"),
					resource.TestCheckResourceAttrSet(clusterExtensionAddr, "installed_version"),
					func(*terraform.State) error { return testAccWaitForClusterID(clusterID) },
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

// testAccPollInterval is how often the lifecycle test reads the API while it
// waits for a scan or a cluster.
var testAccPollInterval = 10 * time.Second

// testAccPoll calls check until it reports done, fails, or timeout passes.
func testAccPoll(timeout time.Duration, what string, check func() (bool, error)) error {
	deadline := time.Now().Add(timeout)
	for {
		done, err := check()
		if err != nil || done {
			return err
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out waiting for %s", what)
		}
		time.Sleep(testAccPollInterval)
	}
}

// testAccWaitForScan waits for the malware scan of the uploaded extension: the
// API refuses to install or upgrade to a JAR that has not passed it.
func testAccWaitForScan(state *terraform.State) error {
	id := state.RootModule().Resources["skycloak_custom_extension.test"].Primary.ID
	return testAccPoll(15*time.Minute, "the scan of extension "+id, func() (bool, error) {
		ext, err := testAccClient().GetExtension(context.Background(), id)
		if err != nil {
			return false, err
		}
		if ext.ScanStatus == "rejected" || ext.ScanStatus == "failed" {
			return false, fmt.Errorf("the scan of extension %s ended with status %s", id, ext.ScanStatus)
		}
		return ext.ScanStatus == "ready", nil
	})
}

// testAccWaitForCluster waits until the cluster is available again after a
// change to its extensions, which the API requires before the next one.
func testAccWaitForCluster(state *terraform.State) error {
	return testAccWaitForClusterID(state.RootModule().Resources["skycloak_cluster.test"].Primary.ID)
}

// testAccWaitForClusterID is testAccWaitForCluster for a cluster the test does
// not manage.
func testAccWaitForClusterID(id string) error {
	return testAccPoll(30*time.Minute, "cluster "+id+" to be available", func() (bool, error) {
		cluster, err := testAccClient().GetCluster(context.Background(), id)
		if err != nil {
			return false, err
		}
		return cluster.Status == "available", nil
	})
}

// testAccNewestClusterVersion is the newest version offered for new clusters.
func testAccNewestClusterVersion(t *testing.T) string {
	t.Helper()
	versions, err := testAccClient().ClusterTypeVersions(context.Background(), "keycloak")
	if err != nil {
		t.Fatalf("list cluster versions: %v", err)
	}
	parts := func(v string) []int {
		var out []int
		for _, p := range strings.Split(v, ".") {
			n, _ := strconv.Atoi(p)
			out = append(out, n)
		}
		return out
	}
	newest := ""
	for _, v := range versions {
		if v.Active && (newest == "" || slices.Compare(parts(v.Version), parts(newest)) > 0) {
			newest = v.Version
		}
	}
	if newest == "" {
		t.Fatal("no active cluster version")
	}
	return newest
}

// testAccExtensionJAR writes a JAR that holds a manifest and no providers, so
// that it installs on any cluster without changing how it behaves.
func testAccExtensionJAR(t *testing.T, dir, version string) string {
	t.Helper()
	path := filepath.Join(dir, "tf-acc-extension-"+version+".jar")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	archive := zip.NewWriter(file)
	manifest, err := archive.Create("META-INF/MANIFEST.MF")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprintf(manifest, "Manifest-Version: 1.0\r\nImplementation-Version: %s\r\n\r\n", version); err != nil {
		t.Fatal(err)
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestAccClusterExtensionLifecycle runs a custom extension through its life on
// a cluster the test creates for itself: upload, scan, install, publish a new
// version, upgrade in place and remove. The cluster and the extension are
// destroyed at the end, also when a step fails.
func TestAccClusterExtensionLifecycle(t *testing.T) {
	if os.Getenv(resource.EnvTfAcc) == "" {
		t.Skip("TF_ACC not set; skipping acceptance test")
	}
	testAccPreCheck(t)

	clusterVersion := testAccNewestClusterVersion(t)
	major, _, _ := strings.Cut(clusterVersion, ".")
	name := "tf-acc-ext-" + acctest.RandStringFromCharSet(6, acctest.CharSetAlphaNum)
	dir := t.TempDir()
	first, second := testAccExtensionJAR(t, dir, "1.0.0"), testAccExtensionJAR(t, dir, "1.0.1")

	// config publishes version of the extension from jar, and installs
	// installed on the cluster unless it is empty.
	config := func(jar, version, installed string) string {
		out := fmt.Sprintf(`
resource "skycloak_cluster" "test" {
  name     = %[1]q
  type     = "keycloak"
  size     = "small"
  version  = %[2]q
  location = "eu"
}

resource "skycloak_custom_extension" "test" {
  name             = %[1]q
  jar              = %[3]q
  version          = %[4]q
  keycloak_version = %[5]q
  parameter_type   = "env"
}
`, name, clusterVersion, jar, version, major)
		if installed == "" {
			return out
		}
		return out + fmt.Sprintf(`
resource "skycloak_cluster_extension" "test" {
  cluster_id   = skycloak_cluster.test.id
  extension_id = skycloak_custom_extension.test.id
  version      = %q
  wait_for     = "active"
}
`, installed)
	}

	var clusterID, extensionID string
	installedOn := func(version string) resource.TestCheckFunc {
		return resource.ComposeTestCheckFunc(
			resource.TestCheckResourceAttr(clusterExtensionAddr, "status", "active"),
			resource.TestCheckResourceAttr(clusterExtensionAddr, "installed_version", version),
			testAccWaitForCluster,
		)
	}

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy: func(*terraform.State) error {
			// The IDs stay empty when the first apply fails before they are
			// read, so there is nothing to look up.
			if extensionID != "" {
				if _, err := testAccClient().GetExtension(context.Background(), extensionID); !skycloak.IsNotFound(err) {
					return fmt.Errorf("extension %s is still in the workspace (%v)", extensionID, err)
				}
			}
			if clusterID == "" {
				return nil
			}
			return testAccPoll(30*time.Minute, "cluster "+clusterID+" to be deleted", func() (bool, error) {
				_, err := testAccClient().GetCluster(context.Background(), clusterID)
				if skycloak.IsNotFound(err) {
					return true, nil
				}
				return false, err
			})
		},
		Steps: []resource.TestStep{
			{
				Config: config(first, "1.0.0", ""),
				Check: resource.ComposeTestCheckFunc(
					func(state *terraform.State) error {
						clusterID = state.RootModule().Resources["skycloak_cluster.test"].Primary.ID
						extensionID = state.RootModule().Resources["skycloak_custom_extension.test"].Primary.ID
						return nil
					},
					testAccWaitForScan,
				),
			},
			{
				Config: config(first, "1.0.0", "1.0.0"),
				Check:  installedOn("1.0.0"),
			},
			{
				// The new version is published in place; the install stays on
				// the old one. The upgrade needs a later apply, because it is
				// checked at plan time against what is already published.
				Config: config(second, "1.0.1", "1.0.0"),
				Check:  testAccWaitForScan,
			},
			{
				Config: config(second, "1.0.1", "1.0.1"),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(clusterExtensionAddr, plancheck.ResourceActionUpdate)},
				},
				Check: installedOn("1.0.1"),
			},
			{
				ResourceName: clusterExtensionAddr,
				ImportState:  true,
				ImportStateIdFunc: func(*terraform.State) (string, error) {
					return clusterID + "/" + extensionID, nil
				},
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"parameters", "version", "wait_for"},
			},
			{
				Config: config(second, "1.0.1", ""),
				Check: resource.ComposeTestCheckFunc(
					func(*terraform.State) error {
						_, err := testAccClient().GetClusterExtension(context.Background(), clusterID, extensionID)
						if !skycloak.IsNotFound(err) {
							return fmt.Errorf("extension %s is still installed on cluster %s (%v)", extensionID, clusterID, err)
						}
						return nil
					},
					testAccWaitForCluster,
				),
			},
		},
	})
}
