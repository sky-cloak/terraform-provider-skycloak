# Set platform_api_key, or the SKYCLOAK_PLATFORM_API_KEY environment variable,
# in the provider block.
resource "skycloak_project" "production" {
  display_name = "Production"
  environment  = "production"
  region       = "eu"
}

# Destroying a project is refused until deletion protection is turned off and
# the change is applied.
resource "skycloak_project" "scratch" {
  display_name        = "Scratch"
  region              = "us"
  deletion_protection = false
}

output "sign_in_address" {
  value = skycloak_project.production.address
}

output "issuer" {
  value = skycloak_project.production.issuer
}
