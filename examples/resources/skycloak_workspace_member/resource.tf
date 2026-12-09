# Set platform_api_key, or the SKYCLOAK_PLATFORM_API_KEY environment variable,
# in the provider block. The key needs the members:read and members:write
# scopes, and members:manage_owners to make or change an owner.
#
# The person must already be a member of the workspace: invite them in the
# console first. Applying adopts the existing member and sets the role.
resource "skycloak_workspace_member" "ada" {
  workspace_id = "11111111-1111-4111-8111-111111111111"
  email        = "ada@example.com"
  role         = "admin"
}

# A member can be limited to one project of the workspace.
resource "skycloak_workspace_member" "contractor" {
  workspace_id = "11111111-1111-4111-8111-111111111111"
  email        = "contractor@example.com"
  role         = "member"
  project_id   = skycloak_project.production.id
}
