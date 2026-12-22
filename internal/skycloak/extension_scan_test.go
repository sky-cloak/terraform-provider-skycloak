package skycloak

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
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

// scanWritten is what the API returned for the upload a wait follows: the JAR
// scanExtensionJSON describes.
func scanWritten() *ExtensionInfo {
	return &ExtensionInfo{
		ID: extUID, Version: "1.2.0", FileSizeBytes: 10, OriginalJarName: "a.jar", ScanStatus: "scanning",
		PreviousVersions: []ExtensionVersion{{"1.0.0", "2026-01-01T00:00:00Z"}, {"1.1.0", "2026-02-01T00:00:00Z"}},
	}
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

	ext, err := newTestClient(srv.URL).WaitForExtensionScan(scanCtx(t), scanWritten())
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

			ext, err := newTestClient(srv.URL).WaitForExtensionScan(scanCtx(t), scanWritten())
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

	_, err := newTestClient(srv.URL).WaitForExtensionScan(ctx, scanWritten())
	if err == nil || !strings.Contains(err.Error(), "last status: scanning") {
		t.Fatalf("error = %v, want it to name the last status", err)
	}
	if gets.Load() < 3 {
		t.Fatalf("expected repeated polls, got %d", gets.Load())
	}
}

func TestWaitForExtensionScanReadError(t *testing.T) {
	shortScanPoll(t)
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var gets atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				gets.Add(1)
				w.WriteHeader(status)
			}))
			defer srv.Close()
			_, err := newTestClient(srv.URL).WaitForExtensionScan(scanCtx(t), scanWritten())
			if e, ok := AsAPIError(err); !ok || e.StatusCode != status {
				t.Fatalf("want the %d at once, got %v", status, err)
			}
			if gets.Load() != 1 {
				t.Fatalf("GETs = %d, want 1: a %d does not fix itself", gets.Load(), status)
			}
		})
	}
}

// TestWaitForExtensionScanRetriesTransientReads fails reads with a 500 and a
// dropped connection between scanning reads; the wait must ride them out.
func TestWaitForExtensionScanRetriesTransientReads(t *testing.T) {
	shortScanPoll(t)
	var gets atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		switch gets.Add(1) {
		case 1:
			writeJSON(w, 200, scanExtensionJSON("scanning", ""))
		case 2:
			w.WriteHeader(http.StatusInternalServerError)
		case 3, 4:
			// Two in a row: the transport may replay a GET once on its own
			// after a reused connection drops, so the second reaches the wait.
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_ = conn.Close()
			}
		default:
			writeJSON(w, 200, scanExtensionJSON("ready", ""))
		}
	}))
	defer srv.Close()

	ext, err := newTestClient(srv.URL).WaitForExtensionScan(scanCtx(t), scanWritten())
	if err != nil || ext == nil || ext.ScanStatus != "ready" {
		t.Fatalf("WaitForExtensionScan: %+v, %v", ext, err)
	}
	if gets.Load() != 5 {
		t.Fatalf("GETs = %d, want 5", gets.Load())
	}
}

// TestWaitForExtensionScanAcceptsWriteResponseWithoutJarDetails covers a write
// response without size and file name: reads that carry them must not count
// as another publish.
func TestWaitForExtensionScanAcceptsWriteResponseWithoutJarDetails(t *testing.T) {
	shortScanPoll(t)
	var gets atomic.Int32
	srv := scanServer([]string{"scanning", "ready"}, "", &gets)
	defer srv.Close()

	written := scanWritten()
	written.FileSizeBytes, written.OriginalJarName = 0, ""
	if ext, err := newTestClient(srv.URL).WaitForExtensionScan(scanCtx(t), written); err != nil || ext.ScanStatus != "ready" {
		t.Fatalf("WaitForExtensionScan: %+v, %v", ext, err)
	}
}

// TestWaitForExtensionScanTimeoutNamesLastReadError keeps failing reads until
// the wait's context ends; the error must say the wait ended and why the reads
// failed, and return the last extension read.
func TestWaitForExtensionScanTimeoutNamesLastReadError(t *testing.T) {
	shortScanPoll(t)
	ctx, cancel := context.WithCancel(scanCtx(t))
	defer cancel()
	var gets atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := gets.Add(1)
		if n == 1 {
			writeJSON(w, 200, scanExtensionJSON("scanning", ""))
			return
		}
		if n == 3 {
			cancel()
		}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	ext, err := newTestClient(srv.URL).WaitForExtensionScan(ctx, scanWritten())
	if err == nil || !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "last status: scanning") || !strings.Contains(err.Error(), "last read failed") || !strings.Contains(err.Error(), "500") {
		t.Fatalf("error = %v, want the end of the wait, the last status and the last failed read", err)
	}
	if ext == nil || ext.ScanStatus != "scanning" {
		t.Fatalf("the last extension read must come back with the error: %+v", ext)
	}
}

func TestIsTransientScanReadError(t *testing.T) {
	for status, want := range map[int]bool{
		http.StatusTooManyRequests: true, http.StatusInternalServerError: true, http.StatusBadGateway: true, http.StatusServiceUnavailable: true,
		http.StatusBadRequest: false, http.StatusUnauthorized: false, http.StatusForbidden: false, http.StatusNotFound: false, http.StatusConflict: false,
	} {
		if got := isTransientScanReadError(&APIError{StatusCode: status}); got != want {
			t.Errorf("status %d: transient = %v, want %v", status, got, want)
		}
	}
	if !isTransientScanReadError(&url.Error{Op: "Get", URL: "https://example.invalid", Err: io.EOF}) {
		t.Error("a failed connection must be transient")
	}
	if isTransientScanReadError(errors.New("decode failed")) {
		t.Error("an unrelated error must not be transient")
	}
}

// TestWaitForExtensionScanSupersededByAnotherPublish publishes another JAR
// while the wait runs. Its "ready" belongs to the other JAR, so the wait must
// fail instead of reporting the written JAR as scanned.
func TestWaitForExtensionScanSupersededByAnotherPublish(t *testing.T) {
	for name, other := range map[string]string{
		"another version":                strings.Replace(scanExtensionJSON("ready", ""), `"version":"1.2.0"`, `"version":"1.3.0"`, 1),
		"the same version, another size": strings.Replace(scanExtensionJSON("ready", ""), `"file_size_bytes":10`, `"file_size_bytes":11`, 1),
		"the same version, another name": strings.Replace(scanExtensionJSON("ready", ""), `"original_jar_name":"a.jar"`, `"original_jar_name":"b.jar"`, 1),
		// The same version, size and name published again: the earlier 1.2.0
		// is archived, so the history grows by one.
		"the same JAR published again": strings.Replace(scanExtensionJSON("ready", ""),
			`{"version":"1.1.0","created_at":"2026-02-01T00:00:00Z"}]`,
			`{"version":"1.1.0","created_at":"2026-02-01T00:00:00Z"},{"version":"1.2.0","created_at":"2026-03-02T00:00:00Z"}]`, 1),
		// As above, with a history capped at its length: the oldest entry
		// drops out and the newest one changes.
		"the same JAR published again, history capped": strings.Replace(scanExtensionJSON("ready", ""),
			`[{"version":"1.0.0","created_at":"2026-01-01T00:00:00Z"},{"version":"1.1.0","created_at":"2026-02-01T00:00:00Z"}]`,
			`[{"version":"1.1.0","created_at":"2026-02-01T00:00:00Z"},{"version":"1.2.0","created_at":"2026-03-02T00:00:00Z"}]`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			shortScanPoll(t)
			var gets atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if gets.Add(1) == 1 {
					writeJSON(w, 200, scanExtensionJSON("scanning", ""))
					return
				}
				writeJSON(w, 200, other)
			}))
			defer srv.Close()

			ext, err := newTestClient(srv.URL).WaitForExtensionScan(scanCtx(t), scanWritten())
			if !errors.Is(err, ErrExtensionSuperseded) {
				t.Fatalf("error = %v, want ErrExtensionSuperseded", err)
			}
			if ext == nil || ext.ScanStatus != "ready" {
				t.Fatalf("the extension read must come back with the error: %+v", ext)
			}
			if gets.Load() != 2 {
				t.Fatalf("GETs = %d, want 2", gets.Load())
			}
		})
	}
}
