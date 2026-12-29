package provider

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sky-cloak/terraform-provider-skycloak/internal/skycloak"
)

// fakeAcceptanceEnv makes the acceptance tests run against fakeAPI instead of a
// real workspace, so that they can run without credentials.
const fakeAcceptanceEnv = "SKYCLOAK_ACCEPTANCE_FAKE"

const (
	fakeAPIKey             = "fake-api-key"
	fakeClusterID          = "11111111-1111-1111-1111-111111111111"
	fakePrivateLinkCluster = "22222222-2222-2222-2222-222222222222"
	fakeSubscriptionID     = "33333333-3333-3333-3333-333333333333"
	fakeRealmID            = "tf-acc-realm-import"
	// fakeExtensionID is a platform extension every cluster can install.
	fakeExtensionID = "44444444-4444-4444-4444-444444444444"
	// fakeUpgradeDuration is how long an upgrade path with timing now runs. It
	// is longer than the shortest upgrade_timeout the tests set.
	fakeUpgradeDuration = 2 * time.Second
)

// activeFakeAPI is nil unless the tests run against the fake API.
var activeFakeAPI *fakeAPI

func TestMain(m *testing.M) {
	if os.Getenv(fakeAcceptanceEnv) == "" {
		os.Exit(m.Run())
	}
	os.Exit(runAgainstFakeAPI(m))
}

func runAgainstFakeAPI(m *testing.M) int {
	dir, err := os.MkdirTemp("", "fake-api")
	if err != nil {
		panic(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	artifact := filepath.Join(dir, "realm.json")
	if err := os.WriteFile(artifact, []byte(`{"realm":"`+fakeRealmID+`"}`), 0o600); err != nil {
		panic(err)
	}

	activeFakeAPI = newFakeAPI()
	server := httptest.NewServer(activeFakeAPI)
	defer server.Close()

	// Every variable is overwritten, so this mode never reaches a real API.
	for name, value := range map[string]string{
		"TF_ACC":                                      "1",
		"SKYCLOAK_ENDPOINT":                           server.URL,
		"SKYCLOAK_API_KEY":                            fakeAPIKey,
		"SKYCLOAK_API_VERSION":                        "",
		"SKYCLOAK_ACCEPTANCE_CLUSTER_ID":              fakeClusterID,
		"SKYCLOAK_ACCEPTANCE_EXTENSION_ID":            fakeExtensionID,
		"SKYCLOAK_ACCEPTANCE_PRIVATE_LINK_CLUSTER_ID": fakePrivateLinkCluster,
		"SKYCLOAK_ACCEPTANCE_AZURE_SUBSCRIPTION_ID":   fakeSubscriptionID,
		"SKYCLOAK_ACCEPTANCE_UPGRADE_FROM":            "25.0.0",
		"SKYCLOAK_ACCEPTANCE_UPGRADE_TO":              "26.8.0",
		"SKYCLOAK_ACCEPTANCE_REALM_ARTIFACT":          artifact,
		"SKYCLOAK_ACCEPTANCE_REALM_ARTIFACT_PASSWORD": "",
	} {
		if err := os.Setenv(name, value); err != nil {
			panic(err)
		}
	}
	upgradePollInterval = 100 * time.Millisecond
	skycloak.ClusterFeaturesPollInterval = 100 * time.Millisecond
	skycloak.ClusterExtensionPollInterval = 100 * time.Millisecond
	testAccPollInterval = 100 * time.Millisecond
	skycloak.ExtensionScanPollInterval = 100 * time.Millisecond

	return m.Run()
}

type fakeObject = map[string]any

// fakeAPI is an in-memory stand-in for the parts of the API the acceptance
// tests use. Objects are stored under their URL path.
type fakeAPI struct {
	mu      sync.Mutex
	mux     *http.ServeMux
	objects map[string]fakeObject
	// order keeps collection listings stable.
	order []string
}

func newFakeAPI() *fakeAPI {
	f := &fakeAPI{mux: http.NewServeMux(), objects: map[string]fakeObject{}}
	f.seed()
	f.metadataRoutes()
	f.clusterRoutes()
	f.clusterSettingRoutes()
	f.realmRoutes()
	f.extensionRoutes()
	f.workspaceRoutes()
	f.extensionRoutes()
	return f
}

// reset drops everything written since the start, so that settings one test
// leaves on a shared cluster do not reach the next.
func (f *fakeAPI) reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.objects, f.order = map[string]fakeObject{}, nil
	f.seed()
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// The upload target carries its own credentials, never the API key.
	if !strings.HasPrefix(r.URL.Path, "/uploads/") && r.Header.Get("API-Key") != fakeAPIKey {
		fakeProblem(w, http.StatusUnauthorized, "Unauthorized")
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mux.ServeHTTP(w, r)
}

func fakeNow() string { return time.Now().UTC().Format(time.RFC3339) }

func fakeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func fakeProblem(w http.ResponseWriter, status int, title string) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(fakeObject{"title": title, "status": status})
}

func fakeBody(r *http.Request) fakeObject {
	body := fakeObject{}
	_ = json.NewDecoder(r.Body).Decode(&body)
	return body
}

// merge applies a partial update: a null removes the field.
func merge(object, patch fakeObject) {
	for k, v := range patch {
		if v == nil {
			delete(object, k)
		} else {
			object[k] = v
		}
	}
}

func (f *fakeAPI) put(path string, object fakeObject) {
	if _, ok := f.objects[path]; !ok {
		f.order = append(f.order, path)
	}
	f.objects[path] = object
}

func (f *fakeAPI) remove(path string) {
	delete(f.objects, path)
	f.order = slices.DeleteFunc(f.order, func(p string) bool { return p == path })
}

func (f *fakeAPI) list(collection string) []fakeObject {
	out := []fakeObject{}
	for _, p := range f.order {
		if key, ok := strings.CutPrefix(p, collection+"/"); ok && !strings.Contains(key, "/") {
			out = append(out, f.objects[p])
		}
	}
	return out
}

// create stores a new object under the request's collection and answers with it.
func (f *fakeAPI) create(w http.ResponseWriter, r *http.Request, status int, object fakeObject) {
	id := uuid.NewString()
	object["id"], object["created_at"], object["updated_at"] = id, fakeNow(), fakeNow()
	f.put(r.URL.Path+"/"+id, object)
	fakeJSON(w, status, object)
}

func (f *fakeAPI) get(w http.ResponseWriter, r *http.Request) {
	object, ok := f.objects[r.URL.Path]
	if !ok {
		fakeProblem(w, http.StatusNotFound, "Not found")
		return
	}
	fakeJSON(w, http.StatusOK, object)
}

func (f *fakeAPI) delete(w http.ResponseWriter, r *http.Request) {
	if _, ok := f.objects[r.URL.Path]; !ok {
		fakeProblem(w, http.StatusNotFound, "Not found")
		return
	}
	f.remove(r.URL.Path)
	w.WriteHeader(http.StatusNoContent)
}

func (f *fakeAPI) listHandler(w http.ResponseWriter, r *http.Request) {
	fakeJSON(w, http.StatusOK, f.list(r.URL.Path))
}

func fakeCluster(id string, spec fakeObject) fakeObject {
	cluster := fakeObject{
		"id": id, "type": "keycloak", "status": "available", "url": "https://" + id + ".example.com",
		"created_at": fakeNow(), "updated_at": fakeNow(), "auto_upgrade_enabled": false,
		"features": []string{}, "features_disabled": []string{}, "public_access": true,
	}
	merge(cluster, spec)
	return cluster
}

func (f *fakeAPI) seed() {
	for id, name := range map[string]string{fakeClusterID: "tf-acc-fixture", fakePrivateLinkCluster: "tf-acc-private-link"} {
		f.put("/clusters/"+id, fakeCluster(id, fakeObject{"name": name, "size": "small", "version": "26.8.0", "location": "eu"}))
	}
	domain := uuid.NewString()
	f.put("/clusters/"+fakeClusterID+"/domains/"+domain, fakeObject{
		"id": domain, "cluster_id": fakeClusterID, "domain": "login.example.com", "verification_status": "verified",
		"dns_records": []any{}, "created_at": fakeNow(), "updated_at": fakeNow(),
	})
}

func (f *fakeAPI) metadataRoutes() {
	static := func(pattern string, body any) {
		f.mux.HandleFunc(pattern, func(w http.ResponseWriter, _ *http.Request) { fakeJSON(w, http.StatusOK, body) })
	}
	static("GET /cluster-locations", []fakeObject{{"location": "eu", "name": "Europe", "available": true}})
	static("GET /cluster-types", []fakeObject{{"type": "keycloak", "name": "Keycloak", "available": true}})
	static("GET /cluster-features", []fakeObject{{"name": "cimd", "display_name": "CIMD", "preview": true}})
	static("GET /cluster-types/{type}/versions", []fakeObject{
		{"version": "26.8.0", "active": true, "is_major_change": false, "breaking_change_count": 0},
	})
	static("GET /webhook-event-types", []fakeObject{
		{"type": "LOGIN", "category": "authentication", "description": "Login", "deprecated": false},
	})
}

// advanceUpgrades completes the upgrade paths with timing now that have run for
// fakeUpgradeDuration. Paths that wait for a maintenance window stay pending.
func (f *fakeAPI) advanceUpgrades(clusterPath string) {
	for _, run := range f.list(clusterPath + "/upgrade-paths") {
		started, _ := time.Parse(time.RFC3339Nano, run["created_at"].(string))
		if run["status"] != "running" || time.Since(started) < fakeUpgradeDuration {
			continue
		}
		run["status"], run["reached_version"] = "completed", run["target_version"]
		f.objects[clusterPath]["version"] = run["target_version"]
	}
}

func (f *fakeAPI) clusterRoutes() {
	f.mux.HandleFunc("POST /clusters", func(w http.ResponseWriter, r *http.Request) {
		id := uuid.NewString()
		cluster := fakeCluster(id, fakeBody(r))
		f.put("/clusters/"+id, cluster)
		fakeJSON(w, http.StatusCreated, cluster)
	})
	f.mux.HandleFunc("GET /clusters/{cluster}", func(w http.ResponseWriter, r *http.Request) {
		f.advanceUpgrades(r.URL.Path)
		f.get(w, r)
	})
	f.mux.HandleFunc("PATCH /clusters/{cluster}", func(w http.ResponseWriter, r *http.Request) {
		cluster, ok := f.objects[r.URL.Path]
		if !ok {
			fakeProblem(w, http.StatusNotFound, "Not found")
			return
		}
		merge(cluster, fakeBody(r))
		fakeJSON(w, http.StatusOK, cluster)
	})
	f.mux.HandleFunc("DELETE /clusters/{cluster}", f.delete)

	f.mux.HandleFunc("GET /clusters/{cluster}/upgrade-paths", func(w http.ResponseWriter, r *http.Request) {
		f.advanceUpgrades(strings.TrimSuffix(r.URL.Path, "/upgrade-paths"))
		f.listHandler(w, r)
	})
	f.mux.HandleFunc("GET /clusters/{cluster}/upgrade-paths/{path}", func(w http.ResponseWriter, r *http.Request) {
		f.advanceUpgrades("/clusters/" + r.PathValue("cluster"))
		f.get(w, r)
	})
	f.mux.HandleFunc("POST /clusters/{cluster}/upgrade-paths", func(w http.ResponseWriter, r *http.Request) {
		cluster := f.objects["/clusters/"+r.PathValue("cluster")]
		body := fakeBody(r)
		from, target := cluster["version"].(string), body["target_version"].(string)
		force := body["force"] == true
		major := func(v string) string { m, _, _ := strings.Cut(v, "."); return m }
		if !force && major(from) != major(target) {
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusUnprocessableEntity)
			_ = json.NewEncoder(w).Encode(fakeObject{
				"type": "about:blank", "title": "Upgrade path refused", "status": http.StatusUnprocessableEntity,
				"detail":   "the path crosses a major version",
				"blockers": []fakeObject{{"version": target, "kind": "major_version", "overridable": true, "detail": "major version"}},
			})
			return
		}
		status := "running"
		if body["timing"] == "maintenance_window" {
			status = "pending"
		}
		id := uuid.NewString()
		run := fakeObject{
			"id": id, "cluster_id": r.PathValue("cluster"), "from_version": from, "reached_version": from,
			"target_version": target, "timing": body["timing"], "force": force, "status": status,
			"created_at": time.Now().UTC().Format(time.RFC3339Nano), "steps": []any{},
		}
		f.put(r.URL.Path+"/"+id, run)
		fakeJSON(w, http.StatusAccepted, run)
	})
}

func (f *fakeAPI) clusterSettingRoutes() {
	// stored reads a per-cluster setting, or its default when never written.
	stored := func(path string, def fakeObject) fakeObject {
		if object, ok := f.objects[path]; ok {
			return object
		}
		return def
	}
	setting := func(path string, def func() fakeObject) {
		f.mux.HandleFunc("GET /clusters/{cluster}/"+path, func(w http.ResponseWriter, r *http.Request) {
			fakeJSON(w, http.StatusOK, stored(r.URL.Path, def()))
		})
	}
	write := func(method, path string, def func() fakeObject) {
		f.mux.HandleFunc(method+" /clusters/{cluster}/"+path, func(w http.ResponseWriter, r *http.Request) {
			object := maps.Clone(stored(r.URL.Path, def()))
			merge(object, fakeBody(r))
			delete(object, "apply_now")
			f.put(r.URL.Path, object)
			fakeJSON(w, http.StatusOK, object)
		})
	}

	features := func() fakeObject { return fakeObject{"features": []string{}} }
	setting("features", features)
	write("PUT", "features", features)

	window := func() fakeObject {
		return fakeObject{"enabled": false, "days_of_week": []int{}, "start_local": "", "end_local": "", "timezone": "UTC"}
	}
	setting("maintenance-window", window)
	write("PUT", "maintenance-window", window)
	f.mux.HandleFunc("DELETE /clusters/{cluster}/maintenance-window", f.delete)

	link := func() fakeObject {
		return fakeObject{"enabled": false, "azure_subscription_ids": []string{}, "status": "ready", "alias": "tf-acc.alias"}
	}
	setting("private-link", link)
	write("PUT", "private-link", link)

	security := func() fakeObject { return fakeObject{} }
	setting("security", security)
	write("PATCH", "security", security)

	f.mux.HandleFunc("GET /clusters/{cluster}/domains", f.listHandler)
	f.mux.HandleFunc("GET /clusters/{cluster}/security/captcha/domains", func(w http.ResponseWriter, r *http.Request) {
		fakeJSON(w, http.StatusOK, fakeObject{"domains": f.list(r.URL.Path), "max_allowed": 10})
	})
	f.mux.HandleFunc("POST /clusters/{cluster}/security/captcha/domains", func(w http.ResponseWriter, r *http.Request) {
		domain := fakeObject{"hostname": fakeBody(r)["hostname"], "created_at": fakeNow()}
		f.put(fmt.Sprintf("%s/%s", r.URL.Path, domain["hostname"]), domain)
		fakeJSON(w, http.StatusCreated, domain)
	})
	f.mux.HandleFunc("DELETE /clusters/{cluster}/security/captcha/domains/{hostname}", f.delete)

	f.mux.HandleFunc("GET /clusters/{cluster}/openfga-instances", func(w http.ResponseWriter, r *http.Request) {
		fakeJSON(w, http.StatusOK, fakeObject{"instances": f.list(r.URL.Path)})
	})
	f.mux.HandleFunc("POST /clusters/{cluster}/openfga-instances", func(w http.ResponseWriter, r *http.Request) {
		realm := fakeBody(r)["realm"]
		f.create(w, r, http.StatusAccepted, fakeObject{
			"cluster_id": r.PathValue("cluster"), "realm": realm, "status": "ready",
			"api_url": "https://fga.example.com", "issuer": fmt.Sprintf("https://sso.example.com/realms/%s", realm), "audience": "openfga",
		})
	})
	f.mux.HandleFunc("GET /clusters/{cluster}/openfga-instances/{id}", f.get)
	f.mux.HandleFunc("DELETE /clusters/{cluster}/openfga-instances/{id}", f.delete)

	// themeFile reads the multipart fields of a theme upload into theme.
	themeFile := func(r *http.Request, theme fakeObject) {
		file, header, err := r.FormFile("theme_file")
		if err == nil {
			_ = file.Close()
			theme["file_size"] = header.Size
		}
		for _, field := range []string{"name", "description", "version"} {
			if v := r.FormValue(field); v != "" {
				theme[field] = v
			}
		}
		theme["status"], theme["deployed_at"] = "deployed", fakeNow()
	}
	f.mux.HandleFunc("GET /clusters/{cluster}/themes", f.listHandler)
	f.mux.HandleFunc("POST /clusters/{cluster}/themes", func(w http.ResponseWriter, r *http.Request) {
		theme := fakeObject{"cluster_id": r.PathValue("cluster"), "theme_types": []string{"login"}}
		themeFile(r, theme)
		f.create(w, r, http.StatusCreated, theme)
	})
	f.mux.HandleFunc("GET /clusters/{cluster}/themes/{id}", f.get)
	f.mux.HandleFunc("DELETE /clusters/{cluster}/themes/{id}", f.delete)
	f.mux.HandleFunc("PUT /clusters/{cluster}/themes/{id}/content", func(w http.ResponseWriter, r *http.Request) {
		theme, ok := f.objects[strings.TrimSuffix(r.URL.Path, "/content")]
		if !ok {
			fakeProblem(w, http.StatusNotFound, "Not found")
			return
		}
		themeFile(r, theme)
		fakeJSON(w, http.StatusOK, theme)
	})
}

func (f *fakeAPI) realmRoutes() {
	newRealm := func(path, name string, spec fakeObject) fakeObject {
		realm := fakeObject{
			"name": name, "display_name": name, "enabled": true, "ssl_required": "external", "created_at": fakeNow(),
			"registration_allowed": false, "registration_email_as_username": false,
			"login_with_email_allowed": false, "duplicate_emails_allowed": false,
		}
		merge(realm, spec)
		f.put(path, realm)
		return realm
	}
	f.mux.HandleFunc("POST /clusters/{cluster}/realms", func(w http.ResponseWriter, r *http.Request) {
		body := fakeBody(r)
		name := body["name"].(string)
		path := r.URL.Path + "/" + name
		if _, ok := f.objects[path]; ok {
			fakeProblem(w, http.StatusConflict, "Realm already exists")
			return
		}
		fakeJSON(w, http.StatusCreated, newRealm(path, name, body))
	})
	f.mux.HandleFunc("GET /clusters/{cluster}/realms/{realm}", f.get)
	f.mux.HandleFunc("DELETE /clusters/{cluster}/realms/{realm}", f.delete)
	f.mux.HandleFunc("PATCH /clusters/{cluster}/realms/{realm}", func(w http.ResponseWriter, r *http.Request) {
		realm, ok := f.objects[r.URL.Path]
		if !ok {
			fakeProblem(w, http.StatusNotFound, "Not found")
			return
		}
		merge(realm, fakeBody(r))
		fakeJSON(w, http.StatusOK, realm)
	})

	assignment := func(path string) fakeObject {
		out := fakeObject{"login": nil, "account": nil, "admin": nil, "email": nil}
		maps.Copy(out, f.objects[path])
		return out
	}
	f.mux.HandleFunc("GET /clusters/{cluster}/realms/{realm}/themes", func(w http.ResponseWriter, r *http.Request) {
		fakeJSON(w, http.StatusOK, assignment(r.URL.Path))
	})
	f.mux.HandleFunc("PATCH /clusters/{cluster}/realms/{realm}/themes", func(w http.ResponseWriter, r *http.Request) {
		object := assignment(r.URL.Path)
		maps.Copy(object, fakeBody(r))
		f.put(r.URL.Path, object)
		fakeJSON(w, http.StatusOK, object)
	})

	f.mux.HandleFunc("POST /clusters/{cluster}/realms/{realm}/exports", func(w http.ResponseWriter, r *http.Request) {
		id := uuid.NewString()
		export := fakeObject{
			"id": id, "cluster_id": r.PathValue("cluster"), "realm": r.PathValue("realm"), "scope": "full",
			"status": "completed", "progress": 100, "source_version": "26.8.0", "sha256_checksum": strings.Repeat("a", 64),
			"download_url": "https://exports.example.com/" + id, "created_at": fakeNow(), "completed_at": fakeNow(),
			"expires_at": time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339),
		}
		f.put("/realm-exports/"+id, export)
		fakeJSON(w, http.StatusAccepted, export)
	})
	f.mux.HandleFunc("GET /realm-exports/{id}", f.get)

	f.mux.HandleFunc("POST /clusters/{cluster}/realms/import/upload-url", func(w http.ResponseWriter, r *http.Request) {
		key := uuid.NewString()
		fakeJSON(w, http.StatusOK, fakeObject{"upload_url": "http://" + r.Host + "/uploads/" + key, "s3_key": key})
	})
	f.mux.HandleFunc("PUT /uploads/{key}", func(w http.ResponseWriter, r *http.Request) {
		content, _ := io.ReadAll(r.Body)
		artifact := fakeObject{}
		if err := json.NewDecoder(bytes.NewReader(content)).Decode(&artifact); err != nil {
			fakeProblem(w, http.StatusBadRequest, "Not a realm artifact")
			return
		}
		f.put(r.URL.Path, artifact)
	})
	f.mux.HandleFunc("POST /clusters/{cluster}/realms/import", func(w http.ResponseWriter, r *http.Request) {
		artifact, ok := f.objects[fmt.Sprintf("/uploads/%s", fakeBody(r)["upload_s3_key"])]
		if !ok {
			fakeProblem(w, http.StatusBadRequest, "No artifact was uploaded")
			return
		}
		cluster := r.PathValue("cluster")
		name := artifact["realm"].(string)
		newRealm("/clusters/"+cluster+"/realms/"+name, name, nil)
		id := uuid.NewString()
		job := fakeObject{
			"id": id, "cluster_id": cluster, "realm": name, "source_kind": "upload", "status": "completed",
			"progress": 100, "created_at": fakeNow(), "completed_at": fakeNow(),
		}
		f.put("/realm-imports/"+id, job)
		fakeJSON(w, http.StatusAccepted, job)
	})
	f.mux.HandleFunc("GET /realm-imports/{id}", f.get)
}

func (f *fakeAPI) workspaceRoutes() {
	// Secrets are write-only: a read only says whether one is stored.
	webhook := func(object, body fakeObject) {
		for secret, flag := range map[string]string{"signing_secret": "has_signing_secret", "authorization_header": "has_authorization_header"} {
			if v, ok := body[secret]; ok {
				object[flag] = v != nil
				delete(body, secret)
			}
		}
		merge(object, body)
	}
	f.mux.HandleFunc("GET /webhooks", f.listHandler)
	f.mux.HandleFunc("POST /webhooks", func(w http.ResponseWriter, r *http.Request) {
		object := fakeObject{"enabled": true, "has_signing_secret": false, "has_authorization_header": false}
		webhook(object, fakeBody(r))
		f.create(w, r, http.StatusCreated, object)
	})
	f.mux.HandleFunc("GET /webhooks/{id}", f.get)
	f.mux.HandleFunc("DELETE /webhooks/{id}", f.delete)
	f.mux.HandleFunc("PATCH /webhooks/{id}", func(w http.ResponseWriter, r *http.Request) {
		object, ok := f.objects[r.URL.Path]
		if !ok {
			fakeProblem(w, http.StatusNotFound, "Not found")
			return
		}
		webhook(object, fakeBody(r))
		fakeJSON(w, http.StatusOK, object)
	})

	f.mux.HandleFunc("GET /siem/destinations", f.listHandler)
	f.mux.HandleFunc("POST /siem/destinations", func(w http.ResponseWriter, r *http.Request) {
		object := fakeObject{
			"enabled": true, "batch": fakeObject{}, "health_status": "healthy", "failure_count": 0,
			"total_events_sent": 0, "total_logs_sent": 0, "total_bytes_sent": 0,
		}
		merge(object, fakeBody(r))
		f.create(w, r, http.StatusCreated, object)
	})
	f.mux.HandleFunc("GET /siem/destinations/{id}", f.get)
	f.mux.HandleFunc("DELETE /siem/destinations/{id}", f.delete)
	f.mux.HandleFunc("PATCH /siem/destinations/{id}", func(w http.ResponseWriter, r *http.Request) {
		object, ok := f.objects[r.URL.Path]
		if !ok {
			fakeProblem(w, http.StatusNotFound, "Not found")
			return
		}
		merge(object, fakeBody(r))
		fakeJSON(w, http.StatusOK, object)
	})
}

// extensionRoutes serves the custom extensions of the workspace and the
// extensions installed on a cluster. As on the real API, an upgrade leaves the
// install `active` and changes its installed version a read later, while an
// install and a removal finish on a later read.
func (f *fakeAPI) extensionRoutes() {
	// upload reads the JAR and the metadata of a multipart upload into extension.
	upload := func(r *http.Request, extension fakeObject) fakeObject {
		if file, header, err := r.FormFile("jar"); err == nil {
			_ = file.Close()
			extension["original_jar_name"], extension["file_size_bytes"] = header.Filename, header.Size
		}
		metadata := fakeObject{}
		_ = json.Unmarshal([]byte(r.FormValue("metadata")), &metadata)
		extension["scan_status"], extension["updated_at"] = "scanning", fakeNow()
		return metadata
	}
	f.mux.HandleFunc("POST /extensions", func(w http.ResponseWriter, r *http.Request) {
		extension := fakeObject{"source": "custom", "parameter_type": "env", "previous_versions": []any{}}
		metadata := upload(r, extension)
		if v, ok := metadata["keycloak_version"]; ok {
			extension["keycloak_versions"] = []any{v}
			delete(metadata, "keycloak_version")
		}
		merge(extension, metadata)
		f.create(w, r, http.StatusCreated, extension)
	})
	// A scan finishes after the first read that reports it.
	f.mux.HandleFunc("GET /extensions/{id}", func(w http.ResponseWriter, r *http.Request) {
		f.get(w, r)
		if extension, ok := f.objects[r.URL.Path]; ok {
			extension["scan_status"] = "ready"
		}
	})
	f.mux.HandleFunc("PATCH /extensions/{id}", func(w http.ResponseWriter, r *http.Request) {
		extension, ok := f.objects[r.URL.Path]
		if !ok {
			fakeProblem(w, http.StatusNotFound, "Not found")
			return
		}
		merge(extension, fakeBody(r))
		extension["updated_at"] = fakeNow()
		fakeJSON(w, http.StatusOK, extension)
	})
	f.mux.HandleFunc("POST /extensions/{id}/versions", func(w http.ResponseWriter, r *http.Request) {
		extension, ok := f.objects[strings.TrimSuffix(r.URL.Path, "/versions")]
		if !ok {
			fakeProblem(w, http.StatusNotFound, "Not found")
			return
		}
		previous := fakeObject{"version": extension["version"], "published_at": extension["updated_at"]}
		extension["previous_versions"] = append(extension["previous_versions"].([]any), previous)
		merge(extension, upload(r, extension))
		fakeJSON(w, http.StatusOK, extension)
	})

	installPath := func(r *http.Request, extensionID any) string {
		return fmt.Sprintf("/clusters/%s/extensions/%s", r.PathValue("cluster"), extensionID)
	}
	// ready reports whether the extension's scan allows installing it.
	ready := func(extensionID any) bool {
		extension, ok := f.objects[fmt.Sprintf("/extensions/%s", extensionID)]
		return !ok || extension["scan_status"] == "ready"
	}
	// view is the install as the API reports it, without the fake's own fields.
	view := func(install fakeObject) fakeObject {
		out := maps.Clone(install)
		delete(out, "next_version")
		if extension, ok := f.objects[fmt.Sprintf("/extensions/%s", out["extension_id"])]; ok {
			out["available_version"] = extension["version"]
		}
		out["upgrade_available"] = out["status"] == "active" && out["available_version"] != out["installed_version"]
		return out
	}
	f.mux.HandleFunc("GET /clusters/{cluster}/extensions", func(w http.ResponseWriter, r *http.Request) {
		out := []fakeObject{}
		for _, install := range f.list(r.URL.Path) {
			out = append(out, view(install))
			path := installPath(r, install["extension_id"])
			switch {
			case install["status"] == "removing":
				f.remove(path)
			case install["status"] == "installing":
				install["status"] = "active"
			case install["next_version"] != nil:
				install["installed_version"] = install["next_version"]
				delete(install, "next_version")
			}
		}
		fakeJSON(w, http.StatusOK, out)
	})
	f.mux.HandleFunc("POST /clusters/{cluster}/extensions", func(w http.ResponseWriter, r *http.Request) {
		id := fakeBody(r)["extension_id"]
		install := fakeObject{
			"extension_id": id, "extension_name": "Fake extension", "extension_source": "platform",
			"status": "installing", "installed_version": "1.0.0", "available_version": "1.0.0",
			"parameters": fakeObject{}, "installed_at": fakeNow(), "last_status_change_at": nil,
		}
		if extension, ok := f.objects[fmt.Sprintf("/extensions/%s", id)]; ok {
			install["extension_name"], install["extension_source"] = extension["name"], "custom"
			install["installed_version"] = extension["version"]
		} else if id != fakeExtensionID {
			fakeProblem(w, http.StatusNotFound, "Extension not found")
			return
		}
		if existing, ok := f.objects[installPath(r, id)]; (ok && existing["status"] != "removing") || !ready(id) {
			fakeProblem(w, http.StatusConflict, "Extension cannot be installed")
			return
		}
		f.put(installPath(r, id), install)
		fakeJSON(w, http.StatusAccepted, view(install))
	})
	f.mux.HandleFunc("POST /clusters/{cluster}/extensions/{id}/upgrade", func(w http.ResponseWriter, r *http.Request) {
		install, ok := f.objects[installPath(r, r.PathValue("id"))]
		if !ok {
			fakeProblem(w, http.StatusNotFound, "Not found")
			return
		}
		current := view(install)
		if current["upgrade_available"] != true || !ready(r.PathValue("id")) {
			fakeProblem(w, http.StatusConflict, "Extension cannot be upgraded")
			return
		}
		install["next_version"] = current["available_version"]
		fakeJSON(w, http.StatusAccepted, current)
	})
	f.mux.HandleFunc("DELETE /clusters/{cluster}/extensions/{id}", func(w http.ResponseWriter, r *http.Request) {
		install, ok := f.objects[installPath(r, r.PathValue("id"))]
		if !ok {
			fakeProblem(w, http.StatusNotFound, "Not found")
			return
		}
		install["status"] = "removing"
		fakeJSON(w, http.StatusAccepted, view(install))
	})
	f.mux.HandleFunc("DELETE /extensions/{id}", func(w http.ResponseWriter, r *http.Request) {
		for path := range f.objects {
			if strings.HasPrefix(path, "/clusters/") && strings.HasSuffix(path, "/extensions/"+r.PathValue("id")) {
				fakeProblem(w, http.StatusConflict, "Extension is installed on a cluster")
				return
			}
		}
		f.delete(w, r)
	})
}
