package skycloak

import (
	"context"
	"errors"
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
		from      string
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
			from:     "1.0.0",
			wantGets: 3, wantVer: "1.1.0",
		},
		{
			name:     "active on a version that is neither the previous nor the wanted one ends the wait at once",
			script:   []string{installJSON("active", "1.0.0", "1.1.0", true), installJSON("active", "1.2.0", "1.2.0", false)},
			want:     "1.1.0",
			from:     "1.0.0",
			wantGets: 2, wantVer: "1.2.0", wantError: `active on version "1.2.0", not the requested "1.1.0" or the previous "1.0.0"`,
		},
		{
			name:     "active again on the previous version after installing ends the wait at once",
			script:   []string{installJSON("active", "1.0.0", "1.1.0", true), installJSON("installing", "1.0.0", "1.1.0", false), installJSON("active", "1.0.0", "1.1.0", true)},
			want:     "1.1.0",
			from:     "1.0.0",
			wantGets: 3, wantVer: "1.0.0", wantError: `active again on the previous version "1.0.0"`,
		},
		{
			name:     "without a previous version any other active version keeps polling",
			script:   []string{installJSON("active", "1.2.0", "1.2.0", false), installJSON("active", "1.1.0", "1.1.0", false)},
			want:     "1.1.0",
			wantGets: 2, wantVer: "1.1.0",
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
			ext, err := newTestClient(srv.URL).WaitForClusterExtension(ctx, cuid, extUID, tc.want, tc.from)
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
			writeJSON(w, http.StatusForbidden, `{"title":"denied"}`)
		}))
		defer srv.Close()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		err := newTestClient(srv.URL).WaitForClusterExtensionGone(ctx, cuid, extUID)
		if err == nil || IsNotFound(err) || !strings.Contains(err.Error(), "403") || !strings.Contains(err.Error(), "denied") {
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

// flakyInstalls serves the installs list with one step per request, the last
// step repeating. A step either answers or drops the connection.
func flakyInstalls(t *testing.T, steps []func(w http.ResponseWriter), reads *atomic.Int32) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/clusters/"+cuid+"/extensions" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		n := min(int(reads.Add(1))-1, len(steps)-1)
		steps[n](w)
	}))
}

func dropConnection(w http.ResponseWriter) {
	conn, _, err := w.(http.Hijacker).Hijack()
	if err == nil {
		_ = conn.Close()
	}
}

func answer(status int, body string) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) { writeJSON(w, status, body) }
}

func TestWaitForClusterExtensionSurvivesTransientReadErrors(t *testing.T) {
	shortExtensionPolling(t)
	active := installJSON("active", "1.0.0", "1.0.0", false)
	for _, tc := range []struct {
		name  string
		steps []func(http.ResponseWriter)
	}{
		{"a dropped connection", []func(http.ResponseWriter){answer(200, "["+installJSON("installing", "1.0.0", "1.0.0", false)+"]"), dropConnection, answer(200, "["+active+"]")}},
		{"a 500", []func(http.ResponseWriter){answer(500, `{"title":"boom"}`), answer(500, `{"title":"boom"}`), answer(200, "["+active+"]")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var reads atomic.Int32
			srv := flakyInstalls(t, tc.steps, &reads)
			defer srv.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			ext, err := newTestClient(srv.URL).WaitForClusterExtension(ctx, cuid, extUID, "", "")
			if err != nil || ext == nil || ext.Status != ClusterExtensionActive {
				t.Fatalf("ext=%+v err=%v, want the wait to ride out the failed reads", ext, err)
			}
			if int(reads.Load()) < len(tc.steps) {
				t.Fatalf("only %d reads, the failing ones were not retried", reads.Load())
			}
		})
	}

	t.Run("the removal wait rides out them too", func(t *testing.T) {
		var reads atomic.Int32
		srv := flakyInstalls(t, []func(http.ResponseWriter){dropConnection, answer(500, `{"title":"boom"}`), answer(200, "[]")}, &reads)
		defer srv.Close()
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		if err := newTestClient(srv.URL).WaitForClusterExtensionGone(ctx, cuid, extUID); err != nil {
			t.Fatalf("error = %v", err)
		}
	})

	t.Run("a read that keeps failing ends at the timeout and names the last error", func(t *testing.T) {
		var reads atomic.Int32
		srv := flakyInstalls(t, []func(http.ResponseWriter){answer(200, "["+installJSON("installing", "1.0.0", "1.0.0", false)+"]"), answer(500, `{"title":"boom"}`)}, &reads)
		defer srv.Close()
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		defer cancel()
		ext, err := newTestClient(srv.URL).WaitForClusterExtension(ctx, cuid, extUID, "", "")
		if err == nil || !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), `last status "installing"`) || !strings.Contains(err.Error(), "boom") {
			t.Fatalf("error = %v, want the timeout with the last status and the last read error", err)
		}
		if ext == nil || ext.Status != ClusterExtensionInstalling {
			t.Fatalf("ext = %+v, want the last install read", ext)
		}
	})

	t.Run("a read that never worked still names its error at the timeout", func(t *testing.T) {
		var reads atomic.Int32
		srv := flakyInstalls(t, []func(http.ResponseWriter){answer(500, `{"title":"boom"}`)}, &reads)
		defer srv.Close()
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		defer cancel()
		ext, err := newTestClient(srv.URL).WaitForClusterExtension(ctx, cuid, extUID, "", "")
		if ext != nil || err == nil || !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "boom") {
			t.Fatalf("ext=%+v error=%v", ext, err)
		}
	})

	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusBadRequest} {
		t.Run(fmt.Sprintf("a %d is not transient", status), func(t *testing.T) {
			var reads atomic.Int32
			srv := flakyInstalls(t, []func(http.ResponseWriter){answer(status, `{"title":"denied"}`)}, &reads)
			defer srv.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			_, err := newTestClient(srv.URL).WaitForClusterExtension(ctx, cuid, extUID, "", "")
			if apiErr, ok := AsAPIError(err); !ok || apiErr.StatusCode != status {
				t.Fatalf("error = %v, want the %d at once", err, status)
			}
			if reads.Load() != 1 {
				t.Fatalf("a %d was retried: %d reads", status, reads.Load())
			}
		})
	}
}

func TestWaitForClusterAvailable(t *testing.T) {
	shortExtensionPolling(t)
	cluster := func(status string) func(http.ResponseWriter) {
		return answer(200, `{"status":"`+status+`"}`)
	}
	for _, tc := range []struct {
		name      string
		steps     []func(http.ResponseWriter)
		wantReads int32
		wantError string
	}{
		{"updating then available", []func(http.ResponseWriter){cluster("updating"), cluster("provisioning"), cluster("available")}, 3, ""},
		{"failed reads are polled again", []func(http.ResponseWriter){answer(500, `{"title":"boom"}`), dropConnection, cluster("available")}, -1, ""},
		{"a failed cluster", []func(http.ResponseWriter){cluster("updating"), cluster("failed")}, 2, "is failed"},
		{"degraded for a moment then available", []func(http.ResponseWriter){cluster("degraded"), cluster("available")}, 2, ""},
		{"a stopped cluster", []func(http.ResponseWriter){cluster("stopped")}, 1, "is stopped"},
		{"a cluster being deleted", []func(http.ResponseWriter){cluster("deleting")}, 1, "is deleting"},
		{"an error that will not pass", []func(http.ResponseWriter){answer(403, `{"title":"denied"}`)}, 1, "denied"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var reads atomic.Int32
			srv := clusterReads(t, tc.steps, &reads)
			defer srv.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			err := newTestClient(srv.URL).WaitForClusterAvailable(ctx, cuid)
			if tc.wantError == "" && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tc.wantError != "" && (err == nil || !strings.Contains(err.Error(), tc.wantError)) {
				t.Fatalf("error = %v, want %q", err, tc.wantError)
			}
			if tc.wantReads >= 0 && reads.Load() != tc.wantReads {
				t.Fatalf("GET count = %d, want %d", reads.Load(), tc.wantReads)
			}
		})
	}

	for _, status := range []string{"updating", "degraded"} {
		t.Run("a cluster still "+status+" at the deadline", func(t *testing.T) {
			var reads atomic.Int32
			srv := clusterReads(t, []func(http.ResponseWriter){cluster(status)}, &reads)
			defer srv.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
			defer cancel()
			err := newTestClient(srv.URL).WaitForClusterAvailable(ctx, cuid)
			if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), `with last status "`+status+`"`) {
				t.Fatalf("error = %v, want the timeout with the last status", err)
			}
		})
	}
}

// clusterReads serves the cluster with one step per request, the last step
// repeating.
func clusterReads(t *testing.T, steps []func(w http.ResponseWriter), reads *atomic.Int32) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/clusters/"+cuid {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		n := min(int(reads.Add(1))-1, len(steps)-1)
		steps[n](w)
	}))
}
