package skycloak

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// scanExtensionJSON is a custom extension as the API returns it.
func scanExtensionJSON(status, message string) string {
	st, msg := "null", "null"
	if status != "" {
		st = `"` + status + `"`
	}
	if message != "" {
		msg = `"` + message + `"`
	}
	return `{"id":"` + extUID + `","name":"Magic Link","description":null,"source":"custom","version":"1.2.0",` +
		`"previous_versions":[{"version":"1.0.0","created_at":"2026-01-01T00:00:00Z"},{"version":"1.1.0","created_at":"2026-02-01T00:00:00Z"}],` +
		`"keycloak_versions":["26"],"documentation_url":null,"repository_url":null,"icon_url":null,` +
		`"created_at":"2026-01-01T00:00:00Z","updated_at":"2026-03-01T00:00:00Z","uploaded_at":"2026-01-01T00:00:00Z",` +
		`"parameter_type":"env","parameters":[],"file_size_bytes":10,"original_jar_name":"a.jar","quick_start_steps":null,` +
		`"usage_notes":null,"scan_message":` + msg + `,"scan_status":` + st + `}`
}

// scanCtx bounds a wait, so a wait that never ends fails the test in seconds
// instead of running into the test binary timeout.
func scanCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func shortScanPoll(t *testing.T) {
	t.Helper()
	old := ExtensionScanPollInterval
	ExtensionScanPollInterval = time.Millisecond
	t.Cleanup(func() { ExtensionScanPollInterval = old })
}

func TestExtensionVersionFields(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, 200, scanExtensionJSON("rejected", "Signature found"))
	}))
	defer srv.Close()

	got, err := newTestClient(srv.URL).GetExtension(context.Background(), extUID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Version != "1.2.0" || got.ScanStatus != "rejected" || got.ScanMessage != "Signature found" {
		t.Fatalf("fields not decoded: %+v", got)
	}
	// The API lists previous versions oldest first; the client keeps that order.
	want := []ExtensionVersion{{"1.0.0", "2026-01-01T00:00:00Z"}, {"1.1.0", "2026-02-01T00:00:00Z"}}
	if len(got.PreviousVersions) != 2 || got.PreviousVersions[0] != want[0] || got.PreviousVersions[1] != want[1] {
		t.Fatalf("previous versions = %+v, want %+v", got.PreviousVersions, want)
	}
}

// scanServer answers each GET with the next scripted status; the last repeats.
func scanServer(statuses []string, message string, gets *atomic.Int32) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := int(gets.Add(1)) - 1
		writeJSON(w, 200, scanExtensionJSON(statuses[min(n, len(statuses)-1)], message))
	}))
}

func TestWaitForExtensionScanReady(t *testing.T) {
	shortScanPoll(t)
	var gets atomic.Int32
	srv := scanServer([]string{"", "scanning", "scanning", "ready"}, "", &gets)
	defer srv.Close()

	ext, err := newTestClient(srv.URL).WaitForExtensionScan(scanCtx(t), extUID)
	if err != nil || ext == nil || ext.ScanStatus != "ready" {
		t.Fatalf("WaitForExtensionScan: %+v, %v", ext, err)
	}
	if gets.Load() != 4 {
		t.Fatalf("GETs = %d, want 4 (a null status keeps polling)", gets.Load())
	}
}

func TestWaitForExtensionScanEndsWithMessage(t *testing.T) {
	for _, status := range []string{"rejected", "failed"} {
		t.Run(status, func(t *testing.T) {
			shortScanPoll(t)
			var gets atomic.Int32
			srv := scanServer([]string{"scanning", status}, "Signature Eicar found", &gets)
			defer srv.Close()

			ext, err := newTestClient(srv.URL).WaitForExtensionScan(scanCtx(t), extUID)
			if err == nil || !strings.Contains(err.Error(), "Signature Eicar found") || !strings.Contains(err.Error(), status) {
				t.Fatalf("error = %v, want the status and the scan message", err)
			}
			if ext == nil || ext.ScanStatus != status {
				t.Fatalf("the extension must come back with the error: %+v", ext)
			}
		})
	}
}

func TestWaitForExtensionScanTimeoutNamesLastStatus(t *testing.T) {
	shortScanPoll(t)
	// The server cancels the context after the third answer, so the outcome
	// does not depend on how fast the runner is.
	ctx, cancel := context.WithCancel(scanCtx(t))
	defer cancel()
	var gets atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, 200, scanExtensionJSON("scanning", ""))
		if gets.Add(1) == 3 {
			cancel()
		}
	}))
	defer srv.Close()

	_, err := newTestClient(srv.URL).WaitForExtensionScan(ctx, extUID)
	if err == nil || !strings.Contains(err.Error(), "last status: scanning") {
		t.Fatalf("error = %v, want it to name the last status", err)
	}
	if gets.Load() < 3 {
		t.Fatalf("expected repeated polls, got %d", gets.Load())
	}
}

func TestWaitForExtensionScanReadError(t *testing.T) {
	shortScanPoll(t)
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	if _, err := newTestClient(srv.URL).WaitForExtensionScan(scanCtx(t), extUID); !IsNotFound(err) {
		t.Fatalf("want a not found error, got %v", err)
	}
}
