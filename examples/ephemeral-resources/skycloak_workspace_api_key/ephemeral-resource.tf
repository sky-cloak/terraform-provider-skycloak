# Issues a key for this run only. Its secret is not written to the plan or the
# state, and the key is revoked when the run ends.
ephemeral "skycloak_workspace_api_key" "deploy" {
  name       = "Deploy run"
  project_id = skycloak_project.production.id
  scopes     = ["projects:read"]
}

output "key_prefix" {
  value     = ephemeral.skycloak_workspace_api_key.deploy.prefix
  ephemeral = true
}
