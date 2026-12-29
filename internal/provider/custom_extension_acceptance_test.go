package provider

import (
	"archive/zip"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-testing/helper/acctest"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"

	"github.com/sky-cloak/terraform-provider-skycloak/internal/skycloak"
)

// testAccExtensionJar writes a JAR that holds a manifest and no providers, so a
// cluster can load it without changing how it behaves.
func testAccExtensionJar(t *testing.T, version string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "tf-acc-extension-"+version+".jar")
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

// testAccWaitFor polls until done reports true, and fails after timeout.
func testAccWaitFor(t *testing.T, what string, timeout time.Duration, done func(context.Context) (bool, error)) {
	t.Helper()
	interval := 15 * time.Second
	if activeFakeAPI != nil {
		interval = 10 * time.Millisecond
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	for {
		ok, err := done(ctx)
		if ok {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("timed out waiting for %s (last error: %v)", what, err)
		case <-time.After(interval):
		}
	}
}

// testAccRemoveLeftoverExtension deletes the extension called name if a failed
// run left it behind. An extension cannot be deleted while a cluster still
// lists it, so the delete is retried.
func testAccRemoveLeftoverExtension(t *testing.T, name string) {
	t.Helper()
	client := testAccClient()
	testAccWaitFor(t, "extension "+name+" to be deleted", 30*time.Minute, func(ctx context.Context) (bool, error) {
		extensions, err := client.ListExtensions(ctx)
		if err != nil {
			return false, err
		}
		for _, e := range extensions {
			if e.Name != name {
				continue
			}
			if err := client.DeleteExtension(ctx, e.ID); err != nil && !skycloak.IsNotFound(err) {
				return false, err
			}
		}
		return true, nil
	})
}

// TestAccCustomExtensionLifecycle uploads an extension and waits for its scan,
// installs it on a cluster, publishes a new version in place, uninstalls it and
// deletes it. It creates its own cluster and destroys it at the end.
func TestAccCustomExtensionLifecycle(t *testing.T) {
	testAccPreCheck(t)
	if activeFakeAPI != nil {
		t.Cleanup(activeFakeAPI.reset)
	}
	name := "tf-acc-ext-" + acctest.RandStringFromCharSet(8, acctest.CharSetAlphaNum)
	first, second := testAccExtensionJar(t, "1.0.0"), testAccExtensionJar(t, "1.1.0")

	cluster := fmt.Sprintf(`
resource "skycloak_cluster" "test" {
  name     = %q
  type     = "keycloak"
  size     = "small"
  version  = "26.1"
  location = "eu"
}
`, name)
	extension := func(jar, version string) string {
		return fmt.Sprintf(`
resource "skycloak_custom_extension" "test" {
  jar              = %q
  name             = %q
  keycloak_version = "26"
  version          = %q
  parameter_type   = "env"
  wait_for         = "scan"
}
`, jar, name, version)
	}
	install := `
resource "skycloak_cluster_extension" "test" {
  cluster_id   = skycloak_cluster.test.id
  extension_id = skycloak_custom_extension.test.id
}
`

	const addr = "skycloak_custom_extension.test"
	const installAddr = "skycloak_cluster_extension.test"
	var clusterID, extensionID string

	resource.Test(t, resource.TestCase{
		PreCheck: func() {
			// Registered here so that it runs only when the test does.
			t.Cleanup(func() { testAccRemoveLeftoverExtension(t, name) })
		},
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy: func(*terraform.State) error {
			client := testAccClient()
			testAccWaitFor(t, "cluster "+name+" to be deleted", 30*time.Minute, func(ctx context.Context) (bool, error) {
				_, err := client.GetCluster(ctx, clusterID)
				return skycloak.IsNotFound(err), err
			})
			return nil
		},
		Steps: []resource.TestStep{
			{
				Config: cluster + extension(first, "1.0.0") + install,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(addr, "scan_status", "ready"),
					resource.TestCheckResourceAttr(addr, "latest_available_version", "1.0.0"),
					resource.TestCheckResourceAttr(installAddr, "installed_version", "1.0.0"),
					func(s *terraform.State) error {
						installed := s.RootModule().Resources[installAddr]
						if installed == nil {
							return fmt.Errorf("%s is not in state", installAddr)
						}
						clusterID = installed.Primary.Attributes["cluster_id"]
						extensionID = installed.Primary.Attributes["extension_id"]
						return nil
					},
				),
			},
			{
				Config: cluster + extension(second, "1.1.0") + install,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction(addr, plancheck.ResourceActionUpdate),
						plancheck.ExpectResourceAction(installAddr, plancheck.ResourceActionNoop),
					},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(addr, "scan_status", "ready"),
					resource.TestCheckResourceAttr(addr, "latest_available_version", "1.1.0"),
					resource.TestCheckResourceAttr(addr, "available_versions.#", "2"),
					resource.TestCheckResourceAttr(addr, "available_versions.1.version", "1.0.0"),
				),
			},
			{
				ResourceName:            addr,
				ImportState:             true,
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"jar", "content_sha256", "wait_for", "keycloak_version", "version"},
			},
			{
				Config: cluster + extension(second, "1.1.0"),
			},
			{
				// The cluster lists an uninstalled extension until its rollout
				// ends, and the API refuses to delete the extension until then.
				PreConfig: func() {
					client := testAccClient()
					testAccWaitFor(t, "the extension to leave the cluster", 30*time.Minute, func(ctx context.Context) (bool, error) {
						_, err := client.GetClusterExtension(ctx, clusterID, extensionID)
						return skycloak.IsNotFound(err), err
					})
				},
				Config: cluster,
				Check: func(*terraform.State) error {
					_, err := testAccClient().GetExtension(context.Background(), extensionID)
					if !skycloak.IsNotFound(err) {
						return fmt.Errorf("extension %s still exists: %v", extensionID, err)
					}
					return nil
				},
			},
		},
	})
}
