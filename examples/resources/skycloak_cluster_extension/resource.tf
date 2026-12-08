# Look up a marketplace extension by name.
data "skycloak_extensions" "all" {}

locals {
  magic_link_id = one([for e in data.skycloak_extensions.all.extensions : e.id if e.name == "Magic Link"])
}

resource "skycloak_cluster_extension" "magic_link" {
  cluster_id   = skycloak_cluster.production.id
  extension_id = local.magic_link_id

  # Wait until the extension is active, and on destroy until it is removed.
  wait_for = "active"

  # Optional. Changing version upgrades the installed extension in place. The
  # Skycloak API only upgrades to the extension's latest available version, so
  # any other value is refused at plan time. Leave it out to never upgrade.
  # version = "1.2.0"

  parameters = {
    sender_email = "no-reply@example.com"
  }
}
