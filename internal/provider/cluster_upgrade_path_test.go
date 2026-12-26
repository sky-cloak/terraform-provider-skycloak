package provider

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	frameworkresource "github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"

	"github.com/sky-cloak/terraform-provider-skycloak/internal/skycloak"
)

const (
	testClusterID = "11111111-1111-1111-1111-111111111111"
	testPathID    = "22222222-2222-2222-2222-222222222222"
)

func clusterJSON(version string) string {
	return fmt.Sprintf(`{"id":%q,"name":"main","type":"keycloak","size":"small","version":%q,"location":"eu","site":"eu-central",`+
		`"status":"available","url":"https://example.invalid","auto_upgrade_enabled":false,`+
		`"created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z"}`, testClusterID, version)
}

func pathJSON(status, reached, reason string) string {
	extra := ""
	if reason != "" {
		extra = fmt.Sprintf(`,"failure_reason":%q`, reason)
	}
	return fmt.Sprintf(`{"id":%q,"cluster_id":%q,"from_version":"26.1.0","target_version":"26.3.0","timing":"now","force":false,`+
		`"status":%q,"reached_version":%q,"steps":[],"created_at":"2026-01-01T00:00:00Z"%s}`, testPathID, testClusterID, status, reached, extra)
}

// upgradeServer fakes the cluster and upgrade path endpoints. reads holds the
// bodies returned by successive reads of the path; the last one repeats.
type upgradeServer struct {
	*httptest.Server
	started    atomic.Int32
	startBody  atomic.Value
	cluster    atomic.Value
	patched    atomic.Int32
	startReply func(w http.ResponseWriter)
	listBody   string
}

func newUpgradeServer(t *testing.T, clusterVersion string, reads []string) *upgradeServer {
	t.Helper()
	u := &upgradeServer{}
	u.cluster.Store(clusterVersion)
	var read atomic.Int32
	u.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/clusters/"+testClusterID+"/upgrade-paths":
			u.started.Add(1)
			var b [512]byte
			n, _ := r.Body.Read(b[:])
			u.startBody.Store(string(b[:n]))
			if u.startReply != nil {
				u.startReply(w)
				return
			}
			w.WriteHeader(202)
			_, _ = w.Write([]byte(pathJSON("running", "26.1.0", "")))
		case r.Method == http.MethodGet && r.URL.Path == "/clusters/"+testClusterID+"/upgrade-paths" && u.listBody != "":
			_, _ = w.Write([]byte(u.listBody))
		case r.Method == http.MethodGet && r.URL.Path == "/clusters/"+testClusterID+"/upgrade-paths/"+testPathID:
			i := int(read.Add(1)) - 1
			if i >= len(reads) {
				i = len(reads) - 1
			}
			_, _ = w.Write([]byte(reads[i]))
		case r.URL.Path == "/clusters/"+testClusterID:
			if r.Method == http.MethodPatch {
				u.patched.Add(1)
			}
			_, _ = w.Write([]byte(clusterJSON(u.cluster.Load().(string))))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(u.Close)
	return u
}

func baseClusterModel(version string) clusterModel {
	return clusterModel{
		ID: types.StringValue(testClusterID), Name: types.StringValue("main"), Type: types.StringValue("keycloak"),
		Size: types.StringValue("small"), Version: types.StringValue(version), RunningVersion: types.StringValue(version),
		Location: types.StringValue("eu"), Site: types.StringValue("eu-central"), Status: types.StringValue("available"),
		URL: types.StringValue("https://example.invalid"), AutoUpgradeEnabled: types.BoolValue(false),
		TargetVersion: types.StringNull(), UpgradeTiming: types.StringNull(), UpgradeForce: types.BoolNull(), UpgradeTimeout: types.StringNull(),
	}
}

// runUpdate applies plan over state against the fake API and returns the model
// the resource would save.
func runUpdate(t *testing.T, srv *upgradeServer, state, plan clusterModel) (clusterModel, diag.Diagnostics) {
	t.Helper()
	upgradePollInterval = time.Millisecond
	r := &clusterResource{client: skycloak.New(srv.URL, "sk_sc_test_aaa_bbb", "2026-03-01")}
	var diags diag.Diagnostics
	updated := r.applyClusterUpdate(context.Background(), plan, state, &diags)
	if diags.HasError() {
		return clusterModel{}, diags
	}
	applyClusterToModel(updated, &plan)
	return plan, diags
}

func targetPlan(from, target, timing string) clusterModel {
	m := baseClusterModel(from)
	m.Version = types.StringUnknown()
	m.RunningVersion = types.StringUnknown()
	m.TargetVersion = types.StringValue(target)
	if timing != "" {
		m.UpgradeTiming = types.StringValue(timing)
	}
	return m
}

func errorText(diags diag.Diagnostics) string {
	var parts []string
	for _, d := range diags.Errors() {
		parts = append(parts, d.Summary()+": "+d.Detail())
	}
	return strings.Join(parts, "\n")
}

func TestUpdateWaitsForTargetWithTimingNow(t *testing.T) {
	srv := newUpgradeServer(t, "26.1.0", []string{pathJSON("running", "26.1.0", ""), pathJSON("running", "26.2.0", ""), pathJSON("completed", "26.3.0", "")})
	// The cluster read after the path completes shows the target.
	srv.cluster.Store("26.3.0")
	got, diags := runUpdate(t, srv, baseClusterModel("26.1.0"), targetPlan("26.1.0", "26.3.0", "now"))
	if diags.HasError() {
		t.Fatal(errorText(diags))
	}
	if srv.started.Load() != 1 {
		t.Fatalf("path started %d times", srv.started.Load())
	}
	if got.Version.ValueString() != "26.3.0" || got.RunningVersion.ValueString() != "26.3.0" || got.TargetVersion.ValueString() != "26.3.0" {
		t.Fatalf("unexpected state: version %s running %s target %s", got.Version, got.RunningVersion, got.TargetVersion)
	}
	if srv.patched.Load() != 0 {
		t.Fatal("a target version change must not patch the cluster version")
	}
}

func TestUpdateDefaultsToTimingNow(t *testing.T) {
	srv := newUpgradeServer(t, "26.3.0", []string{pathJSON("completed", "26.3.0", "")})
	_, diags := runUpdate(t, srv, baseClusterModel("26.1.0"), targetPlan("26.1.0", "26.3.0", ""))
	if diags.HasError() {
		t.Fatal(errorText(diags))
	}
	if body, _ := srv.startBody.Load().(string); !strings.Contains(body, `"timing":"now"`) {
		t.Fatalf("start body %q", body)
	}
}

func TestUpdateReturnsOnAcceptanceWithMaintenanceWindow(t *testing.T) {
	srv := newUpgradeServer(t, "26.1.0", []string{pathJSON("running", "26.1.0", "")})
	srv.startReply = func(w http.ResponseWriter) {
		w.WriteHeader(202)
		_, _ = w.Write([]byte(pathJSON("pending", "26.1.0", "")))
	}
	got, diags := runUpdate(t, srv, baseClusterModel("26.1.0"), targetPlan("26.1.0", "26.3.0", "maintenance_window"))
	if diags.HasError() {
		t.Fatal(errorText(diags))
	}
	if got.TargetVersion.ValueString() != "26.3.0" || got.Version.ValueString() != "26.1.0" || got.RunningVersion.ValueString() != "26.1.0" {
		t.Fatalf("target and running version must differ: target %s running %s", got.TargetVersion, got.RunningVersion)
	}
	if body, _ := srv.startBody.Load().(string); !strings.Contains(body, `"timing":"maintenance_window"`) {
		t.Fatalf("start body %q", body)
	}
}

func TestUpdateFailedPathNamesReachedVersion(t *testing.T) {
	srv := newUpgradeServer(t, "26.2.0", []string{pathJSON("failed", "26.2.0", "step 26.3.0 timed out")})
	_, diags := runUpdate(t, srv, baseClusterModel("26.1.0"), targetPlan("26.1.0", "26.3.0", "now"))
	text := errorText(diags)
	for _, want := range []string{"Upgrade path failed", "reached 26.2.0", "target 26.3.0", "step 26.3.0 timed out"} {
		if !strings.Contains(text, want) {
			t.Errorf("error %q lacks %q", text, want)
		}
	}
}

func TestUpdateCancelledPathNamesReachedVersion(t *testing.T) {
	srv := newUpgradeServer(t, "26.2.0", []string{pathJSON("cancelled", "26.2.0", "")})
	_, diags := runUpdate(t, srv, baseClusterModel("26.1.0"), targetPlan("26.1.0", "26.3.0", "now"))
	text := errorText(diags)
	if !strings.Contains(text, "Upgrade path cancelled") || !strings.Contains(text, "reached 26.2.0") {
		t.Fatalf("unexpected error %q", text)
	}
}

func TestUpdateTimeoutNamesReachedVersion(t *testing.T) {
	srv := newUpgradeServer(t, "26.2.0", []string{pathJSON("running", "26.2.0", "")})
	plan := targetPlan("26.1.0", "26.3.0", "now")
	plan.UpgradeTimeout = types.StringValue("50ms")
	_, diags := runUpdate(t, srv, baseClusterModel("26.1.0"), plan)
	text := errorText(diags)
	if !strings.Contains(text, "did not finish in time") || !strings.Contains(text, "reached 26.2.0") || !strings.Contains(text, "50ms") {
		t.Fatalf("unexpected error %q", text)
	}
}

func TestUpdateRefusedPathListsBlockers(t *testing.T) {
	srv := newUpgradeServer(t, "26.1.0", nil)
	srv.startReply = func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(422)
		_, _ = w.Write([]byte(`{"title":"Unprocessable","status":422,"detail":"1 version blocks the path","blockers":[` +
			`{"version":"26.2.0","kind":"breaking_change","overridable":true,"detail":"Breaking changes"}]}`))
	}
	_, diags := runUpdate(t, srv, baseClusterModel("26.1.0"), targetPlan("26.1.0", "26.3.0", "now"))
	text := errorText(diags)
	for _, want := range []string{"Upgrade path refused", "26.2.0", "breaking_change", "unchanged", "upgrade_force"} {
		if !strings.Contains(text, want) {
			t.Errorf("error %q lacks %q", text, want)
		}
	}
}

func TestUpdateForceIsSent(t *testing.T) {
	srv := newUpgradeServer(t, "26.3.0", []string{pathJSON("completed", "26.3.0", "")})
	plan := targetPlan("26.1.0", "26.3.0", "now")
	plan.UpgradeForce = types.BoolValue(true)
	if _, diags := runUpdate(t, srv, baseClusterModel("26.1.0"), plan); diags.HasError() {
		t.Fatal(errorText(diags))
	}
	if body, _ := srv.startBody.Load().(string); !strings.Contains(body, `"force":true`) {
		t.Fatalf("start body %q", body)
	}
}

func TestUpdateStartsNoPathWhenTargetUnchangedOrReached(t *testing.T) {
	for name, tc := range map[string]struct{ state, plan clusterModel }{
		"target unchanged while the path runs": {
			state: func() clusterModel {
				m := baseClusterModel("26.1.0")
				m.TargetVersion = types.StringValue("26.3.0")
				return m
			}(),
			plan: func() clusterModel {
				m := targetPlan("26.1.0", "26.3.0", "maintenance_window")
				m.Version = types.StringValue("26.1.0")
				return m
			}(),
		},
		"cluster already runs the target": {
			state: baseClusterModel("26.3.0"),
			plan: func() clusterModel {
				m := targetPlan("26.3.0", "26.3.0", "now")
				m.Version = types.StringValue("26.3.0")
				return m
			}(),
		},
	} {
		t.Run(name, func(t *testing.T) {
			srv := newUpgradeServer(t, tc.state.Version.ValueString(), nil)
			if _, diags := runUpdate(t, srv, tc.state, tc.plan); diags.HasError() {
				t.Fatal(errorText(diags))
			}
			if srv.started.Load() != 0 {
				t.Fatal("no path should start")
			}
		})
	}
}

func TestUpdateVersionStillPatches(t *testing.T) {
	srv := newUpgradeServer(t, "26.2.0", nil)
	plan := baseClusterModel("26.2.0")
	if _, diags := runUpdate(t, srv, baseClusterModel("26.1.0"), plan); diags.HasError() {
		t.Fatal(errorText(diags))
	}
	if srv.patched.Load() != 1 || srv.started.Load() != 0 {
		t.Fatalf("patched %d, paths started %d", srv.patched.Load(), srv.started.Load())
	}
}

func TestClusterSchemaValidation(t *testing.T) {
	ctx := context.Background()
	r := &clusterResource{}
	var s frameworkresource.SchemaResponse
	r.Schema(ctx, frameworkresource.SchemaRequest{}, &s)
	if diags := s.Schema.ValidateImplementation(ctx); diags.HasError() {
		t.Fatal(diags)
	}
	for _, name := range []string{"target_version", "running_version", "upgrade_timing", "upgrade_force", "upgrade_timeout"} {
		if _, ok := s.Schema.Attributes[name]; !ok {
			t.Errorf("attribute %s missing", name)
		}
	}
	if !s.Schema.Attributes["running_version"].IsComputed() {
		t.Error("running_version must be computed")
	}
}

func TestDurationValidator(t *testing.T) {
	for in, wantErr := range map[string]bool{"90m": false, "2h": false, "0s": true, "-5m": true, "soon": true, "30": true} {
		resp := &validator.StringResponse{}
		durationValidator{}.ValidateString(context.Background(), validator.StringRequest{Path: path.Root("upgrade_timeout"), ConfigValue: types.StringValue(in)}, resp)
		if resp.Diagnostics.HasError() != wantErr {
			t.Errorf("%q: error = %v, want %v", in, resp.Diagnostics.HasError(), wantErr)
		}
	}
}

func TestClusterModifyPlanTargetVersion(t *testing.T) {
	ctx := context.Background()
	r := &clusterResource{}
	var s frameworkresource.SchemaResponse
	r.Schema(ctx, frameworkresource.SchemaRequest{}, &s)
	raw := func(m clusterModel) tftypes.Value {
		t.Helper()
		st := tfsdk.State{Schema: s.Schema}
		if diags := st.Set(ctx, m); diags.HasError() {
			t.Fatal(diags)
		}
		return st.Raw
	}
	state := baseClusterModel("26.2.0")
	for name, tc := range map[string]struct {
		target    string
		wantError bool
	}{
		"lower target":  {"26.1.0", true},
		"higher target": {"26.4.0", false},
		"same target":   {"26.2.0", false},
	} {
		t.Run(name, func(t *testing.T) {
			plan := baseClusterModel("26.2.0")
			plan.Version = types.StringUnknown()
			plan.TargetVersion = types.StringValue(tc.target)
			req := frameworkresource.ModifyPlanRequest{
				Plan:  tfsdk.Plan{Schema: s.Schema, Raw: raw(plan)},
				State: tfsdk.State{Schema: s.Schema, Raw: raw(state)},
			}
			var resp frameworkresource.ModifyPlanResponse
			r.ModifyPlan(ctx, req, &resp)
			if resp.Diagnostics.HasError() != tc.wantError {
				t.Fatalf("error = %v, want %v", resp.Diagnostics, tc.wantError)
			}
			if tc.wantError && !strings.Contains(resp.Diagnostics.Errors()[0].Detail(), "target_version") {
				t.Fatalf("unexpected detail %q", resp.Diagnostics.Errors()[0].Detail())
			}
		})
	}
}

func TestUpdateFollowsActivePathToSameTarget(t *testing.T) {
	srv := newUpgradeServer(t, "26.1.0", []string{pathJSON("running", "26.2.0", ""), pathJSON("completed", "26.3.0", "")})
	srv.listBody = "[" + pathJSON("running", "26.2.0", "") + "]"
	srv.cluster.Store("26.3.0")
	got, diags := runUpdate(t, srv, baseClusterModel("26.1.0"), targetPlan("26.1.0", "26.3.0", "now"))
	if diags.HasError() {
		t.Fatal(errorText(diags))
	}
	if srv.started.Load() != 0 {
		t.Fatalf("a second path was started %d times", srv.started.Load())
	}
	if got.RunningVersion.ValueString() != "26.3.0" {
		t.Fatalf("unexpected running version %s", got.RunningVersion)
	}
}

func TestReadWarnsOfStoppedPath(t *testing.T) {
	srv := newUpgradeServer(t, "26.2.0", []string{pathJSON("failed", "26.2.0", "step failed")})
	srv.listBody = "[" + pathJSON("failed", "26.2.0", "step failed") + "]"
	r := &clusterResource{client: skycloak.New(srv.URL, "sk_sc_test_aaa_bbb", "2026-03-01")}
	state := baseClusterModel("26.2.0")
	state.TargetVersion = types.StringValue("26.3.0")
	var diags diag.Diagnostics
	r.warnStoppedUpgradePath(context.Background(), state, &diags)
	if diags.WarningsCount() != 1 || diags.HasError() {
		t.Fatalf("expected one warning, got %v", diags)
	}
	state.TargetVersion = types.StringValue("26.2.0")
	diags = diag.Diagnostics{}
	r.warnStoppedUpgradePath(context.Background(), state, &diags)
	if len(diags) != 0 {
		t.Fatalf("no warning expected once the target is reached, got %v", diags)
	}
}
