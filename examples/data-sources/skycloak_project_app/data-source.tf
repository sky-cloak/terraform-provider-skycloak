data "skycloak_project_app" "web" {
  project_id = "22222222-2222-4222-8222-222222222222"
  id         = "44444444-4444-4444-8444-444444444444"
}

output "client_id" {
  value = data.skycloak_project_app.web.client_id
}
