# Set platform_api_key, or the SKYCLOAK_PLATFORM_API_KEY environment variable,
# in the provider block.
resource "skycloak_project" "production" {
  display_name = "Production"
  environment  = "production"
  region       = "eu"
}

# A confidential app keeps a client secret.
resource "skycloak_project_app" "web" {
  project_id    = skycloak_project.production.id
  name          = "Web"
  client_type   = "confidential"
  grant_types   = ["authorization_code", "refresh_token"]
  redirect_uris = ["https://app.example.com/callback"]

  post_logout_redirect_uris = ["https://app.example.com"]
  require_par               = true
}

# A public app, such as a single-page or mobile app, has no secret.
resource "skycloak_project_app" "spa" {
  project_id    = skycloak_project.production.id
  name          = "Single-page app"
  client_type   = "public"
  grant_types   = ["authorization_code"]
  redirect_uris = ["https://spa.example.com/callback"]
}

output "client_id" {
  value = skycloak_project_app.web.client_id
}

output "client_secret" {
  value     = skycloak_project_app.web.client_secret
  sensitive = true
}
