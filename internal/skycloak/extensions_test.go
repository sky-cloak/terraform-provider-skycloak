package skycloak

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

const extUID = "55555555-5555-5555-5555-555555555555"

func TestExtensionCatalog(t *testing.T) {
	catalog := `[{"id":"` + extUID + `","name":"Magic Link","description":"Passwordless login","source":"marketplace",` +
		`"keycloak_versions":["25","26"],"documentation_url":"https://docs.example.com","repository_url":null,"icon_url":null,` +
		`"created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z","parameter_type":"none","parameters":[],"previous_versions":[],` +
		`"file_size_bytes":null,"original_jar_name":null,"quick_start_steps":null,"scan_message":null,"scan_status":null}]`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/extensions":
			writeJSON(w, 200, catalog)
		case "/extensions/" + extUID:
			writeJSON(w, 200, catalog[1:len(catalog)-1])
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := newTestClient(srv.URL)
	list, err := c.ListExtensions(context.Background())
	if err != nil || len(list) != 1 || list[0].Name != "Magic Link" || len(list[0].KeycloakVersions) != 2 {
		t.Fatalf("ListExtensions: %+v, %v", list, err)
	}
	if list[0].RepositoryURL != "" {
		t.Fatalf("expected null repository_url to map to empty, got %q", list[0].RepositoryURL)
	}
	got, err := c.GetExtension(context.Background(), extUID)
	if err != nil || got.Description != "Passwordless login" {
		t.Fatalf("GetExtension: %+v, %v", got, err)
	}
}

func TestClusterExtensionLifecycle(t *testing.T) {
	installed := `{"extension_id":"` + extUID + `","extension_name":"Magic Link","extension_source":"marketplace",` +
		`"installed_at":"2026-01-01T00:00:00Z","installed_version":"1.0.0","available_version":"1.1.0",` +
		`"last_status_change_at":null,"parameters":{},"status":"installing","upgrade_available":true}`
	base := "/clusters/" + cuid + "/extensions"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == base:
			writeJSON(w, 200, "["+installed+"]")
		case r.Method == http.MethodPost && r.URL.Path == base:
			writeJSON(w, http.StatusAccepted, installed)
		case r.Method == http.MethodPost && r.URL.Path == base+"/"+extUID+"/upgrade":
			writeJSON(w, http.StatusAccepted, installed)
		case r.Method == http.MethodDelete && r.URL.Path == base+"/"+extUID:
			w.WriteHeader(http.StatusAccepted)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := newTestClient(srv.URL)
	ext, err := c.InstallExtension(context.Background(), cuid, extUID, map[string]string{"api_key": "secret"})
	if err != nil || ext.Status != "installing" || !ext.UpgradeAvailable || ext.AvailableVersion != "1.1.0" {
		t.Fatalf("InstallExtension: %+v, %v", ext, err)
	}
	got, err := c.GetClusterExtension(context.Background(), cuid, extUID)
	if err != nil || got.InstalledVersion != "1.0.0" {
		t.Fatalf("GetClusterExtension: %+v, %v", got, err)
	}
	if _, err := c.UpgradeClusterExtension(context.Background(), cuid, extUID); err != nil {
		t.Fatalf("UpgradeClusterExtension: %v", err)
	}
	if err := c.UninstallExtension(context.Background(), cuid, extUID); err != nil {
		t.Fatalf("UninstallExtension: %v", err)
	}
}

func TestGetClusterExtensionNotInstalled(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, 200, "[]")
	}))
	defer srv.Close()

	_, err := newTestClient(srv.URL).GetClusterExtension(context.Background(), cuid, extUID)
	if !IsNotFound(err) {
		t.Fatalf("want IsNotFound for an uninstalled extension, got %v", err)
	}
}

// assertExtensionRequest checks what every cluster extension call must send:
// the method, the path and the credentials and version headers.
func assertExtensionRequest(t *testing.T, r *http.Request, method, path string) {
	t.Helper()
	if r.Method != method || r.URL.Path != path {
		t.Errorf("request = %s %s, want %s %s", r.Method, r.URL.Path, method, path)
	}
	if got := r.Header.Get("API-Key"); got != "sk_sc_test_aaa_bbb" {
		t.Errorf("API-Key header = %q", got)
	}
	if got := r.Header.Get("API-Version"); got != "2026-03-01" {
		t.Errorf("API-Version header = %q", got)
	}
}

func TestInstallExtensionRequest(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assertExtensionRequest(t, r, http.MethodPost, "/clusters/"+cuid+"/extensions")
		var body struct {
			ExtensionID string            `json:"extension_id"`
			Parameters  map[string]string `json:"parameters"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.ExtensionID != extUID || body.Parameters["api_key"] != "secret" || len(body.Parameters) != 1 {
			t.Errorf("body = %+v (%v)", body, err)
		}
		writeJSON(w, http.StatusAccepted, installJSON("installing", "1.0.0", "1.0.0", false))
	}))
	defer srv.Close()
	ext, err := newTestClient(srv.URL).InstallExtension(t.Context(), cuid, extUID, map[string]string{"api_key": "secret"})
	if err != nil || ext.Status != ClusterExtensionInstalling || ext.InstalledVersion != "1.0.0" {
		t.Fatalf("ext=%+v err=%v", ext, err)
	}

	// Without parameters the field is left out, not sent empty.
	noParams := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if strings.Contains(string(raw), "parameters") {
			t.Errorf("body = %s, want no parameters", raw)
		}
		writeJSON(w, http.StatusAccepted, installJSON("installing", "1.0.0", "1.0.0", false))
	}))
	defer noParams.Close()
	if _, err := newTestClient(noParams.URL).InstallExtension(t.Context(), cuid, extUID, nil); err != nil {
		t.Fatal(err)
	}
}

func TestUpgradeClusterExtensionRequest(t *testing.T) {
	t.Run("a 202 is decoded and the call has no body", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			assertExtensionRequest(t, r, http.MethodPost, "/clusters/"+cuid+"/extensions/"+extUID+"/upgrade")
			if raw, _ := io.ReadAll(r.Body); len(raw) != 0 {
				t.Errorf("body = %q, want none", raw)
			}
			w.Header().Set("Location", "/clusters/"+cuid+"/extensions")
			writeJSON(w, http.StatusAccepted, installJSON("installing", "1.0.0", "1.1.0", false))
		}))
		defer srv.Close()
		ext, err := newTestClient(srv.URL).UpgradeClusterExtension(t.Context(), cuid, extUID)
		if err != nil {
			t.Fatal(err)
		}
		if ext.ExtensionID != extUID || ext.Status != ClusterExtensionInstalling || ext.InstalledVersion != "1.0.0" || ext.AvailableVersion != "1.1.0" || ext.UpgradeAvailable {
			t.Fatalf("ext = %+v", ext)
		}
	})
	t.Run("a null available_version decodes as empty", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, http.StatusAccepted, installJSON("installing", "1.0.0", "", false))
		}))
		defer srv.Close()
		ext, err := newTestClient(srv.URL).UpgradeClusterExtension(t.Context(), cuid, extUID)
		if err != nil || ext.AvailableVersion != "" {
			t.Fatalf("ext=%+v err=%v", ext, err)
		}
	})
	for _, tc := range []struct {
		name   string
		status int
		title  string
		detail string
		check  func(error) bool
	}{
		{"404 reads as not found", http.StatusNotFound, "Not Found", "extension is not installed", IsNotFound},
		{"409 reads as a conflict", http.StatusConflict, "Conflict", "already at the latest version", IsConflict},
		{"403 is neither", http.StatusForbidden, "Forbidden", "missing scope", func(err error) bool { return !IsNotFound(err) && !IsConflict(err) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/problem+json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(`{"title":"` + tc.title + `","detail":"` + tc.detail + `"}`))
			}))
			defer srv.Close()
			_, err := newTestClient(srv.URL).UpgradeClusterExtension(t.Context(), cuid, extUID)
			apiErr, ok := AsAPIError(err)
			if !ok || apiErr.StatusCode != tc.status || apiErr.Problem.Title != tc.title || apiErr.Problem.Detail != tc.detail || !tc.check(err) {
				t.Fatalf("err = %v", err)
			}
		})
	}
	t.Run("a 409 marked retryable is returned at once", func(t *testing.T) {
		var posts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			posts.Add(1)
			w.Header().Set("Retry-After", "0")
			writeJSON(w, http.StatusConflict, `{"title":"Conflict","detail":"an upgrade is already running"}`)
		}))
		defer srv.Close()
		_, err := newTestClient(srv.URL).UpgradeClusterExtension(t.Context(), cuid, extUID)
		if !IsConflict(err) || posts.Load() != 1 {
			t.Fatalf("err=%v posts=%d, want a conflict after exactly one POST", err, posts.Load())
		}
	})
	t.Run("a 503 is still retried", func(t *testing.T) {
		var posts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if posts.Add(1) == 1 {
				w.Header().Set("Retry-After", "0")
				writeJSON(w, http.StatusServiceUnavailable, `{"title":"Service Unavailable"}`)
				return
			}
			writeJSON(w, http.StatusAccepted, installJSON("installing", "1.0.0", "1.1.0", false))
		}))
		defer srv.Close()
		if _, err := newTestClient(srv.URL).UpgradeClusterExtension(t.Context(), cuid, extUID); err != nil || posts.Load() != 2 {
			t.Fatalf("err=%v posts=%d, want success on the second POST", err, posts.Load())
		}
	})
}

func TestUninstallExtensionRequest(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assertExtensionRequest(t, r, http.MethodDelete, "/clusters/"+cuid+"/extensions/"+extUID)
		writeJSON(w, http.StatusAccepted, installJSON("removing", "1.0.0", "1.0.0", false))
	}))
	defer srv.Close()
	if err := newTestClient(srv.URL).UninstallExtension(t.Context(), cuid, extUID); err != nil {
		t.Fatal(err)
	}

	gone := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusNotFound, `{"title":"Not Found"}`)
	}))
	defer gone.Close()
	if err := newTestClient(gone.URL).UninstallExtension(t.Context(), cuid, extUID); !IsNotFound(err) {
		t.Fatalf("err = %v, want not found", err)
	}
}
