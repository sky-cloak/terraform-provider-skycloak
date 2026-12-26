package skycloak

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

const (
	testMemberID  = "55555555-5555-4555-8555-555555555555"
	testMemberID2 = "66666666-6666-4666-8666-666666666666"
)

func memberServer(t *testing.T) (*PlatformClient, *[]recordedCall) {
	t.Helper()
	var calls []recordedCall
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		calls = append(calls, recordedCall{r.Method, r.URL.RequestURI(), r.Header.Get("Content-Type"), string(b)})
		w.Header().Set("Content-Type", "application/json")
		first := `{"id":"` + testMemberID + `","name":"Ada","email":"ada@example.com","role":"owner","joinedAt":"2026-12-01T10:00:00Z"}`
		second := `{"id":"` + testMemberID2 + `","name":"Bo","email":"Bo@Example.com","role":"member","projectId":"` + testProjectID + `","joinedAt":"2026-12-02T10:00:00Z"}`
		switch {
		case r.Method == http.MethodGet && r.URL.Query().Get("cursor") == "":
			_, _ = w.Write([]byte(`{"items":[` + first + `],"nextCursor":"page2"}`))
		case r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`{"items":[` + second + `]}`))
		case r.Method == http.MethodPatch:
			_, _ = w.Write([]byte(second))
		case r.Method == http.MethodDelete && r.URL.Path[len(r.URL.Path)-36:] == testMemberID:
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"title":"Conflict","status":409,"detail":"The last Owner cannot be removed."}`))
		case r.Method == http.MethodDelete:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	t.Cleanup(srv.Close)
	c, err := NewPlatform(srv.URL, "pk_test", WithHTTPClient(srv.Client()))
	if err != nil {
		t.Fatal(err)
	}
	return c, &calls
}

func TestListWorkspaceMembersFollowsPages(t *testing.T) {
	c, calls := memberServer(t)
	members, err := c.ListWorkspaceMembers(context.Background(), testWorkspaceID)
	if err != nil {
		t.Fatal(err)
	}
	if len(members) != 2 || members[0].Role != MemberRoleOwner || members[0].ProjectID != "" ||
		members[1].ProjectID != testProjectID || members[1].JoinedAt != "2026-12-02T10:00:00Z" {
		t.Errorf("members = %+v", members)
	}
	if len(*calls) != 2 || (*calls)[1].path != "/v1/workspaces/"+testWorkspaceID+"/members?cursor=page2" {
		t.Errorf("calls = %+v", *calls)
	}
}

func TestFindWorkspaceMemberIgnoresCase(t *testing.T) {
	c, _ := memberServer(t)
	m, err := c.FindWorkspaceMember(context.Background(), testWorkspaceID, "bo@example.COM")
	if err != nil || m == nil || m.ID != testMemberID2 {
		t.Fatalf("member = %+v, err = %v", m, err)
	}
	m, err = c.FindWorkspaceMember(context.Background(), testWorkspaceID, "nobody@example.com")
	if err != nil || m != nil {
		t.Errorf("want no member, got %+v, err = %v", m, err)
	}
}

func TestUpdateWorkspaceMemberSendsOnlyWhatIsSet(t *testing.T) {
	c, calls := memberServer(t)
	role := MemberRoleAdmin
	if _, err := c.UpdateWorkspaceMember(context.Background(), testWorkspaceID, testMemberID2, WorkspaceMemberUpdate{Role: &role}); err != nil {
		t.Fatal(err)
	}
	call := (*calls)[0]
	if call.method != http.MethodPatch || call.path != "/v1/workspaces/"+testWorkspaceID+"/members/"+testMemberID2 {
		t.Errorf("call = %+v", call)
	}
	var sent map[string]any
	_ = json.Unmarshal([]byte(call.body), &sent)
	if len(sent) != 1 || sent["role"] != "admin" {
		t.Errorf("sent = %v", sent)
	}

	project := testProjectID
	if _, err := c.UpdateWorkspaceMember(context.Background(), testWorkspaceID, testMemberID2, WorkspaceMemberUpdate{ProjectID: &project}); err != nil {
		t.Fatal(err)
	}
	sent = nil
	_ = json.Unmarshal([]byte((*calls)[1].body), &sent)
	if len(sent) != 1 || sent["projectId"] != testProjectID {
		t.Errorf("sent = %v", sent)
	}
}

func TestRemoveWorkspaceMember(t *testing.T) {
	c, _ := memberServer(t)
	if err := c.RemoveWorkspaceMember(context.Background(), testWorkspaceID, testMemberID2); err != nil {
		t.Fatal(err)
	}
	err := c.RemoveWorkspaceMember(context.Background(), testWorkspaceID, testMemberID)
	e, ok := AsAPIError(err)
	if !ok || e.StatusCode != http.StatusConflict {
		t.Errorf("want a 409, got %v", err)
	}
}
