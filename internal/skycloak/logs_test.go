package skycloak

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"testing"

	"github.com/sky-cloak/terraform-provider-skycloak/internal/apiclient"
)

func TestClusterLogsEventsBuild(t *testing.T) {
	const bid = "88888888-8888-8888-8888-888888888888"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/clusters/" + cuid + "/logs":
			writeJSON(w, 200, `[{"category":"org.keycloak","level":"INFO","message":"started","source":"kc","thread_name":"main","timestamp":"2026-01-01T00:00:00Z"}]`)
		case "/clusters/" + cuid + "/security-logs":
			writeJSON(w, 200, `[{"id":"s1","type":"waf","action":"blocked","source_ip":"1.2.3.4","country":"US","method":"GET","uri":"/","message":"blocked","matched_rules":[],"anomaly_score":null,"attack_type":null,"timestamp":"2026-01-01T00:00:00Z"}]`)
		case "/clusters/" + cuid + "/events":
			writeJSON(w, 200, `[{"category":"user","type":"LOGIN","realm_name":"app","client_id":"web","username":"jdoe","ip_address":"1.2.3.4","timestamp":"2026-01-01T00:00:00Z"}]`)
		case "/clusters/" + cuid + "/builds/" + bid:
			writeJSON(w, 200, `{"id":"`+bid+`","status":"completed","phase":"done","progress":100,"error":null,"logs":["step 1","step 2"],"started_at":"2026-01-01T00:00:00Z","completed_at":"2026-01-01T00:05:00Z"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := newTestClient(srv.URL)
	if logs, err := c.ListClusterLogs(context.Background(), cuid, LogQuery{Limit: 10, Level: "INFO"}); err != nil || len(logs) != 1 || logs[0].Level != "INFO" {
		t.Fatalf("ListClusterLogs: %+v, %v", logs, err)
	}
	if sl, err := c.ListClusterSecurityLogs(context.Background(), cuid, 10, ""); err != nil || len(sl) != 1 || sl[0].Action != "blocked" {
		t.Fatalf("ListClusterSecurityLogs: %+v, %v", sl, err)
	}
	if ev, err := c.ListClusterEvents(context.Background(), cuid, EventQuery{Limit: 10, Category: "user"}); err != nil || len(ev) != 1 || ev[0].Username != "jdoe" {
		t.Fatalf("ListClusterEvents: %+v, %v", ev, err)
	}
}

func TestClusterEventsQueryKeepsReservedCharacters(t *testing.T) {
	const search = `a&b=c,d #e+f%g;h`
	const username = "jane+test@example.com"
	var got url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var err error
		if got, err = url.ParseQuery(r.URL.RawQuery); err != nil {
			t.Errorf("parse query %q: %v", r.URL.RawQuery, err)
		}
		writeJSON(w, 200, `[]`)
	}))
	defer srv.Close()

	q := EventQuery{Limit: 10, Username: username, Search: search}
	if _, err := newTestClient(srv.URL).ListClusterEvents(context.Background(), cuid, q); err != nil {
		t.Fatalf("ListClusterEvents: %v", err)
	}
	want := url.Values{"limit": {"10"}, "username": {username}, "search": {search}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("query = %v, want %v", got, want)
	}
}

func TestClusterEventsQueryRepeatsListValues(t *testing.T) {
	var got url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var err error
		if got, err = url.ParseQuery(r.URL.RawQuery); err != nil {
			t.Errorf("parse query %q: %v", r.URL.RawQuery, err)
		}
		writeJSON(w, 200, `[]`)
	}))
	defer srv.Close()

	// A comma inside a value must not split it into two list items.
	params := &apiclient.ListClusterEventsParams{
		ClientIds:      &[]string{"web,admin", "cli"},
		Types:          &[]apiclient.UserEventType{"LOGIN", "LOGOUT"},
		OperationTypes: &[]apiclient.AdminOperationType{"CREATE", "DELETE"},
	}
	if _, err := newTestClient(srv.URL).gen.ListClusterEventsWithResponse(context.Background(), cid(cuid), params); err != nil {
		t.Fatalf("ListClusterEvents: %v", err)
	}
	want := url.Values{
		"client_ids":      {"web,admin", "cli"},
		"types":           {"LOGIN", "LOGOUT"},
		"operation_types": {"CREATE", "DELETE"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("query = %v, want %v", got, want)
	}
}
