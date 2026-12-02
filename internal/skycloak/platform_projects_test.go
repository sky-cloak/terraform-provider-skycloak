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

const (
	testWorkspaceID = "11111111-1111-4111-8111-111111111111"
	testProjectID   = "22222222-2222-4222-8222-222222222222"
)

type recordedCall struct {
	method, path, contentType, body string
}

// projectServer answers the workspace list and the project calls and records
// what it was sent.
func projectServer(t *testing.T, workspaces int) (*PlatformClient, *[]recordedCall) {
	t.Helper()
	var mu sync.Mutex
	var calls []recordedCall
	project := `{"id":"` + testProjectID + `","workspaceId":"` + testWorkspaceID + `","name":"acme-x1","region":"eu",` +
		`"environment":"staging","displayName":"Acme","address":"acme-x1.eu.skycloakid.com",` +
		`"issuer":"https://acme-x1.eu.skycloakid.com","createdAt":"2026-12-01T10:00:00Z","state":"active"}`
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		calls = append(calls, recordedCall{r.Method, r.URL.Path, r.Header.Get("Content-Type"), string(b)})
		mu.Unlock()
		switch {
		case r.URL.Path == "/v1/workspaces":
			items := make([]string, workspaces)
			for i := range items {
				items[i] = `{"id":"` + testWorkspaceID + `","name":"Acme","createdAt":"2026-12-01T10:00:00Z","status":"active"}`
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"items":[` + strings.Join(items, ",") + `]}`))
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/projects"):
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(project))
		case r.Method == http.MethodDelete && strings.HasSuffix(r.URL.Path, testProjectID):
			w.WriteHeader(http.StatusNoContent)
		case strings.HasSuffix(r.URL.Path, testProjectID):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(project))
		default:
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"title":"Not Found","status":404,"detail":"No such project.","code":"not_found","message":"No such project."}`))
		}
	}))
	t.Cleanup(srv.Close)
	c, err := NewPlatform(srv.URL, "pk_test", WithHTTPClient(srv.Client()))
	if err != nil {
		t.Fatal(err)
	}
	return c, &calls
}

func TestProjectLifecycle(t *testing.T) {
	ctx := context.Background()
	c, calls := projectServer(t, 1)

	created, err := c.CreateProject(ctx, ProjectCreate{DisplayName: "Acme", Region: "eu", Environment: "staging"})
	if err != nil {
		t.Fatal(err)
	}
	if created.ID != testProjectID || created.WorkspaceID != testWorkspaceID || created.Name != "acme-x1" ||
		created.Address != "acme-x1.eu.skycloakid.com" || created.Issuer != "https://acme-x1.eu.skycloakid.com" ||
		created.State != ProjectStateActive || created.Environment != "staging" || created.Region != "eu" {
		t.Errorf("unexpected project %+v", created)
	}

	got, err := c.GetProject(ctx, testProjectID)
	if err != nil || got.DisplayName != "Acme" {
		t.Fatalf("GetProject = %+v, %v", got, err)
	}

	name, env := "Acme EU", "production"
	if _, err := c.UpdateProject(ctx, testProjectID, ProjectUpdate{DisplayName: &name, Environment: &env}); err != nil {
		t.Fatal(err)
	}
	if err := c.DeleteProject(ctx, testProjectID); err != nil {
		t.Fatal(err)
	}

	byMethod := map[string]recordedCall{}
	for _, call := range *calls {
		byMethod[call.method] = call
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(byMethod["POST"].body), &body); err != nil {
		t.Fatal(err)
	}
	if body["displayName"] != "Acme" || body["region"] != "eu" || body["environment"] != "staging" {
		t.Errorf("create body = %v", body)
	}
	patch := byMethod["PATCH"]
	if patch.contentType != "application/merge-patch+json" || patch.path != "/v1/workspaces/"+testWorkspaceID+"/projects/"+testProjectID {
		t.Errorf("update sent %s %s", patch.contentType, patch.path)
	}
	if !strings.Contains(patch.body, `"displayName":"Acme EU"`) || !strings.Contains(patch.body, `"environment":"production"`) {
		t.Errorf("update body = %s", patch.body)
	}
	if byMethod["DELETE"].path != "/v1/workspaces/"+testWorkspaceID+"/projects/"+testProjectID {
		t.Errorf("delete path = %s", byMethod["DELETE"].path)
	}

	workspaceReads := 0
	for _, call := range *calls {
		if call.path == "/v1/workspaces" {
			workspaceReads++
		}
	}
	if workspaceReads != 1 {
		t.Errorf("the workspace was read %d times, want once", workspaceReads)
	}
}

func TestProjectUpdateOmitsUnchangedFields(t *testing.T) {
	c, calls := projectServer(t, 1)
	name := "Only the name"
	if _, err := c.UpdateProject(context.Background(), testProjectID, ProjectUpdate{DisplayName: &name}); err != nil {
		t.Fatal(err)
	}
	for _, call := range *calls {
		if call.method == "PATCH" && strings.Contains(call.body, "environment") {
			t.Errorf("update body names the environment: %s", call.body)
		}
	}
}

func TestProjectNotFound(t *testing.T) {
	c, _ := projectServer(t, 1)
	_, err := c.GetProject(context.Background(), "33333333-3333-4333-8333-333333333333")
	if !IsNotFound(err) {
		t.Fatalf("want a not found error, got %v", err)
	}
}

func TestWorkspaceIDNeedsExactlyOneWorkspace(t *testing.T) {
	for _, n := range []int{0, 2} {
		c, _ := projectServer(t, n)
		if _, err := c.WorkspaceID(context.Background()); err == nil {
			t.Errorf("%d workspaces: want an error", n)
		}
	}
}

func TestProjectWithoutEnvironmentIsRefused(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/workspaces" {
			_, _ = w.Write([]byte(`{"items":[{"id":"` + testWorkspaceID + `","name":"Acme","createdAt":"2026-12-01T10:00:00Z","status":"active"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"id":"` + testProjectID + `","name":"acme-x1","region":"eu","displayName":"Acme","state":"active"}`))
	}))
	t.Cleanup(srv.Close)
	c, err := NewPlatform(srv.URL, "pk_test", WithHTTPClient(srv.Client()))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.GetProject(context.Background(), testProjectID); err == nil {
		t.Error("want an error for a project without an environment")
	}
}
