# Testing & versioning

How every change to `terraform-provider-skycloak` is verified and released. **No change merges red.**

## The rule for every change

Every PR that adds or changes behavior MUST include, in the same PR:

1. **Tests**
   - New resource/data source → an **acceptance test** (`resource.Test`, gated by `TF_ACC`) covering create → read → update → import → destroy, plus a `CheckDestroy`.
   - Client change → an `httptest`-backed unit test asserting headers, body, and response/error decoding.
   - Schema change → it is exercised by the provider unit tests (`TestProviderSchema`).
2. **Docs** — regenerate with `make docs` (tfplugindocs) and commit the result; CI fails on drift.
3. **Example** — add/adjust the matching file under `examples/` (these feed the generated docs).
4. **Checklist** — tick/extend [`CHECKLIST.md`](./CHECKLIST.md).
5. **Changelog** — an entry under `## [Unreleased]` in [`CHANGELOG.md`](./CHANGELOG.md).
6. **Green gates** — `make lint test build docs` pass locally; CI re-runs them.

## Test layers

| Layer | What | Command | Gate |
|---|---|---|---|
| Unit | Provider schema/metadata, client (httptest) | `make test` | CI on every push/PR |
| Acceptance (in-memory API) | The acceptance tests against a stand-in for the API | `SKYCLOAK_ACCEPTANCE_FAKE=1 go test ./internal/provider -run '^TestAcc' -v` | CI on every push/PR |
| Lint | govet, staticcheck, revive, … | `make lint` | CI |
| Tidy | `go.mod`/`go.sum` tidy & committed | `go mod tidy && git diff --exit-code` | CI |
| Docs | Generated docs match schema/examples | `make docs && git diff --exit-code` | CI |
| Acceptance | Real CRUD against a dev workspace | `make testacc` | manual / scheduled (`workflow_dispatch`) with `SKYCLOAK_API_KEY` |

Acceptance tests create real clusters — run them against a **disposable dev workspace** only. They self-skip unless both `TF_ACC=1` and `SKYCLOAK_API_KEY` are set. Add sweepers before enabling them on a schedule.

### Acceptance tests against the in-memory API

With `SKYCLOAK_ACCEPTANCE_FAKE=1` the acceptance tests run against the in-memory API in `internal/provider/fake_api_test.go`. It sets every acceptance variable itself, so it needs no credentials and never reaches a real workspace. A new acceptance test must pass there too, so add the routes it needs; a skip fails the check. A passing run shows how the provider behaves against that stand-in, not against the real API, which the dev workspace runs still cover.

### Acceptance environment

| Variable | Where | Required for |
|---|---|---|
| `SKYCLOAK_API_KEY` | secret `SKYCLOAK_ACCEPTANCE_TEST_DEV_API_KEY` | everything (tests skip without it) |
| `SKYCLOAK_ENDPOINT` | secret `SKYCLOAK_ACCEPTANCE_TEST_DEV_ENDPOINT` | everything — **an empty value falls back to production**, where a dev key 401s |
| `SKYCLOAK_ACCEPTANCE_CLUSTER_ID` | variable | tests that need an existing cluster, rather than provisioning one |
| `SKYCLOAK_ACCEPTANCE_EXTENSION_ID` | variable | `TestAccClusterExtensionResource` only: an extension that installs without parameters on that cluster |
| `SKYCLOAK_ACCEPTANCE_REALM_ARTIFACT` | set by CI; a local path when running by hand | `TestAccRealmImportResource` only |
| `SKYCLOAK_ACCEPTANCE_REALM_ARTIFACT_B64_1` / `_B64_2` | secrets | `TestAccRealmImportResource` in CI only |
| `SKYCLOAK_ACCEPTANCE_REALM_ARTIFACT_PASSWORD` | secret | `TestAccRealmImportResource` only |

The first two are checked by a pre-flight step, so a missing secret fails with a named cause instead of an opaque `401`.

`TestAccClusterExtensionLifecycle` needs no cluster or extension variable: it creates a small cluster, uploads its own extension, installs and upgrades it, and destroys all of it. Run it alone with `test_run='^TestAccClusterExtensionLifecycle$'`.

`TestAccRealmImportResource` needs an encrypted realm archive, because a realm import cannot be round-tripped from an export inside the same cluster: preflight refuses a realm-name collision with the realm that was exported. It skips when no artifact is available, and a skip is not a pass.

Locally, point `SKYCLOAK_ACCEPTANCE_REALM_ARTIFACT` at the file. In CI the runner has no such file, so the archive is stored base64-encoded across **two** secrets (one encoded copy exceeds GitHub's 64 KB per-secret limit) and a staging step reassembles it into `$RUNNER_TEMP`. To refresh it:

```bash
base64 -i realm.zip.enc | tr -d '\n' > b64
half=$(( ($(wc -c < b64) + 1) / 2 ))
head -c "$half" b64 | gh secret set SKYCLOAK_ACCEPTANCE_REALM_ARTIFACT_B64_1
tail -c +$((half + 1)) b64 | gh secret set SKYCLOAK_ACCEPTANCE_REALM_ARTIFACT_B64_2
```

If the artifact outgrows two secrets, host it and download it in the staging step instead.

The test's `CheckDestroy` deletes the realm the import created: destroying `skycloak_realm_import` intentionally leaves the realm running, so without that cleanup a second run collides with the first run's realm.

## Running locally

```bash
make test                      # unit tests
make lint                      # golangci-lint
make docs                      # regenerate docs/ from schema + examples
TF_ACC=1 SKYCLOAK_API_KEY=sk_sc_... make testacc   # acceptance (creates resources!)
```

To try the provider by hand, build it and point Terraform at the local binary with a `~/.terraformrc` `dev_overrides` block for `sky-cloak/skycloak`.

## Versioning

- **SemVer** (`vMAJOR.MINOR.PATCH`), `0.x` while resources are still being added.
  - PATCH: bug fixes, no schema change. MINOR: new resources/data sources or new optional attributes. MAJOR: removed/renamed attributes or resources, or any state-breaking change.
- **State compatibility:** never remove/rename an attribute without a state-upgrade path; new attributes are `Optional`/`Computed`.
- **API surface** is pinned via the `api_version` provider argument (`API-Version` header), independent of the provider version.
- **Target API version:** the committed file `internal/apiclient/api-version.pin` names the one version `DefaultAPIVersion` is generated as. It must be one of the entries of the spec's `Versions` enum, which may hold several; `gen-version` fails, naming the pin and the entries, when it is not, or when the file is missing, empty or holds more than one value. To change the target: edit the pin, run `make generate`, and open a reviewed pull request. Spec syncs never edit the pin. A unit test fails when `version.gen.go` differs from the pin.
- **Conventional commits** (`feat:`/`fix:`/`docs:`…) drive release notes.
- **Releasing:** releases are cut by pushing a `vX.Y.Z` tag; the repo no longer tags itself. Move `## [Unreleased]` under a new version heading, then push the tag:
  ```bash
  git tag vX.Y.Z && git push origin vX.Y.Z
  ```
  The `release` workflow runs on every `v*` tag push: `goreleaser` builds the provider, GPG-signs the checksums, and publishes the GitHub release. The Terraform Registry picks up new signed `vX.Y.Z` tags once the provider is listed.
