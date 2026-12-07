data "skycloak_workspace_api_key" "ci" {
  id = "33333333-3333-4333-8333-333333333333"
}

output "ci_key_prefix" {
  value = data.skycloak_workspace_api_key.ci.prefix
}
