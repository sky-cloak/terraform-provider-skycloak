# Registers a confidential app for this run only. Its client secret is not
# written to the plan or the state, and the app is deleted when the run ends.
# Pass client_id and client_secret to a provider block or a write-only argument.
ephemeral "skycloak_project_app" "job" {
  project_id  = skycloak_project.production.id
  name        = "Deploy run"
  grant_types = ["client_credentials"]
}
