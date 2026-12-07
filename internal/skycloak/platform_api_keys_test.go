package skycloak

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const testAPIKeyID = "33333333-3333-4333-8333-333333333333"

func apiKeyServer(t *testing.T) (*PlatformClient, *[]recordedCall) {
	t.Helper()
	var calls []recordedCall
	key := `"id":"` + testAPIKeyID + `","workspaceId":"` + testWorkspaceID + `","name":"ci","prefix":"sk_ab12",` +
		`"scopes":["projects:read","apps:read"],"projectId":"` + testProjectID + `","expiresAt":"2027-01-31T00:00:00Z",` +
		`"createdAt":"2026-12-01T10:00:00Z"`
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		calls = append(calls, recordedCall{r.Method, r.URL.Path, r.Header.Get("Content-Type"), string(b)})
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/v1/workspaces":
			_, _ = w.Write([]byte(`{"items":[{"id":"` + testWorkspaceID + `","name":"Acme","createdAt":"2026-12-01T10:00:00Z","status":"active"}]}`))
		case r.Method == http.MethodPost:
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{` + key + `,"secret":"sk_secret_value"}`))
		case r.Method == http.MethodDelete:
			w.WriteHeader(http.StatusNoContent)
		case strings.HasSuffix(r.URL.Path, testAPIKeyID):
			_, _ = w.Write([]byte(`{` + key + `}`))
		default:
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"title":"Not Found","status":404,"detail":"No such key.","code":"not_found","message":"No such key."}`))
		}
	}))
	t.Cleanup(srv.Close)
	c, err := NewPlatform(srv.URL, "pk_test", WithHTTPClient(srv.Client()))
	if err != nil {
		t.Fatal(err)
	}
	return c, &calls
}

func TestCreateWorkspaceAPIKeySendsFieldsAndReturnsSecret(t *testing.T) {
	c, calls := apiKeyServer(t)
	exp := time.Date(2027, 1, 31, 0, 0, 0, 0, time.UTC)
	k, err := c.CreateWorkspaceAPIKey(context.Background(), WorkspaceAPIKeyCreate{
		Name: "ci", Scopes: []string{"projects:read", "apps:read"}, ProjectID: testProjectID, ExpiresAt: &exp,
	})
	if err != nil {
		t.Fatal(err)
	}
	if k.Secret != "sk_secret_value" || k.ID != testAPIKeyID || k.ProjectID != testProjectID || k.ExpiresAt != "2027-01-31T00:00:00Z" || len(k.Scopes) != 2 {
		t.Errorf("key = %+v", k)
	}
	var sent map[string]any
	if err := json.Unmarshal([]byte((*calls)[len(*calls)-1].body), &sent); err != nil {
		t.Fatal(err)
	}
	if sent["name"] != "ci" || sent["projectId"] != testProjectID || sent["expiresAt"] != "2027-01-31T00:00:00Z" || len(sent["scopes"].([]any)) != 2 {
		t.Errorf("sent = %v", sent)
	}
}

func TestCreateWorkspaceAPIKeyLeavesOutWhatIsNotSet(t *testing.T) {
	c, calls := apiKeyServer(t)
	if _, err := c.CreateWorkspaceAPIKey(context.Background(), WorkspaceAPIKeyCreate{Name: "ci"}); err != nil {
		t.Fatal(err)
	}
	var sent map[string]any
	_ = json.Unmarshal([]byte((*calls)[len(*calls)-1].body), &sent)
	for _, k := range []string{"scopes", "projectId", "expiresAt"} {
		if _, ok := sent[k]; ok {
			t.Errorf("%s was sent", k)
		}
	}
}

func TestGetAndRevokeWorkspaceAPIKey(t *testing.T) {
	c, _ := apiKeyServer(t)
	k, err := c.GetWorkspaceAPIKey(context.Background(), testAPIKeyID)
	if err != nil {
		t.Fatal(err)
	}
	if k.Secret != "" || k.Prefix != "sk_ab12" {
		t.Errorf("key = %+v", k)
	}
	if err := c.RevokeWorkspaceAPIKey(context.Background(), testAPIKeyID); err != nil {
		t.Fatal(err)
	}
	_, err = c.GetWorkspaceAPIKey(context.Background(), "44444444-4444-4444-8444-444444444444")
	if !IsNotFound(err) {
		t.Errorf("want not found, got %v", err)
	}
}
