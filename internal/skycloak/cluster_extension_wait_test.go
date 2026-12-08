package skycloak

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// installJSON is a ClusterExtension with every field the API spec requires.
func installJSON(status, installed, available string, upgrade bool) string {
	availableJSON := "null"
	if available != "" {
		availableJSON = fmt.Sprintf("%q", available)
	}
	return fmt.Sprintf(`{"extension_id":%q,"extension_name":"Magic Link","extension_source":"custom",`+
		`"status":%q,"installed_version":%q,"available_version":%s,"upgrade_available":%t,"parameters":{},`+
		`"installed_at":"2026-01-01T00:00:00Z","last_status_change_at":null}`, extUID, status, installed, availableJSON, upgrade)
}

func shortExtensionPolling(t *testing.T) {
	t.Helper()
	old := ClusterExtensionPollInterval
	ClusterExtensionPollInterval = time.Millisecond
	t.Cleanup(func() { ClusterExtensionPollInterval = old })
}

// scriptedInstalls serves the installs list: one scripted body per request,
// the last one repeating. An empty body is an empty list.
func scriptedInstalls(t *testing.T, script []string, gets *atomic.Int32) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/clusters/"+cuid+"/extensions" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		n := int(gets.Add(1)) - 1
		if n >= len(script) {
			n = len(script) - 1
		}
		if script[n] == "" {
			writeJSON(w, 200, "[]")
			return
		}
		writeJSON(w, 200, "["+script[n]+"]")
	}))
}

func TestWaitForClusterExtension(t *testing.T) {
	shortExtensionPolling(t)
	for _, tc := range []struct {
		name      string
		script    []string
		want      string
		wantGets  int32
		wantVer   string
		wantError string
		notFound  bool
	}{
		{
			name:     "installing then active",
			script:   []string{installJSON("installing", "1.0.0", "1.0.0", false), installJSON("installing", "1.0.0", "1.0.0", false), installJSON("active", "1.0.0", "1.0.0", false)},
			wantGets: 3, wantVer: "1.0.0",
		},
		{
			name:     "active returns at once without a wanted version",
			script:   []string{installJSON("active", "1.0.0", "1.1.0", true)},
			wantGets: 1, wantVer: "1.0.0",
		},
		{
			name:     "active on another version keeps polling until the wanted one",
			script:   []string{installJSON("active", "1.0.0", "1.1.0", true), installJSON("installing", "1.0.0", "1.1.0", false), installJSON("active", "1.1.0", "1.1.0", false)},
			want:     "1.1.0",
			wantGets: 3, wantVer: "1.1.0",
		},
		{
			name:     "failed returns the install and an error",
			script:   []string{installJSON("installing", "1.0.0", "1.0.0", false), installJSON("failed", "1.0.0", "1.0.0", false)},
			wantGets: 2, wantVer: "1.0.0", wantError: "failed",
		},
		{
			name:     "an install that is being removed cannot become active",
			script:   []string{installJSON("installing", "1.0.0", "1.0.0", false), installJSON("removing", "1.0.0", "1.0.0", false)},
			wantGets: 2, wantVer: "1.0.0", wantError: "being removed",
		},
		{
			name:     "not found is an error",
			script:   []string{""},
			wantGets: 1, wantError: "404", notFound: true,
		},
		{
			name:     "a stuck install times out naming the last status and version",
			script:   []string{installJSON("installing", "1.0.0", "1.0.0", false)},
			wantVer:  "1.0.0",
			wantGets: -1, wantError: `last status "installing" and installed version "1.0.0"`,
		},
		{
			name:     "an active install that never reaches the wanted version times out",
			script:   []string{installJSON("active", "1.0.0", "1.0.0", false)},
			want:     "2.0.0",
			wantVer:  "1.0.0",
			wantGets: -1, wantError: `last status "active" and installed version "1.0.0"`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var gets atomic.Int32
			srv := scriptedInstalls(t, tc.script, &gets)
			defer srv.Close()

			// Exact request counts need room: only the cases that must time out
			// run under a short deadline.
			deadline := 5 * time.Second
			if tc.wantGets < 0 {
				deadline = 300 * time.Millisecond
			}
			ctx, cancel := context.WithTimeout(t.Context(), deadline)
			defer cancel()
			ext, err := newTestClient(srv.URL).WaitForClusterExtension(ctx, cuid, extUID, tc.want)
			if tc.wantError == "" && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tc.wantError != "" && (err == nil || !strings.Contains(err.Error(), tc.wantError)) {
				t.Fatalf("error = %v, want %q", err, tc.wantError)
			}
			if tc.notFound != IsNotFound(err) {
				t.Fatalf("IsNotFound = %v, want %v (%v)", IsNotFound(err), tc.notFound, err)
			}
			if tc.wantGets >= 0 && gets.Load() != tc.wantGets {
				t.Fatalf("GET count = %d, want %d", gets.Load(), tc.wantGets)
			}
			if tc.wantVer == "" {
				if ext != nil {
					t.Fatalf("install = %+v, want none", ext)
				}
			} else if ext == nil || ext.InstalledVersion != tc.wantVer {
				t.Fatalf("install = %+v, want installed version %q", ext, tc.wantVer)
			}
		})
	}
}

func TestWaitForClusterExtensionGone(t *testing.T) {
	shortExtensionPolling(t)
	t.Run("removing then gone", func(t *testing.T) {
		var gets atomic.Int32
		srv := scriptedInstalls(t, []string{installJSON("removing", "1.0.0", "1.0.0", false), installJSON("removing", "1.0.0", "1.0.0", false), ""}, &gets)
		defer srv.Close()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		if err := newTestClient(srv.URL).WaitForClusterExtensionGone(ctx, cuid, extUID); err != nil {
			t.Fatal(err)
		}
		if gets.Load() != 3 {
			t.Fatalf("GET count = %d, want 3", gets.Load())
		}
	})
	t.Run("a removal that fails ends the wait at once", func(t *testing.T) {
		var gets atomic.Int32
		srv := scriptedInstalls(t, []string{installJSON("removing", "1.0.0", "1.0.0", false), installJSON("failed", "1.0.0", "1.0.0", false)}, &gets)
		defer srv.Close()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		err := newTestClient(srv.URL).WaitForClusterExtensionGone(ctx, cuid, extUID)
		if err == nil || !strings.Contains(err.Error(), "failed while it was being removed") || gets.Load() != 2 {
			t.Fatalf("error = %v after %d GETs", err, gets.Load())
		}
	})
	t.Run("still removing at the deadline", func(t *testing.T) {
		var gets atomic.Int32
		srv := scriptedInstalls(t, []string{installJSON("removing", "1.0.0", "1.0.0", false)}, &gets)
		defer srv.Close()
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		defer cancel()
		err := newTestClient(srv.URL).WaitForClusterExtensionGone(ctx, cuid, extUID)
		if err == nil || !strings.Contains(err.Error(), `last status "removing"`) {
			t.Fatalf("error = %v, want the last status", err)
		}
	})
	t.Run("another API error is not a removal", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, http.StatusInternalServerError, `{"title":"boom"}`)
		}))
		defer srv.Close()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		err := newTestClient(srv.URL).WaitForClusterExtensionGone(ctx, cuid, extUID)
		if err == nil || IsNotFound(err) || !strings.Contains(err.Error(), "500") || !strings.Contains(err.Error(), "boom") {
			t.Fatalf("error = %v, want the API error", err)
		}
	})
}

func TestUpgradeClusterExtensionConflict(t *testing.T) {
	var posts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		posts.Add(1)
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"title":"Conflict","detail":"already at the latest version"}`))
	}))
	defer srv.Close()

	_, err := newTestClient(srv.URL).UpgradeClusterExtension(t.Context(), cuid, extUID)
	if !IsConflict(err) {
		t.Fatalf("IsConflict(%v) = false", err)
	}
	if IsNotFound(err) {
		t.Fatal("a 409 must not read as not found")
	}
	if posts.Load() != 1 {
		t.Fatalf("a 409 without Retry-After was retried: %d requests", posts.Load())
	}
}
