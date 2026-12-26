package skycloak

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

const testAppID = "44444444-4444-4444-8444-444444444444"

// appServer answers the workspace list and the app calls and records what it
// was sent. Only the create answer carries a client secret.
func appServer(t *testing.T) (*PlatformClient, *[]recordedCall) {
	t.Helper()
	var mu sync.Mutex
	var calls []recordedCall
	app := `"id":"` + testAppID + `","projectId":"` + testProjectID + `","name":"Web","clientId":"cid_1","clientType":"confidential",` +
		`"grantTypes":["authorization_code","refresh_token"],"redirectUris":["https://app.example.com/callback"],` +
		`"createdAt":"2026-12-01T10:00:00Z"`
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		calls = append(calls, recordedCall{r.Method, r.URL.Path, r.Header.Get("Content-Type"), string(b)})
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/v1/workspaces":
			_, _ = w.Write([]byte(`{"items":[{"id":"` + testWorkspaceID + `","name":"Acme","createdAt":"2026-12-01T10:00:00Z","status":"active"}]}`))
		case r.Method == http.MethodPost:
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{` + app + `,"clientSecret":"s3cret"}`))
		case r.Method == http.MethodDelete:
			w.WriteHeader(http.StatusNoContent)
		case strings.HasSuffix(r.URL.Path, testAppID):
			_, _ = w.Write([]byte(`{` + app + `}`))
		default:
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"title":"Not Found","status":404,"detail":"No such app.","code":"not_found","message":"No such app."}`))
		}
	}))
	t.Cleanup(srv.Close)
	c, err := NewPlatform(srv.URL, "pk_test", WithHTTPClient(srv.Client()))
	if err != nil {
		t.Fatal(err)
	}
	return c, &calls
}

func TestAppLifecycle(t *testing.T) {
	ctx := context.Background()
	c, calls := appServer(t)
	base := "/v1/workspaces/" + testWorkspaceID + "/projects/" + testProjectID + "/apps"

	created, err := c.CreateApp(ctx, testProjectID, AppCreate{
		Name:         "Web",
		ClientType:   AppClientTypeConfidential,
		GrantTypes:   []string{"authorization_code", "refresh_token"},
		RedirectURIs: []string{"https://app.example.com/callback"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if created.ID != testAppID || created.ProjectID != testProjectID || created.ClientID != "cid_1" ||
		created.ClientSecret != "s3cret" || created.ClientType != AppClientTypeConfidential || len(created.GrantTypes) != 2 {
		t.Errorf("unexpected app %+v", created)
	}

	got, err := c.GetApp(ctx, testProjectID, testAppID)
	if err != nil || got.Name != "Web" || got.ClientSecret != "" {
		t.Fatalf("GetApp = %+v, %v", got, err)
	}
	if got.PostLogoutRedirectURIs == nil || got.AllowedResources == nil {
		t.Error("absent lists must read as empty, not nil")
	}

	name, par := "Web 2", true
	if _, err := c.UpdateApp(ctx, testProjectID, testAppID, AppUpdate{Name: &name, RequirePar: &par, RemoveBackchannelLogoutURI: true}); err != nil {
		t.Fatal(err)
	}
	if err := c.DeleteApp(ctx, testProjectID, testAppID); err != nil {
		t.Fatal(err)
	}

	byMethod := map[string]recordedCall{}
	for _, call := range *calls {
		byMethod[call.method] = call
	}
	if byMethod["POST"].path != base {
		t.Errorf("create path = %s", byMethod["POST"].path)
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(byMethod["POST"].body), &body); err != nil {
		t.Fatal(err)
	}
	if body["name"] != "Web" || body["clientType"] != "confidential" {
		t.Errorf("create body = %v", body)
	}
	if _, ok := body["backchannelLogoutUri"]; ok {
		t.Error("create sent an empty backchannelLogoutUri")
	}
	patch := byMethod["PATCH"]
	if patch.contentType != "application/merge-patch+json" || patch.path != base+"/"+testAppID {
		t.Errorf("update sent %s %s", patch.contentType, patch.path)
	}
	for _, want := range []string{`"name":"Web 2"`, `"requirePar":true`, `"backchannelLogoutUri":null`} {
		if !strings.Contains(patch.body, want) {
			t.Errorf("update body %s lacks %s", patch.body, want)
		}
	}
	for _, unwanted := range []string{"redirectUris", "grantTypes", "requireDpop", "allowedResources"} {
		if strings.Contains(patch.body, unwanted) {
			t.Errorf("update body names %s: %s", unwanted, patch.body)
		}
	}
	if byMethod["DELETE"].path != base+"/"+testAppID {
		t.Errorf("delete path = %s", byMethod["DELETE"].path)
	}
}

func TestAppNotFound(t *testing.T) {
	c, _ := appServer(t)
	if _, err := c.GetApp(context.Background(), testProjectID, "55555555-5555-4555-8555-555555555555"); !IsNotFound(err) {
		t.Fatalf("want a not found error, got %v", err)
	}
}
