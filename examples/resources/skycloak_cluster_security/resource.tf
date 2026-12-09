resource "skycloak_cluster_security" "production" {
  cluster_id = skycloak_cluster.production.id

  # Turns the path rules below on. Leave it out to keep the stored value; path
  # rules with it left out turn it on, and `false` with path rules is rejected
  # at plan time.
  ip_access_control_enabled = true

  # Lock the admin console down to the office network.
  ip_access_control = [
    {
      path          = "/admin"
      description   = "Office network only"
      allowed_cidrs = ["203.0.113.0/24"]
    },
  ]

  # Addresses blocked on every path. The list only applies while
  # ip_access_control_enabled is true. It is managed in full: a deny list stored
  # outside Terraform is cleared on the next apply unless it is declared here,
  # and removing the attribute clears it.
  deny_ips_or_cidrs = ["192.0.2.10", "198.51.100.0/24", "2001:db8::/32"]

  rate_limiting = {
    enabled    = true
    global_rpm = 60000
    per_ip_rpm = 600

    endpoint_limits = [
      {
        path  = "/realms/acme/login-actions/authenticate"
        rpm   = 120
        scope = "per_ip"
      },
    ]

    trusted_ips_or_cidrs = ["192.0.2.10", "198.51.100.0/24"]

    login_protection = {
      enabled           = true
      form_rpm          = 20
      authorization_rpm = 120
      excluded_realms   = ["internal"]
    }
  }

  waf = {
    enabled        = true
    mode           = "block"
    preset         = "owasp_top_10"
    paranoia_level = 1

    # In a pattern, * matches exactly one path segment.
    exclusion_paths           = ["/realms/*/protocol/openid-connect/auth"]
    exclusion_path_match_type = "pattern"

    # Switch rules off for one named parameter only.
    target_exclusions = [
      {
        rule_ids = ["931100", "931120"]
        target   = "ARGS"
        name     = "redirect_uri"
        paths    = ["/realms/*/protocol/openid-connect/token"]
      },
    ]
  }

  geo_blocking = {
    enabled   = true
    mode      = "blocklist"
    countries = ["KP", "RU"]

    # Addresses that skip only the country check; every other check still applies.
    geo_exception_ips_or_cidrs = ["192.0.2.10", "198.51.100.0/24", "2001:db8::/48"]
  }

  bot_management = {
    enabled        = true
    mode           = "block"
    challenge_mode = "javascript"
  }
}
