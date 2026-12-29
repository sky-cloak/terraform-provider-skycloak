# Look up an extension by name.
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

  # Write-only (Terraform 1.11 or later): sent with the install, never stored in
  # the state. Change parameters_wo_version to reinstall with new values.
  # Declare var.sender_password with ephemeral = true: the value of a normal
  # input variable is still written to a saved plan file.
  parameters_wo = {
    sender_email    = "no-reply@example.com"
    sender_password = var.sender_password
  }
  parameters_wo_version = 1
}
