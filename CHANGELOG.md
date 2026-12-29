# Changelog

All notable changes to this project are documented here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and the project adheres
to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Security
- Updated third-party dependencies to releases that carry security fixes, and regenerated the API clients with a newer generator.

### Added
- `skycloak_project_app` resource, data source and ephemeral resource for the Platform API. An app belongs to a project; `client_type` and `project_id` replace the app, everything else changes in place. The resource and the data source never hold the client secret; the ephemeral resource registers a confidential app for one run and hands over its secret without writing it to the plan or the state. `terraform import` takes `project_id/app_id`.
- `skycloak_custom_extension`: new computed attributes `latest_available_version` (the active version), `available_versions` (every published version, newest first, with the time each earlier one was replaced) and `scan_message` (why a scan was rejected or failed), refreshed on every read and on import. The new optional `wait_for` attribute is `none` (default) or `scan`; with `scan`, creating the extension or publishing a new version waits up to 15 minutes until the malware scan is `ready`, and a `rejected` or `failed` scan fails the apply with the scan message while the extension stays in state. Existing configurations plan no change.
- The target API version is named by the committed pin file `internal/apiclient/api-version.pin`. `make generate` checks it against the spec's `Versions` enum, which may hold several entries, and writes it as the default API version; it fails, naming the pin and the entries, when the pin is not in the enum, or when the file is missing, empty or holds more than one value. The default `api_version` does not change.
- `skycloak_cluster`: new optional `target_version` takes the cluster to a later Keycloak version one version at a time, running every version of the upgrade path in order. Use it instead of `version`, which is now optional too; exactly one of them is set, and existing configurations keep working. `upgrade_timing` is `now` (the default) or `maintenance_window`. With `now`, apply waits until the cluster runs the target, for at most `upgrade_timeout` (a duration, default `1h`). With `maintenance_window`, apply returns once the path is accepted, one step runs per maintenance window, and later plans show no change while it runs. `upgrade_force` accepts breaking changes and major version jumps; without it such a path is refused and the blocking versions are listed. It never overrides an incompatible extension or an inactive version. A failed or cancelled path, or a timeout, fails apply and names the version the cluster reached. The new computed `running_version` is the version the cluster runs, shown apart from the target. The path settings apply when `target_version` changes. A new cluster is created on its target version.
- `skycloak_cluster_security`: new optional `rate_limiting.trusted_ips_or_cidrs` set of IPv4 and IPv6 addresses and CIDRs, up to 20, whose requests skip every rate limit, including the cluster-wide ceiling. It is part of Advanced Rate Limiting. Omit it to leave the stored list as it is, set it to an empty set to clear it. It is read back on refresh and import. Entries that are invalid, IPv4 CIDRs wider than `/16`, IPv6 CIDRs wider than `/32`, IPv4-mapped IPv6 entries (such as `::ffff:192.0.2.1`), the same host or range listed twice, and lists of more than 20 entries fail at plan time. Trusted addresses skip rate limits only; IP access control and geo-blocking still apply to them.
- `skycloak_cluster_security`: WAF exclusions can match paths by pattern and can target one named parameter, cookie or header. `waf.exclusion_path_match_type` and the `match_type` of each `rule_exclusions` entry take `prefix` (the default, so existing exclusions behave as before) or `pattern`, where `*` matches exactly one path segment and the pattern must match the whole path. The new `waf.target_exclusions` list takes `rule_ids` (single numeric rule IDs), a `target` (`ARGS`, `ARGS_GET`, `ARGS_POST`, `REQUEST_COOKIES`, `REQUEST_COOKIES_NAMES` or `REQUEST_HEADERS`), a literal `name`, optional `paths` and an optional `match_type`. It is managed in full: removing it clears the stored exclusions. Both are read back on refresh and import. Planning rejects unknown targets, names outside the range of 1 to 500 characters and rule IDs that are not single numbers. In pattern mode, planning also rejects empty paths, paths without a leading `/`, invalid path characters, percent escapes and unsupported wildcards such as `?` and `**`.
- `skycloak_cluster_security`: new optional `rate_limiting.login_protection` block for Login protection, part of Advanced Rate Limiting. It takes `enabled`, optional `form_rpm` (per client IP, for each of the sign-in, sign-up and reset forms) and `authorization_rpm` (per client IP, for the authorization endpoint), and an optional `excluded_realms` set of realm names that are not counted. It is off until turned on and is enforced only while rate limiting is enabled. Omit the block to leave the stored setting as it is.
- `skycloak_workspace_member` resource for the Platform API. It takes `workspace_id`, `email`, `role` (`owner`, `admin` or `member`) and an optional `project_id`, and exposes `id`, `name` and `joined_at`. The person must already be a member of the workspace: creating the resource for any other email fails and asks for an invitation in the console first. For an email that is a member, it adopts that member and sets the declared role and project limit. A role or project limit changed outside Terraform shows on the next plan and is set back on apply. The API cannot lift a project limit, so removing `project_id` from a limited member fails with an explanation. Destroying the resource removes the member; a refusal for a missing scope or for the last owner is shown as an error. `terraform import` takes `<workspace_id>/<email>`. The Platform API key needs the `members:read` and `members:write` scopes, and `members:manage_owners` to make or change an owner.
- The Platform client has calls to list, update and remove workspace members, and the Platform API spec holds the three member scopes.
- `skycloak_cluster_security`: new optional top-level `deny_ips_or_cidrs` set of IPv4 and IPv6 addresses and CIDRs, up to 1000, blocked on every path of the cluster. It only applies while IP access control is enabled (see `ip_access_control_enabled`). The list is managed in full and is read back on refresh and import: a deny list stored outside Terraform is cleared on the next apply unless it is declared, and removing the attribute clears it. Entries that are invalid, `0.0.0.0/0`, `::/0`, IPv4 CIDRs wider than `/8`, IPv6 CIDRs wider than `/32`, IPv4-mapped IPv6 entries (such as `::ffff:192.0.2.1`) and lists of more than 1000 entries fail at plan time.
- `skycloak_cluster_security`: new optional, computed `ip_access_control_enabled` attribute for the switch that turns IP access control on. Leave it out to keep the stored value, which the provider now sends explicitly with every write; existing configurations plan no change. Configuring `ip_access_control` path rules with it left out plans it as `true`, and `false` together with path rules fails at plan time. Removing all path rules with it left out keeps IP access control on; set it to `false` to turn it off.
- `skycloak_cluster_extension`: new optional `wait_for` (`none`, the default, or `active`) and `version`. With `wait_for = "active"` the apply waits until the extension is `active` after an install or an upgrade, a `failed` status ends the wait with an error, and destroy waits until the extension is removed; the wait gives up after 30 minutes. A create that fails leaves the extension in state marked as tainted, so the next apply uninstalls and reinstalls it. Changing `version` upgrades the installed extension in place. The Skycloak API installs and upgrades only to the latest available version, so a different `version` is refused at plan time with an error naming it. An upgrade the API refuses because the extension is not `active` or cannot move to a newer version fails the apply and keeps the previous `version` in state, so the next plan retries it; an upgrade of an extension already on `version` is not an error. Changing `parameters` reinstalls the extension, and the reinstall is refused at plan time when `version` is set and is not the latest available version; whatever `wait_for` is, the new install starts only after an earlier removal finishes. On create, an installed version that is not `version` fails the apply (with `wait_for = "none"`, only when the API reports a different `available_version`). Every change of `version` is decided from a fresh read of the install, and the new `version` is saved only once the API confirms it: a version published after the plan is refused before anything is installed, an operation already in progress is waited for only with `wait_for = "active"` and when the API reports `version` as its `available_version`, and `version` is saved only once the wait sees it installed (the API reports no target for an operation in progress), a `failed` install is never taken as already on `version`, an upgrade refused with a 409 succeeds only when the extension is already `active` on `version` (the 409 is not retried), and an upgrade accepted towards another version fails the apply. A wait retries reads that fail on the network or with a 429 or a 5xx until it times out, and fails at once when the extension ends up active on a version that is neither the previous nor the requested one, or active again on the previous version after an operation. With `wait_for = "none"`, an upgrade that has already failed on the read after it was accepted keeps the previous `version`; a later failure is not retried. A known `version` is checked at plan time against what is already published, so publishing a new version of a custom extension and naming it in `version` take two applies. With `wait_for = "active"`, a change of `version` also waits for the cluster to be `available` again, since Skycloak reports the new version before the restart finishes; a cluster that ends up `failed`, `stopped` or `deleting`, or is still `degraded` when the wait gives up, fails the apply and keeps the previous `version`. An install or a removal does not wait for the cluster to be `available` again. An upgrade refused because the cluster is not `available` says so. Existing configurations plan no change.
- `skycloak_cluster_extension`: new write-only `parameters_wo` map and `parameters_wo_version` number (Terraform 1.11 or later). The values in `parameters_wo` are sent with the install and never stored in the plan or the state; change `parameters_wo_version` to reinstall the extension with the current values, since Terraform cannot see a change to write-only values. `parameters_wo` and `parameters_wo_version` require each other and conflict with `parameters`. `parameters` is deprecated because its values are stored in the state, and will be removed in 2.0.0; it keeps working, and existing configurations plan no change.
- `skycloak_cluster_security`: endpoint limits have a new optional `scope` attribute, `per_ip` (default) or `shared`, choosing whether a limit counts each client IP separately or all clients together.
- `skycloak_cluster_security`: new optional `geo_blocking.geo_exception_ips_or_cidrs` list of IPv4 and IPv6 addresses and CIDRs, up to 50, that skip only the country check; bypasses, the cluster deny list and path rules still apply to them first. Entries that are invalid, IPv4-mapped IPv6 (such as `::ffff:192.0.2.1`), IPv4 CIDRs wider than `/16` or IPv6 CIDRs wider than `/48`, and lists of more than 50 entries fail at plan time. Removing the attribute clears the list.
- `skycloak_project` resource and data source for the Platform API. A project is created in the workspace the Platform API key belongs to; `display_name` and `environment` change in place, `region` replaces the project, and `name`, `address`, `issuer` and `state` are computed. `deletion_protection` is `true` by default and destroying the project fails with an error until it is set to `false` and applied. `terraform import` takes the project ID.
- `skycloak_workspace_api_key` resource and data source for the Platform API. `name` is required; `project_id`, `scopes` and `expires_at` are optional. The API has no update for a key, so any change replaces it: the old key is revoked and a new one is issued. The secret is never stored in the state: the `skycloak_workspace_api_key` ephemeral resource issues a key for one run and gives its secret to the configuration. Removing `scopes` after they were set also replaces the key. `project_id` must be in lower case. Destroying the resource revokes the key, and `terraform import` takes the key ID. The data source reads one key by ID and never returns a secret.
- Provider arguments `platform_api_key` (sensitive, env `SKYCLOAK_PLATFORM_API_KEY`) and `platform_endpoint` (env `SKYCLOAK_PLATFORM_ENDPOINT`, default `https://api.skycloak.io`) for the Platform API. The repository now holds the Platform OpenAPI spec and its generated client next to the existing one, and `make generate` builds both.
- `skycloak_cluster_features` manages the complete set of customer-enabled Keycloak feature flags in place. Plans warn about the restart. Set `apply_now` to restart immediately and wait for completion. Import takes the cluster ID.
- `skycloak_password_blacklist_file` resource: uploads a password blacklist file to a dedicated cluster for the `passwordBlacklist(<name>)` realm password policy. The first file on a cluster takes a restart, which waits for the maintenance window unless `apply_now` is set, in which case the apply waits until the file is `ready`. Files cannot be changed: new content under an unchanged `name` is refused at plan time, and changing `name` or `cluster_id` replaces the file. `terraform import` takes `cluster_id/name`.
- `skycloak_cluster_private_link`: new optional `hostnames` set, up to 5 bare hosts you reach the cluster on through your own proxy or DNS. IP addresses, `localhost`, Skycloak domains and hosts another workspace already uses are refused, and the API error is shown on apply. Removing the attribute clears the stored hostnames, and they are read back on refresh and import.
- `skycloak_cluster`: new optional, computed `site` attribute, a site code such as `us-east`, sent on create and read back. Leave it out for the location's default site. Changing it replaces the cluster, and the `us-west` location is still accepted. The `skycloak_cluster` data source exposes `site`. `examples/private-cluster` holds one complete configuration for a private cluster: a cluster on a site, private link, public access off, a realm `frontend_url` and a theme JAR.
- `skycloak_cluster_public_access`: manage whether a cluster's public hostname is served. Turning it off needs an Enterprise plan and is refused unless Azure private link is enabled and ready. Import accepts a cluster ID or `cluster_id/public-access`. Destroy turns public access back on, so the private link can be disabled afterwards.
- `skycloak_cluster_private_link`: manage Azure private link enabled state and allowed subscription IDs, with a computed service alias. Import accepts a cluster ID or `cluster_id/private-link`. Destroy disables the link, preserving subscription IDs; restore public access first if it is off.
- `skycloak_realm`: new optional `frontend_url` attribute, the public URL a realm serves on behind your own proxy. It is set on create or update, cleared by removing it from the configuration, and read back on refresh and import. Only realms on a dedicated cluster can set it, never the `master` realm and never a realm on a Skycloak custom domain. Changing it changes the realm's issuer, links and passkey origin.
- `skycloak_custom_theme`: new optional `exact_theme_names` attribute (default `false`) that deploys the theme under the theme folder names found in the archive. It is sent with the upload, read back on refresh and import, and changing it replaces the theme, like `theme_types`. Existing configurations plan no change. The `skycloak_themes` data source exposes `exact_theme_names` on every theme.
- `skycloak_openfga_instance` resource and data source: a dedicated OpenFGA instance bound to one realm. Creation waits until the instance is ready, `terraform import` takes `cluster_id/instance_id`, and changing `cluster_id` or `realm` replaces the instance. The data source finds an instance by ID or by realm.
- `skycloak_cluster`: `us-west` (US West) is a cluster location. `us` means US East. The `skycloak_cluster_locations` data source lists `us-west` as its own entry once the API reports it.

### Changed
- `skycloak_cluster_security`: `rate_limiting.per_ip_rpm = 0` is now sent as `0` to turn the per-IP limit off and no longer shows a plan difference. Values from `1` to `59` now fail at plan time, so configurations that set one must raise it to at least `60` or use `0`.
- `api_key` is now optional. A resource, data source or action that needs a key that is not set fails at plan with an error naming the provider argument and its environment variable, instead of the provider failing to configure. Configurations that set `api_key` plan with no changes.
- `skycloak_cluster`: a US West cluster whose state and configuration say `us` is no longer replaced when the API starts reporting it as `us-west`. The provider keeps `us` in state and warns you to set `location = "us-west"`, a change that is applied in place. Any other location change, including a US East cluster changed to `us-west`, still replaces the cluster. **If you manage a US West cluster, upgrade the provider before the API reports `us-west`**: older releases plan to destroy and recreate it. Change the configuration to `us-west` only after the warning appears.
- `skycloak_custom_theme`: a new theme archive is now applied as an in-place update through the theme content endpoint instead of forcing a destroy/create. The theme keeps its ID and name, and the realms and application clients assigned to it stay assigned, so the sign-in page is no longer left unbranded mid-apply. Configurations using the rename plus `create_before_destroy` workaround keep working and can drop it; no state migration is required. `theme_types` and `cluster_id` still force replacement.

### Fixed
- `skycloak_custom_extension`: the example used `parameter_type = "global"`, which the API does not accept. It now uses `env`, and shows `wait_for = "scan"`.
- `skycloak_custom_extension`: `description`, `icon_url` and `repository_url` now reject an empty string at plan time. Omit the attribute instead; an empty value could not be kept in state.
- `skycloak_cluster_security`: a `rate_limiting.login_protection` block left out of the configuration is not managed. It is no longer read into state after an import, so the first plan after importing a cluster with stored Login protection is empty and its stored settings stay on the server. A declared block is still read in full, and after an import the first plan may show one update that sets it.
- `skycloak_cluster_security`: the `rate_limiting.login_protection.excluded_realms` description now says that removing the attribute keeps the stored list and only an empty set clears it.
- `skycloak_cluster_security` keeps the configured spelling of deny list entries when the API returns an equivalent address or CIDR, preventing inconsistent results after apply.
- `skycloak_cluster`: a `version` lower than the one the cluster runs now fails at plan time with an error naming both versions, instead of planning an update the API refuses at apply. This includes a cluster that automatic upgrades moved above the configured version. Equal or higher versions, versions that are not dotted numbers, new clusters and imports are not affected.
- `skycloak_custom_theme`: changing the archive's bytes at an unchanged `source` path no longer fails the apply with "Provider produced inconsistent result after apply" on `file_size` and `deployed_at`, although the theme was uploaded and deployed. The plan now shows `file_size`, `deployed_at` and `status` as known after apply when the archive changes, and no diff when it does not.

## [0.5.1] - 2026-09-04

### Fixed
- Releases now publish `terraform-provider-skycloak_<version>_manifest.json` and include it in the signed `SHA256SUMS`. Without it the Terraform Registry could not read `protocol_versions` and recorded the provider as protocol `5.0`, though it is built on terraform-plugin-framework and serves protocol `6.0` only.

## [0.5.0] - 2026-09-04

### Added
- `skycloak_cluster_versions`: new `version_details` attribute exposing, per version, whether it is still `active` (offered for new clusters and upgrades), whether it `is_major_change`, and its `breaking_change_count`.

### Changed
- The cluster-type versions endpoint now returns structured objects instead of bare strings. `versions` keeps its existing list-of-strings shape and ordering, so no configuration or state change is required.

## [0.4.0] - 2026-07-27

### Added
- `skycloak_realm_export`: exports a single realm (configuration, users, and credentials) as an encrypted archive and waits for the job to finish. The archive expires 24 hours after completion.
- `skycloak_realm_import`: imports a realm into a cluster, either by uploading a local artifact through a presigned URL (`source_kind = "upload"`) or from a stored realm export (`source_kind = "stored"`).

## [0.3.4] - 2026-07-09

### Changed
- Provider overview docs sharpened for discovery and AI citability: a "what you can manage" summary, keyword coverage (OIDC, SAML, SSO, WAF), a concrete cluster example, and links to skycloak.io.

## [0.3.3] - 2026-07-08

### Fixed
- Retry `409` responses that carry a `Retry-After` header, so transient cluster-updating conflicts are retried instead of surfaced as errors.

## [0.3.2] - 2026-07-05

### Fixed
- `skycloak_domain`: creating a domain crashed with a "Value Conversion Error" on `dns_records`. The computed `dns_records` list is now modeled as a framework `types.List` so it can carry its unknown-at-plan value.
- `skycloak_custom_theme`: uploading a theme now waits until it finishes deploying before returning, so a same-apply `skycloak_theme_assignment` no longer races the async rollout and fails with "Theme is not deployed".
- `skycloak_custom_theme`: deleting a theme now waits for the asynchronous undeploy to finish, so a same-apply content replace no longer hits a "theme name conflicts with existing theme" error while the old copy is still being removed.

## [0.3.1] - 2026-07-04

### Fixed
- `skycloak_siem_destination`: an omitted `batch` block caused "Provider produced inconsistent result after apply". `batch` and its fields are now Optional+Computed with the API's defaults (`max_events` 1000, `max_interval_seconds` 60).
- `skycloak_webhook_subscription`: documented that `signing_secret` must be 32 to 512 characters (the API rejects shorter values).
- `skycloak_captcha_domain`: documented that `hostname` must be one of the cluster's verified custom domains.

## [0.3.0] - 2026-07-03

### Added
- `skycloak_siem_destination` resource: SIEM forwarding to syslog, S3, or HTTP collectors, with source/batch tuning and write-only credentials. Plus `skycloak_siem_destination` and `skycloak_siem_destinations` data sources.
- `skycloak_webhook_subscription` resource: webhook deliveries with per-subscription event types, optional cluster/realm scoping, and write-only `signing_secret`/`authorization_header`. Plus `skycloak_webhook_subscriptions` and `skycloak_webhook_event_types` data sources.
- `skycloak_cluster_maintenance_window` resource: the cluster's own upgrade/maintenance window. Destroy reverts the cluster to the workspace default window.
- `skycloak_captcha_domain` resource: hostnames registered for CAPTCHA protection.
- `captcha` block on `skycloak_cluster_security` (`enabled`, `enabled_realms`); omitted blocks keep the server value untouched, as before.
- `auto_upgrade_enabled` on the `skycloak_cluster` resource and data source.
- Terraform **actions** (require Terraform >= 1.14): `skycloak_test_smtp`, `skycloak_test_identity_provider`, `skycloak_cancel_cluster_upgrade`, `skycloak_test_siem_destination`, `skycloak_test_webhook_subscription`.
- With these, the provider covers 100% of the public API's generated operations (`scripts/check-api-coverage.sh`).

### Fixed
- Authentication header renamed from `apikey` to `API-Key`, matching the API's new auth header (requests were failing with 401).

### Changed
- `skycloak_theme` is renamed to `skycloak_custom_theme` (symmetry with `skycloak_custom_extension`). State must be re-imported under the new type; `moved` blocks cannot cross resource types.
- The unpinned default `api_version` is now generated from the committed OpenAPI spec (`tools/gen-version`), and pinning a different version emits a warning diagnostic.
- Every API call now sends the pinned `API-Version` through the generated per-operation parameters (the API made the header a required parameter).
- An unpinned `api_version` now defaults to the version the provider was built against instead of omitting the header, since the API requires it.
- `skycloak_cluster_credentials` data source now returns the cluster automation service account (`client_id`, `client_secret`, `token_url`) instead of admin console credentials, following the API change.

### Removed
- `skycloak_cluster_builds` and `skycloak_cluster_build` data sources: the API removed the cluster build endpoints.

## [0.2.0] - 2026-05-26

### Added
- `skycloak_domain` and `skycloak_domain_route` resources (custom domains + realm routing; `dns_records` surfaced for verification).
- `skycloak_login_branding` and `skycloak_email_branding` resources (per-realm branding: colors, logos, footer, plus nested `internationalization` and `sso` blocks).
- `skycloak_theme_assignment` (realm-level theme per Keycloak theme type) and `skycloak_client_theme_assignment` (per-client login theme) resources.
- `skycloak_themes` data source listing custom themes uploaded to a cluster.
- `skycloak_cluster_extension` resource (install a marketplace extension on a cluster, with parameters) and `skycloak_extensions` data source (extension catalog).
- `skycloak_export` resource — starts a database export and waits for completion, surfacing the presigned `download_url`, checksum, and size.
- `skycloak_theme` resource — uploads a custom theme archive (ZIP/Keycloakify JAR); detects file-content changes via a computed `content_sha256`.
- `skycloak_custom_extension` resource — uploads a custom extension JAR with its parameter schema; a JAR/version change publishes a new version, metadata updates in place.
- Realm RBAC: `skycloak_realm_role`, `skycloak_realm_group`, `skycloak_realm_user` resources, plus `skycloak_realm_user_role_assignment` and `skycloak_realm_group_membership` edge resources; `skycloak_realm_roles`, `skycloak_realm_groups`, and `skycloak_realm_users` data sources.
- `skycloak_application_role_assignment` resource (grant a role to an application's service account); `skycloak_application_roles` and `skycloak_application_sessions` data sources.
- `skycloak_cluster_security` resource — edge security: per-path IP allow-listing, rate limiting, WAF (presets, categories, exclusions), geo-blocking, and bot management. CAPTCHA settings are left untouched.
- Read-only data sources: `skycloak_cluster_versions`, `skycloak_identity_provider_templates`, `skycloak_domain_routes`, `skycloak_cluster_builds`, `skycloak_cluster_upgrades`, `skycloak_oidc_discovery`, `skycloak_cluster_insights`, `skycloak_cluster_credentials`, `skycloak_realm_group_members`, `skycloak_cluster_upgrade_path`, `skycloak_cluster_logs`, `skycloak_cluster_security_logs`, `skycloak_cluster_events`, `skycloak_cluster_build`, `skycloak_cluster_events_export`.

## [0.1.0] - 2026-05-25

### Added
- Provider configuration: `endpoint`, `api_key` (sensitive), `api_version`, with environment-variable fallbacks.
- Resources: `skycloak_cluster` (async create + import), `skycloak_realm`, `skycloak_application`, `skycloak_identity_provider`, `skycloak_smtp`.
- Data sources: `skycloak_cluster`, `skycloak_cluster_locations`, `skycloak_cluster_types`, `skycloak_cluster_features`.
- Typed API client generated from the Skycloak OpenAPI specification (oapi-codegen) with a `make generate` workflow.
- Generated documentation, unit tests, an acceptance-test harness, CI, and a signed release pipeline.
- Automatic `Retry-After`-aware retries on `429`/`5xx` responses.
- `spec-sync` workflow + `scripts/check-api-coverage.sh` that detect upstream OpenAPI drift and report API operations not yet exposed.
- `skycloak_application_secret` resource that rotates an application's client secret (regenerates on create or when `rotate_when` changes).
- `skycloak_application` list reads now follow pagination across all pages.

### Changed
- Resources and data sources call the generated API client directly, so they stay in sync with the OpenAPI spec on `make generate`.
- `skycloak_application`: `type` is immutable (changing it replaces the resource) and `service_account_enabled` is read-only, matching the API contract.
- `skycloak_identity_provider`: `config` is a structured block (`oidc` / `ldap` / `saml` sub-objects plus `attribute_mappings`, `button_text`, `icon_url`, `sync_mode`, `trust_email`), matching the API contract.

[0.3.4]: https://github.com/sky-cloak/terraform-provider-skycloak/compare/v0.3.3...v0.3.4
[0.3.3]: https://github.com/sky-cloak/terraform-provider-skycloak/compare/v0.3.2...v0.3.3
[0.3.2]: https://github.com/sky-cloak/terraform-provider-skycloak/compare/v0.3.1...v0.3.2
[0.3.1]: https://github.com/sky-cloak/terraform-provider-skycloak/compare/v0.3.0...v0.3.1
[0.3.0]: https://github.com/sky-cloak/terraform-provider-skycloak/compare/v0.2.0...v0.3.0
[0.2.0]: https://github.com/sky-cloak/terraform-provider-skycloak/compare/v0.1.0...v0.2.0
[0.1.0]: https://github.com/sky-cloak/terraform-provider-skycloak/releases/tag/v0.1.0
