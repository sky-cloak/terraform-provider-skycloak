# Set platform_api_key, or the SKYCLOAK_PLATFORM_API_KEY environment variable,
# in the provider block.
resource "skycloak_workspace_api_key" "ci" {
  name       = "CI pipeline"
  project_id = skycloak_project.production.id
  scopes     = ["projects:read", "apps:read"]
  expires_at = "2027-12-31T00:00:00Z"
}

# Any change to a key replaces it: the old key is revoked and the new one gets
# a new secret. The secret is known only when the key is created.
output "ci_key_secret" {
  value     = skycloak_workspace_api_key.ci.secret
  sensitive = true
}
