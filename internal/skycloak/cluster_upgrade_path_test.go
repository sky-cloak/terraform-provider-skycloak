package skycloak

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const upgradePathID = "22222222-2222-2222-2222-222222222222"

func upgradePathBody(status, reached string) string {
	return `{"id":"` + upgradePathID + `","cluster_id":"` + cuid + `","from_version":"26.1.0","target_version":"26.3.0",` +
		`"timing":"now","force":false,"status":"` + status + `","reached_version":"` + reached + `",` +
		`"steps":[{"version":"26.2.0","state":"done","is_major_change":false,"has_breaking_changes":false},` +
		`{"version":"26.3.0","state":"running","is_major_change":false,"has_breaking_changes":false}],` +
		`"created_at":"2026-01-01T00:00:00Z"}`
}

func TestStartClusterUpgradePath(t *testing.T) {
	var sent map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/clusters/"+cuid+"/upgrade-paths" {
			http.NotFound(w, r)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &sent)
		writeJSON(w, 202, upgradePathBody("running", "26.1.0"))
	}))
	defer srv.Close()

	run, err := newTestClient(srv.URL).StartClusterUpgradePath(context.Background(), cuid, "26.3.0", UpgradeTimingNow, true)
	if err != nil {
		t.Fatalf("StartClusterUpgradePath: %v", err)
	}
	if sent["target_version"] != "26.3.0" || sent["timing"] != "now" || sent["force"] != true {
		t.Fatalf("unexpected body: %v", sent)
	}
	if run.ID != upgradePathID || run.Status != "running" || run.ReachedVersion != "26.1.0" || len(run.Steps) != 2 {
		t.Fatalf("unexpected run: %+v", run)
	}
	if run.Finished() {
		t.Fatal("a running path is not finished")
	}
}

func TestStartClusterUpgradePathOmitsForceWhenOff(t *testing.T) {
	var sent map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &sent)
		writeJSON(w, 202, upgradePathBody("pending", "26.1.0"))
	}))
	defer srv.Close()

	if _, err := newTestClient(srv.URL).StartClusterUpgradePath(context.Background(), cuid, "26.3.0", UpgradeTimingMaintenanceWindow, false); err != nil {
		t.Fatal(err)
	}
	if _, ok := sent["force"]; ok || sent["timing"] != "maintenance_window" {
		t.Fatalf("unexpected body: %v", sent)
	}
}

func TestStartClusterUpgradePathRefused(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(422)
		_, _ = w.Write([]byte(`{"type":"about:blank","title":"Unprocessable","status":422,"detail":"2 versions block the path",` +
			`"blockers":[` +
			`{"version":"26.2.0","kind":"breaking_change","overridable":true,"detail":"Breaking changes","breaking_changes":["Hostname option removed"]},` +
			`{"version":"26.3.0","kind":"extension","overridable":false,"detail":"No compatible build","extensions":["my-ext"]}]}`))
	}))
	defer srv.Close()

	_, err := newTestClient(srv.URL).StartClusterUpgradePath(context.Background(), cuid, "26.3.0", UpgradeTimingNow, false)
	var refused *UpgradePathRefusedError
	if !errors.As(err, &refused) {
		t.Fatalf("want *UpgradePathRefusedError, got %v", err)
	}
	if len(refused.Blockers) != 2 || !refused.HasOverridable() {
		t.Fatalf("unexpected blockers: %+v", refused.Blockers)
	}
	msg := err.Error()
	for _, want := range []string{"26.2.0", "breaking_change", "Hostname option removed", "accepted with force", "26.3.0", "extension", "my-ext"} {
		if !strings.Contains(msg, want) {
			t.Errorf("error %q lacks %q", msg, want)
		}
	}
}

func TestStartClusterUpgradePathConflict(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(409)
		_, _ = w.Write([]byte(`{"title":"Conflict","status":409,"detail":"the cluster already has an active upgrade path"}`))
	}))
	defer srv.Close()

	_, err := newTestClient(srv.URL).StartClusterUpgradePath(context.Background(), cuid, "26.3.0", UpgradeTimingNow, false)
	apiErr, ok := AsAPIError(err)
	if !ok || apiErr.StatusCode != 409 || !strings.Contains(err.Error(), "active upgrade path") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestWaitForClusterUpgradePath(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/clusters/"+cuid+"/upgrade-paths/"+upgradePathID {
			http.NotFound(w, r)
			return
		}
		calls++
		if calls < 3 {
			writeJSON(w, 200, upgradePathBody("running", "26.2.0"))
			return
		}
		writeJSON(w, 200, upgradePathBody("completed", "26.3.0"))
	}))
	defer srv.Close()

	got, err := newTestClient(srv.URL).WaitForClusterUpgradePath(context.Background(), cuid, upgradePathID, time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != UpgradePathCompleted || got.ReachedVersion != "26.3.0" || calls != 3 {
		t.Fatalf("unexpected result %+v after %d reads", got, calls)
	}
}

func TestWaitForClusterUpgradePathTimeoutKeepsLastRead(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, 200, upgradePathBody("running", "26.2.0"))
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	got, err := newTestClient(srv.URL).WaitForClusterUpgradePath(ctx, cuid, upgradePathID, 5*time.Millisecond)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("want deadline error, got %v", err)
	}
	if got == nil || got.ReachedVersion != "26.2.0" {
		t.Fatalf("last read lost: %+v", got)
	}
}

func TestGetClusterUpgradePathRunRejectsBadID(t *testing.T) {
	if _, err := newTestClient("http://127.0.0.1:1").GetClusterUpgradePathRun(context.Background(), cuid, "not-a-uuid"); err == nil {
		t.Fatal("want an error for an invalid path id")
	}
}
