resource "skycloak_cluster" "production" {
  name     = "production"
  type     = "keycloak"
  size     = "small"
  version  = "26.1"
  # One of us (US East), us-west (US West), ca, eu, au.
  location = "eu"

  # Optional: a site of the location, such as one with Azure private link.
  # Leave it out for the location's default site. Changing it replaces the cluster.
  # site = "azure-north-europe"
}

output "cluster_url" {
  value = skycloak_cluster.production.url
}

# Take a cluster to a later version, one version at a time. With the default
# timing, apply waits until the cluster runs the target.
resource "skycloak_cluster" "staging" {
  name     = "staging"
  type     = "keycloak"
  size     = "small"
  location = "eu"

  # Use target_version instead of version.
  target_version = "26.3.0"

  # "now" (default) starts each step as soon as the previous one is complete.
  # "maintenance_window" runs one step per maintenance window and apply
  # returns once the path is accepted.
  upgrade_timing = "now"

  # How long apply waits with timing "now". Defaults to 1h.
  upgrade_timeout = "2h"

  # Accept breaking changes and major version jumps on the path.
  # upgrade_force = true
}

output "staging_running_version" {
  value = skycloak_cluster.staging.running_version
}
