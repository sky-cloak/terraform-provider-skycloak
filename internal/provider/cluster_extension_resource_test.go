package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	frameworkresource "github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/defaults"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
	"github.com/hashicorp/terraform-plugin-testing/tfversion"

	"github.com/sky-cloak/terraform-provider-skycloak/internal/skycloak"
)

const (
	testExtClusterID       = "11111111-1111-1111-1111-111111111111"
	testClusterExtensionID = "55555555-5555-5555-5555-555555555555"
	clusterExtensionAddr   = "skycloak_cluster_extension.test"
)

// fakeInstall is one extension install on the fake cluster.
type fakeInstall struct {
	status    string
	installed string
	// pending are the statuses the next reads report, one per read. The last
	// one stays once the list is used up.
	pending []string
	// target becomes the installed version when an upgrade reaches `active`.
	target   string
	removing bool
}

// extensionAPI is a fake of the cluster extension endpoints that follows the
// API spec: installs and upgrades answer 202 and finish over later reads, an
// upgrade of an install that is not upgradable answers 409, an uninstall
// answers 202 and the install is listed as `removing` until it is gone, and
// `upgrade_available` is only ever true for an `active` install.
type extensionAPI struct {
	t  *testing.T
	mu sync.Mutex

	latest        string
	installScript []string
	upgradeScript []string
	removeScript  []string

	rec             *fakeInstall
	requests        int
	gets            int
	installs        int
	upgrades        int
	deletes         int
	pendingAtDelete int
	// pinned installs answer 409 to an upgrade, as an install pinned by
	// Skycloak support does.
	pinned bool
	// installedOnCreate overrides the installed version in the install record.
	installedOnCreate *string
	// failGetAfterConflict answers the read that follows a 409 on upgrade with 500.
	failGetAfterConflict bool
	failNextGet          bool
	// upgradeStatus, when set, makes every upgrade call fail with that status.
	upgradeStatus int
	// upgradeLandsOn is the version an upgrade ends on, when it is not the
	// latest one: a newer version was published while it ran.
	upgradeLandsOn string
	// beforeUpgrade runs, under the lock, when an upgrade call arrives: a
	// change another client made between the provider's read and its call.
	beforeUpgrade func()
	// cluster holds the statuses the next cluster reads report, one per read;
	// the last one stays. Empty means `available`.
	cluster []string
	// restartScript becomes cluster when an upgrade is accepted.
	restartScript []string
	clusterReads  int
	// installParams are the parameters the last install request carried.
	installParams map[string]string
	server        *httptest.Server
}

func newExtensionAPI(t *testing.T, latest string) *extensionAPI {
	t.Helper()
	f := &extensionAPI{
		t:             t,
		latest:        latest,
		installScript: []string{"installing", "installing", "active"},
		upgradeScript: []string{"installing", "active"},
		removeScript:  []string{"removing", "removing"},
	}
	f.server = httptest.NewServer(validateAgainstAPISpec(t, http.HandlerFunc(f.handle)))
	t.Cleanup(f.server.Close)
	return f
}

func (f *extensionAPI) publish(version string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.latest = version
}

func (f *extensionAPI) seed(status, installed string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rec = &fakeInstall{status: status, installed: installed}
}

// seedUpgrading is an install in the middle of an upgrade that an earlier
// apply started and gave up waiting for.
func (f *extensionAPI) seedUpgrading(installed, target string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rec = &fakeInstall{status: "installing", installed: installed, pending: slices.Clone(f.upgradeScript), target: target}
}

// advance moves the install to the next scripted status, on every read.
func (f *extensionAPI) advance() {
	r := f.rec
	if r == nil {
		return
	}
	if r.removing {
		if len(r.pending) == 0 {
			f.rec = nil
			return
		}
		r.status, r.pending = r.pending[0], r.pending[1:]
		return
	}
	if len(r.pending) == 0 {
		return
	}
	r.status, r.pending = r.pending[0], r.pending[1:]
	if r.status == "active" && len(r.pending) == 0 && r.target != "" {
		r.installed, r.target = r.target, ""
	}
}

func (f *extensionAPI) clusterStatus() string {
	if len(f.cluster) == 0 {
		return "available"
	}
	return f.cluster[0]
}

func (f *extensionAPI) installJSON() string {
	r := f.rec
	available := "null"
	if f.latest != "" {
		available = fmt.Sprintf("%q", f.latest)
	}
	return fmt.Sprintf(`{"extension_id":%q,"extension_name":"Magic Link","extension_source":"custom","status":%q,`+
		`"installed_version":%q,"available_version":%s,"upgrade_available":%t,"parameters":{},`+
		`"installed_at":"2026-01-01T00:00:00Z","last_status_change_at":null}`,
		testClusterExtensionID, r.status, r.installed, available, r.status == "active" && !f.pinned && r.installed != f.latest)
}

func (f *extensionAPI) handle(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests++
	base := "/clusters/" + testExtClusterID + "/extensions"
	problem := func(code int, title string) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(code)
		_, _ = fmt.Fprintf(w, `{"type":"https://api.skycloak.io/problems/%d","title":%q,"status":%d,"detail":%q}`, code, title, code, title)
	}
	accepted := func() {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Location", base)
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(f.installJSON()))
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/clusters/"+testExtClusterID:
		f.clusterReads++
		status := f.clusterStatus()
		if len(f.cluster) > 1 {
			f.cluster = f.cluster[1:]
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"id":%q,"name":"prod","type":"keycloak","size":"small","version":"26.8.0","location":"eu",`+
			`"status":%q,"management_mode":"full","url":"https://prod.example.com","sso_enabled":false,"http_relative_path":"",`+
			`"created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z","features":[],"features_disabled":[]}`,
			testExtClusterID, status)
	case r.Method == http.MethodGet && r.URL.Path == base:
		f.gets++
		if f.failNextGet {
			f.failNextGet = false
			problem(http.StatusInternalServerError, "boom")
			return
		}
		f.advance()
		w.Header().Set("Content-Type", "application/json")
		if f.rec == nil {
			_, _ = w.Write([]byte("[]"))
			return
		}
		_, _ = w.Write([]byte("[" + f.installJSON() + "]"))
	case r.Method == http.MethodPost && r.URL.Path == base:
		f.installs++
		var body struct {
			ExtensionID string            `json:"extension_id"`
			Parameters  map[string]string `json:"parameters"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.ExtensionID != testClusterExtensionID {
			f.t.Errorf("unexpected install body: %v %+v", err, body)
		}
		f.installParams = body.Parameters
		if f.rec != nil {
			problem(http.StatusConflict, "already installed")
			return
		}
		f.rec = &fakeInstall{status: "installing", installed: f.latest, pending: slices.Clone(f.installScript)}
		if f.installedOnCreate != nil {
			f.rec.installed = *f.installedOnCreate
		}
		accepted()
	case r.Method == http.MethodPost && r.URL.Path == base+"/"+testClusterExtensionID+"/upgrade":
		f.upgrades++
		if f.upgradeStatus != 0 {
			problem(f.upgradeStatus, "upgrade refused")
			return
		}
		if f.beforeUpgrade != nil {
			f.beforeUpgrade()
		}
		if f.rec == nil {
			problem(http.StatusNotFound, "not installed")
			return
		}
		if f.pinned || f.rec.status != "active" || f.rec.installed == f.latest || f.clusterStatus() != "available" {
			f.failNextGet = f.failGetAfterConflict
			problem(http.StatusConflict, "already at the latest version")
			return
		}
		f.rec.status, f.rec.pending, f.rec.target = "installing", slices.Clone(f.upgradeScript), f.latest
		if f.upgradeLandsOn != "" {
			f.rec.target = f.upgradeLandsOn
		}
		f.cluster = slices.Clone(f.restartScript)
		accepted()
	case r.Method == http.MethodDelete && r.URL.Path == base+"/"+testClusterExtensionID:
		f.deletes++
		if f.rec == nil {
			problem(http.StatusNotFound, "not installed")
			return
		}
		f.rec.status, f.rec.removing, f.rec.pending = "removing", true, slices.Clone(f.removeScript)
		f.pendingAtDelete = len(f.rec.pending)
		accepted()
	default:
		f.t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		problem(http.StatusNotFound, "unexpected")
	}
}

// snapshot copies the install under the lock; nil when there is none.
func (f *extensionAPI) snapshot() *fakeInstall {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.rec == nil {
		return nil
	}
	c := *f.rec
	return &c
}

func (f *extensionAPI) counts() (requests, gets, installs, upgrades, deletes int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.requests, f.gets, f.installs, f.upgrades, f.deletes
}

// fastExtensionWaits shortens the poll interval and bounds every wait, so a
// regression fails in seconds.
func fastExtensionWaits(t *testing.T, timeout time.Duration) {
	t.Helper()
	oldInterval, oldTimeout := skycloak.ClusterExtensionPollInterval, clusterExtensionTimeout
	skycloak.ClusterExtensionPollInterval = time.Millisecond
	clusterExtensionTimeout = timeout
	t.Cleanup(func() {
		skycloak.ClusterExtensionPollInterval = oldInterval
		clusterExtensionTimeout = oldTimeout
	})
}

func clusterExtensionConfig(url string, attrs ...string) string {
	return fmt.Sprintf(`
provider "skycloak" {
  endpoint = %q
  api_key  = "unused"
}

resource "skycloak_cluster_extension" "test" {
  cluster_id   = %q
  extension_id = %q
  %s
}
`, url, testExtClusterID, testClusterExtensionID, strings.Join(attrs, "\n  "))
}

func TestClusterExtensionSchema(t *testing.T) {
	ctx := context.Background()
	var resp frameworkresource.SchemaResponse
	(&clusterExtensionResource{}).Schema(ctx, frameworkresource.SchemaRequest{}, &resp)

	waitFor, ok := resp.Schema.Attributes["wait_for"].(schema.StringAttribute)
	if !ok || !waitFor.Optional || !waitFor.Computed || waitFor.Required {
		t.Fatalf("wait_for must be optional and computed: %+v", resp.Schema.Attributes["wait_for"])
	}
	var def defaults.StringResponse
	waitFor.Default.DefaultString(ctx, defaults.StringRequest{}, &def)
	if def.PlanValue.ValueString() != "none" {
		t.Fatalf("wait_for default = %q, want none", def.PlanValue.ValueString())
	}
	for value, valid := range map[string]bool{"none": true, "active": true, "bogus": false, "": false, "ACTIVE": false} {
		var errs []string
		for _, v := range waitFor.Validators {
			vresp := validator.StringResponse{}
			v.ValidateString(ctx, validator.StringRequest{Path: path.Root("wait_for"), ConfigValue: types.StringValue(value)}, &vresp)
			for _, d := range vresp.Diagnostics.Errors() {
				errs = append(errs, d.Detail())
			}
		}
		if valid && len(errs) > 0 {
			t.Errorf("wait_for %q rejected: %v", value, errs)
		}
		if !valid && (len(errs) == 0 || !strings.Contains(errs[0], "value must be one of")) {
			t.Errorf("wait_for %q accepted or rejected with the wrong message: %v", value, errs)
		}
	}

	version, ok := resp.Schema.Attributes["version"].(schema.StringAttribute)
	if !ok || !version.Optional || version.Computed || len(version.PlanModifiers) != 0 {
		t.Fatalf("version must be a plain optional attribute that does not force replacement: %+v", resp.Schema.Attributes["version"])
	}
}

func TestClusterExtensionWaitForRejectsOtherValues(t *testing.T) {
	for _, value := range []string{"bogus", ""} {
		t.Run(fmt.Sprintf("%q", value), func(t *testing.T) {
			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
				Steps: []resource.TestStep{{
					Config:      clusterExtensionConfig("http://127.0.0.1:1", fmt.Sprintf("wait_for = %q", value)),
					PlanOnly:    true,
					ExpectError: regexp.MustCompile(`(?s)value\s+must\s+be\s+one\s+of`),
				}},
			})
		})
	}
}

func TestClusterExtensionResource(t *testing.T) {
	fastExtensionWaits(t, 5*time.Second)
	f := newExtensionAPI(t, "1.0.0")
	active := `wait_for = "active"`
	checkCounts := func(name string, wantGets, wantInstalls, wantUpgrades int) resource.TestCheckFunc {
		return func(*terraform.State) error {
			_, gets, installs, upgrades, _ := f.counts()
			if (wantGets >= 0 && gets != wantGets) || installs != wantInstalls || upgrades != wantUpgrades {
				return fmt.Errorf("%s: GETs/installs/upgrades = %d/%d/%d, want %d/%d/%d", name, gets, installs, upgrades, wantGets, wantInstalls, wantUpgrades)
			}
			return nil
		}
	}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy: func(*terraform.State) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.rec != nil || f.deletes != 1 || f.pendingAtDelete != 2 {
				return fmt.Errorf("destroy with wait_for = active must wait until the install is gone: rec=%+v deletes=%d", f.rec, f.deletes)
			}
			return nil
		},
		Steps: []resource.TestStep{
			{
				// The install is polled through `installing` until `active`.
				Config: clusterExtensionConfig(f.server.URL, active),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(clusterExtensionAddr, "status", "active"),
					resource.TestCheckResourceAttr(clusterExtensionAddr, "installed_version", "1.0.0"),
					resource.TestCheckResourceAttr(clusterExtensionAddr, "available_version", "1.0.0"),
					resource.TestCheckResourceAttr(clusterExtensionAddr, "upgrade_available", "false"),
					resource.TestCheckResourceAttr(clusterExtensionAddr, "wait_for", "active"),
					resource.TestCheckNoResourceAttr(clusterExtensionAddr, "version"),
					checkCounts("create", -1, 1, 0),
				),
			},
			{
				Config:   clusterExtensionConfig(f.server.URL, active),
				PlanOnly: true,
			},
			{
				// A change to wait_for alone is an in-place update that only
				// re-reads: nothing is upgraded, and the attributes that do
				// not change with a version stay known in the plan.
				Config: clusterExtensionConfig(f.server.URL, `wait_for = "none"`),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction(clusterExtensionAddr, plancheck.ResourceActionUpdate),
						plancheck.ExpectUnknownValue(clusterExtensionAddr, tfjsonpath.New("extension_name")),
						plancheck.ExpectKnownValue(clusterExtensionAddr, tfjsonpath.New("source"), knownvalue.StringExact("custom")),
					},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(clusterExtensionAddr, "wait_for", "none"),
					resource.TestCheckResourceAttr(clusterExtensionAddr, "status", "active"),
					checkCounts("wait_for only", -1, 1, 0),
				),
			},
			{
				Config: clusterExtensionConfig(f.server.URL, active),
				Check:  resource.TestCheckResourceAttr(clusterExtensionAddr, "wait_for", "active"),
			},
			{
				Config:   clusterExtensionConfig(f.server.URL, active),
				PlanOnly: true,
			},
			{
				ResourceName:            clusterExtensionAddr,
				ImportState:             true,
				ImportStateId:           testExtClusterID + "/" + testClusterExtensionID,
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"parameters", "version", "wait_for"},
				ImportStateCheck: func(states []*terraform.InstanceState) error {
					if len(states) != 1 || states[0].Attributes["wait_for"] != "none" || states[0].Attributes["status"] != "active" {
						return fmt.Errorf("imported state = %+v", states)
					}
					return nil
				},
			},
			{
				// A newer version is published: version moves the install in place.
				PreConfig: func() { f.publish("1.1.0") },
				Config:    clusterExtensionConfig(f.server.URL, active, `version = "1.1.0"`),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(clusterExtensionAddr, plancheck.ResourceActionUpdate)},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(clusterExtensionAddr, "version", "1.1.0"),
					resource.TestCheckResourceAttr(clusterExtensionAddr, "installed_version", "1.1.0"),
					resource.TestCheckResourceAttr(clusterExtensionAddr, "status", "active"),
					resource.TestCheckResourceAttr(clusterExtensionAddr, "upgrade_available", "false"),
					func(*terraform.State) error {
						_, _, installs, upgrades, deletes := f.counts()
						if installs != 1 || upgrades != 1 || deletes != 0 {
							return fmt.Errorf("an upgrade must not reinstall: installs=%d upgrades=%d deletes=%d", installs, upgrades, deletes)
						}
						return nil
					},
				),
			},
			{
				// Only the latest version can be upgraded to: refused at plan.
				Config:      clusterExtensionConfig(f.server.URL, active, `version = "1.2.0"`),
				PlanOnly:    true,
				ExpectError: regexp.MustCompile(`(?s)installs\s+and\s+upgrades\s+an\s+extension\s+only\s+to\s+its\s+latest\s+available\s+version,\s+1\.1\.0\.\s+Set\s+version\s+to\s+1\.1\.0,\s+or\s+publish\s+version\s+1\.2\.0\s+first`),
			},
			{
				// The refused plan made no upgrade call, and the unchanged
				// configuration plans no change.
				PreConfig: func() {
					if _, _, _, upgrades, _ := f.counts(); upgrades != 1 {
						t.Errorf("the refused version caused %d upgrade calls, want 1 in total", upgrades)
					}
				},
				Config:   clusterExtensionConfig(f.server.URL, active, `version = "1.1.0"`),
				PlanOnly: true,
			},
		},
	})
}

func TestClusterExtensionResourceReplacement(t *testing.T) {
	fastExtensionWaits(t, 5*time.Second)
	f := newExtensionAPI(t, "1.0.0")
	active := `wait_for = "active"`
	params := `parameters = { sender_email = "no-reply@example.com" }`
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{Config: clusterExtensionConfig(f.server.URL, active)},
			{
				// A reinstall also lands on the latest version only.
				PreConfig:   func() { f.publish("1.1.0") },
				Config:      clusterExtensionConfig(f.server.URL, active, params, `version = "1.5.0"`),
				PlanOnly:    true,
				ExpectError: regexp.MustCompile(`(?s)installs\s+and\s+upgrades\s+an\s+extension\s+only\s+to\s+its\s+latest\s+available\s+version,\s+1\.1\.0\.\s+Set\s+version\s+to\s+1\.1\.0,\s+or\s+publish\s+version\s+1\.5\.0\s+first`),
			},
			{
				Config: clusterExtensionConfig(f.server.URL, active, params, `version = "1.1.0"`),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(clusterExtensionAddr, plancheck.ResourceActionDestroyBeforeCreate)},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(clusterExtensionAddr, "installed_version", "1.1.0"),
					resource.TestCheckResourceAttr(clusterExtensionAddr, "version", "1.1.0"),
					func(*terraform.State) error {
						if _, _, installs, upgrades, deletes := f.counts(); installs != 2 || upgrades != 0 || deletes != 1 {
							return fmt.Errorf("a replacement reinstalls: installs=%d upgrades=%d deletes=%d", installs, upgrades, deletes)
						}
						return nil
					},
				),
			},
		},
	})
}

// TestClusterExtensionResourceWriteOnlyParameters sends parameters_wo with the
// install and never stores the values. A changed value alone plans nothing;
// a changed parameters_wo_version reinstalls with the current values.
func TestClusterExtensionResourceWriteOnlyParameters(t *testing.T) {
	fastExtensionWaits(t, 5*time.Second)
	f := newExtensionAPI(t, "1.0.0")
	active := `wait_for = "active"`
	installedWith := func(want string) resource.TestCheckFunc {
		return func(*terraform.State) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			if got := f.installParams["sender_password"]; got != want {
				return fmt.Errorf("the install sent sender_password = %q, want %q", got, want)
			}
			return nil
		}
	}
	notInState := func(secret string) resource.TestCheckFunc {
		return func(s *terraform.State) error {
			for k, v := range s.RootModule().Resources[clusterExtensionAddr].Primary.Attributes {
				if strings.Contains(v, secret) {
					return fmt.Errorf("state attribute %s holds the write-only value", k)
				}
			}
			return nil
		}
	}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		TerraformVersionChecks:   []tfversion.TerraformVersionCheck{tfversion.SkipBelow(tfversion.Version1_11_0)},
		Steps: []resource.TestStep{
			{
				Config: clusterExtensionConfig(f.server.URL, active, `parameters_wo = { sender_password = "first-secret" }`, `parameters_wo_version = 1`),
				Check: resource.ComposeAggregateTestCheckFunc(
					installedWith("first-secret"),
					notInState("first-secret"),
					resource.TestCheckNoResourceAttr(clusterExtensionAddr, "parameters_wo"),
					resource.TestCheckResourceAttr(clusterExtensionAddr, "parameters_wo_version", "1"),
				),
			},
			{
				// Terraform cannot see a write-only change: nothing is planned.
				Config:   clusterExtensionConfig(f.server.URL, active, `parameters_wo = { sender_password = "second-secret" }`, `parameters_wo_version = 1`),
				PlanOnly: true,
			},
			{
				Config: clusterExtensionConfig(f.server.URL, active, `parameters_wo = { sender_password = "second-secret" }`, `parameters_wo_version = 2`),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(clusterExtensionAddr, plancheck.ResourceActionDestroyBeforeCreate)},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					installedWith("second-secret"),
					notInState("second-secret"),
					func(*terraform.State) error {
						if _, _, installs, _, deletes := f.counts(); installs != 2 || deletes != 1 {
							return fmt.Errorf("installs=%d deletes=%d, want one reinstall", installs, deletes)
						}
						return nil
					},
				),
			},
		},
	})
}

func TestClusterExtensionWriteOnlyParametersValidation(t *testing.T) {
	for name, c := range map[string]struct {
		attrs []string
		want  string
	}{
		"both parameter attributes": {[]string{`parameters = { a = "1" }`, `parameters_wo = { a = "1" }`, `parameters_wo_version = 1`}, `(?s)Invalid\s+Attribute\s+Combination`},
		"values without a version":  {[]string{`parameters_wo = { a = "1" }`}, `(?s)parameters_wo_version.*must\s+be\s+specified`},
		"a version without values":  {[]string{`parameters_wo_version = 1`}, `(?s)parameters_wo.*must\s+be\s+specified`},
	} {
		t.Run(name, func(t *testing.T) {
			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
				TerraformVersionChecks:   []tfversion.TerraformVersionCheck{tfversion.SkipBelow(tfversion.Version1_11_0)},
				Steps: []resource.TestStep{{
					Config:      clusterExtensionConfig("http://127.0.0.1:1", c.attrs...),
					PlanOnly:    true,
					ExpectError: regexp.MustCompile(c.want),
				}},
			})
		})
	}
}

// TestClusterExtensionResourceReplacementWaitsForRemoval changes wait_for from
// none to active together with the parameters. Delete runs with the old
// wait_for and returns while the old install is still removing; the new install
// must start only after the removal finishes.
func TestClusterExtensionResourceReplacementWaitsForRemoval(t *testing.T) {
	fastExtensionWaits(t, 5*time.Second)
	f := newExtensionAPI(t, "1.0.0")
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{Config: clusterExtensionConfig(f.server.URL, `parameters = { sender_email = "a@example.com" }`)},
			{
				Config: clusterExtensionConfig(f.server.URL, `wait_for = "active"`, `parameters = { sender_email = "b@example.com" }`),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(clusterExtensionAddr, plancheck.ResourceActionDestroyBeforeCreate)},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(clusterExtensionAddr, "status", "active"),
					func(*terraform.State) error {
						if _, _, installs, _, deletes := f.counts(); installs != 2 || deletes != 1 {
							return fmt.Errorf("installs=%d deletes=%d, want the reinstall after one removal", installs, deletes)
						}
						return nil
					},
				),
			},
		},
	})
}

// Changed parameters reinstall the extension, which lands on the latest
// version only: a pinned version must be refused at plan time, before the
// install it could not get back is uninstalled.
func TestClusterExtensionResourceReplacementChecksUnchangedVersion(t *testing.T) {
	fastExtensionWaits(t, 5*time.Second)
	f := newExtensionAPI(t, "1.0.0")
	active := `wait_for = "active"`
	params := `parameters = { sender_email = "no-reply@example.com" }`
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{Config: clusterExtensionConfig(f.server.URL, active, `version = "1.0.0"`)},
			{
				PreConfig:   func() { f.publish("1.1.0") },
				Config:      clusterExtensionConfig(f.server.URL, active, params, `version = "1.0.0"`),
				PlanOnly:    true,
				ExpectError: regexp.MustCompile(`(?s)installs\s+and\s+upgrades\s+an\s+extension\s+only\s+to\s+its\s+latest\s+available\s+version,\s+1\.1\.0\.\s+Set\s+version\s+to\s+1\.1\.0,\s+or\s+publish\s+version\s+1\.0\.0\s+first`),
			},
			{
				PreConfig: func() {
					if _, _, installs, upgrades, deletes := f.counts(); installs != 1 || upgrades != 0 || deletes != 0 {
						t.Errorf("the refused plan changed the install: installs=%d upgrades=%d deletes=%d", installs, upgrades, deletes)
					}
				},
				Config: clusterExtensionConfig(f.server.URL, active, params, `version = "1.1.0"`),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(clusterExtensionAddr, plancheck.ResourceActionDestroyBeforeCreate)},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(clusterExtensionAddr, "installed_version", "1.1.0"),
					func(*terraform.State) error {
						if _, _, installs, _, deletes := f.counts(); installs != 2 || deletes != 1 {
							return fmt.Errorf("a replacement reinstalls: installs=%d deletes=%d", installs, deletes)
						}
						return nil
					},
				),
			},
		},
	})
}

// A failed upgrade is an error that keeps the previous version in state, so
// the next plan shows the upgrade as pending and the apply after the fix makes
// it. Run through Terraform itself: the state a failed apply saves must pass its
// own checks.
func TestClusterExtensionResourceFailedUpgradeKeepsPreviousVersion(t *testing.T) {
	fastExtensionWaits(t, 5*time.Second)
	f := newExtensionAPI(t, "1.0.0")
	active := `wait_for = "active"`
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{Config: clusterExtensionConfig(f.server.URL, active, `version = "1.0.0"`)},
			{
				PreConfig: func() {
					f.publish("1.1.0")
					f.mu.Lock()
					defer f.mu.Unlock()
					f.upgradeScript = []string{"installing", "failed"}
				},
				Config:      clusterExtensionConfig(f.server.URL, active, `version = "1.1.0"`),
				ExpectError: regexp.MustCompile(`(?s)Extension\s+did\s+not\s+become\s+active.*previous\s+version\s+stays\s+in\s+state`),
			},
			{
				// The upgrade is still pending, and the failed install says so.
				Config:             clusterExtensionConfig(f.server.URL, active, `version = "1.1.0"`),
				PlanOnly:           true,
				ExpectNonEmptyPlan: true,
			},
			{
				// Support fixes the install; the same configuration upgrades it.
				PreConfig: func() {
					f.mu.Lock()
					defer f.mu.Unlock()
					f.rec.status, f.rec.pending = "active", nil
					f.upgradeScript = []string{"installing", "active"}
				},
				Config: clusterExtensionConfig(f.server.URL, active, `version = "1.1.0"`),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(clusterExtensionAddr, "version", "1.1.0"),
					resource.TestCheckResourceAttr(clusterExtensionAddr, "installed_version", "1.1.0"),
					resource.TestCheckResourceAttr(clusterExtensionAddr, "status", "active"),
				),
			},
		},
	})
}

func TestClusterExtensionResourceWithoutWait(t *testing.T) {
	fastExtensionWaits(t, 5*time.Second)
	f := newExtensionAPI(t, "1.0.0")
	f.installScript = []string{"installing", "active"}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy: func(*terraform.State) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			// Not polled after the DELETE: the install is still being removed.
			if f.rec == nil || !f.rec.removing || len(f.rec.pending) != f.pendingAtDelete || f.deletes != 1 {
				return fmt.Errorf("destroy with wait_for = none must not wait: rec=%+v deletes=%d", f.rec, f.deletes)
			}
			return nil
		},
		Steps: []resource.TestStep{
			{
				Config: clusterExtensionConfig(f.server.URL),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(clusterExtensionAddr, "wait_for", "none"),
					resource.TestCheckResourceAttr(clusterExtensionAddr, "status", "installing"),
					func(*terraform.State) error {
						// One read before the install, for a removal in progress; no polling after it.
						if _, gets, installs, _, _ := f.counts(); gets != 1 || installs != 1 {
							return fmt.Errorf("wait_for = none polled: GETs=%d installs=%d", gets, installs)
						}
						return nil
					},
				),
			},
			{
				Config:   clusterExtensionConfig(f.server.URL),
				PlanOnly: true,
			},
		},
	})
}

func TestClusterExtensionResourceCreateWithVersion(t *testing.T) {
	fastExtensionWaits(t, 5*time.Second)
	f := newExtensionAPI(t, "1.0.0")
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: clusterExtensionConfig(f.server.URL, `wait_for = "active"`, `version = "1.0.0"`),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(clusterExtensionAddr, "version", "1.0.0"),
					resource.TestCheckResourceAttr(clusterExtensionAddr, "installed_version", "1.0.0"),
				),
			},
			{
				Config:   clusterExtensionConfig(f.server.URL, `wait_for = "active"`, `version = "1.0.0"`),
				PlanOnly: true,
			},
		},
	})
}

// A failed install is an error, and the install stays tracked: it is removed
// again at destroy instead of being left behind in the cluster.
func TestClusterExtensionResourceFailedInstallStaysInState(t *testing.T) {
	fastExtensionWaits(t, 5*time.Second)
	f := newExtensionAPI(t, "1.0.0")
	f.installScript = []string{"installing", "failed"}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy: func(*terraform.State) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.rec != nil || f.deletes != 2 {
				return fmt.Errorf("the failed install was leaked: rec=%+v deletes=%d", f.rec, f.deletes)
			}
			return nil
		},
		Steps: []resource.TestStep{
			{
				Config:      clusterExtensionConfig(f.server.URL, `wait_for = "active"`),
				ExpectError: regexp.MustCompile(`(?s)Extension\s+did\s+not\s+become\s+active.*failed\s+\(installed\s+version.*tainted`),
			},
			{
				// The failed create tainted the resource: the next apply
				// replaces it, and this time the install succeeds.
				PreConfig: func() {
					f.mu.Lock()
					defer f.mu.Unlock()
					f.installScript = []string{"installing", "active"}
				},
				Config: clusterExtensionConfig(f.server.URL, `wait_for = "active"`),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(clusterExtensionAddr, plancheck.ResourceActionDestroyBeforeCreate)},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(clusterExtensionAddr, "status", "active"),
					func(*terraform.State) error {
						if _, _, installs, _, deletes := f.counts(); installs != 2 || deletes != 1 {
							return fmt.Errorf("the tainted install must be removed and reinstalled: installs=%d deletes=%d", installs, deletes)
						}
						return nil
					},
				),
			},
		},
	})
}

// ---- direct resource tests ----

type extensionHarness struct {
	t      *testing.T
	ctx    context.Context
	r      *clusterExtensionResource
	schema schema.Schema
}

func newExtensionHarness(t *testing.T, f *extensionAPI) *extensionHarness {
	t.Helper()
	return newExtensionHarnessWithin(t, f, 10*time.Second)
}

// newExtensionHarnessWithin bounds the whole call by d. A wait that must end
// at the timeout variable is given a d far beyond it, so a wait that ignores
// the variable shows as a slow call instead of as the harness giving up first.
func newExtensionHarnessWithin(t *testing.T, f *extensionAPI, d time.Duration) *extensionHarness {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), d)
	t.Cleanup(cancel)
	r := &clusterExtensionResource{client: skycloak.New(f.server.URL, "unused", "")}
	var resp frameworkresource.SchemaResponse
	r.Schema(ctx, frameworkresource.SchemaRequest{}, &resp)
	return &extensionHarness{t: t, ctx: ctx, r: r, schema: resp.Schema}
}

func optString(v string) types.String {
	if v == "" {
		return types.StringNull()
	}
	return types.StringValue(v)
}

// extPlanModel is the configuration as planned for a create: the computed
// attributes are unknown.
func extPlanModel(version, waitFor string) clusterExtensionModel {
	return clusterExtensionModel{
		ID:                  types.StringUnknown(),
		ClusterID:           types.StringValue(testExtClusterID),
		ExtensionID:         types.StringValue(testClusterExtensionID),
		Parameters:          types.MapNull(types.StringType),
		ParametersWO:        types.MapNull(types.StringType),
		ParametersWOVersion: types.Int64Null(),
		Version:             optString(version),
		WaitFor:             optString(waitFor),
		ExtensionName:       types.StringUnknown(),
		Source:              types.StringUnknown(),
		InstalledVersion:    types.StringUnknown(),
		AvailableVersion:    types.StringUnknown(),
		Status:              types.StringUnknown(),
		UpgradeAvailable:    types.BoolUnknown(),
		InstalledAt:         types.StringUnknown(),
	}
}

// extStateModel is a stored install.
func extStateModel(version, waitFor, installed, available, status string) clusterExtensionModel {
	m := extPlanModel(version, waitFor)
	m.ID = types.StringValue(testExtClusterID + "/" + testClusterExtensionID)
	m.ExtensionName = types.StringValue("Magic Link")
	m.Source = types.StringValue("custom")
	m.InstalledVersion = types.StringValue(installed)
	m.AvailableVersion = optString(available)
	m.Status = types.StringValue(status)
	m.UpgradeAvailable = types.BoolValue(false)
	m.InstalledAt = types.StringValue("2026-01-01T00:00:00Z")
	return m
}

func (h *extensionHarness) raw(m *clusterExtensionModel) tftypes.Value {
	h.t.Helper()
	if m == nil {
		return tftypes.NewValue(h.schema.Type().TerraformType(h.ctx), nil)
	}
	state := tfsdk.State{Schema: h.schema}
	if diags := state.Set(h.ctx, m); diags.HasError() {
		h.t.Fatal(diags)
	}
	return state.Raw
}

// stored reads the model out of a response state, or nil when it holds none.
func (h *extensionHarness) stored(state tfsdk.State) *clusterExtensionModel {
	h.t.Helper()
	if state.Raw.IsNull() {
		return nil
	}
	var m clusterExtensionModel
	if diags := state.Get(h.ctx, &m); diags.HasError() {
		h.t.Fatal(diags)
	}
	return &m
}

func (h *extensionHarness) create(plan clusterExtensionModel) (*clusterExtensionModel, string) {
	h.t.Helper()
	req := frameworkresource.CreateRequest{Plan: tfsdk.Plan{Schema: h.schema, Raw: h.raw(&plan)}, Config: tfsdk.Config{Schema: h.schema, Raw: h.raw(&plan)}}
	resp := frameworkresource.CreateResponse{State: tfsdk.State{Schema: h.schema, Raw: h.raw(nil)}}
	h.r.Create(h.ctx, req, &resp)
	return h.stored(resp.State), diagText(resp.Diagnostics.Errors())
}

func (h *extensionHarness) update(plan, state clusterExtensionModel) (*clusterExtensionModel, string) {
	h.t.Helper()
	stateRaw := h.raw(&state)
	req := frameworkresource.UpdateRequest{Plan: tfsdk.Plan{Schema: h.schema, Raw: h.raw(&plan)}, State: tfsdk.State{Schema: h.schema, Raw: stateRaw}}
	resp := frameworkresource.UpdateResponse{State: tfsdk.State{Schema: h.schema, Raw: stateRaw}}
	h.r.Update(h.ctx, req, &resp)
	return h.stored(resp.State), diagText(resp.Diagnostics.Errors())
}

func (h *extensionHarness) del(state clusterExtensionModel) string {
	h.t.Helper()
	req := frameworkresource.DeleteRequest{State: tfsdk.State{Schema: h.schema, Raw: h.raw(&state)}}
	resp := frameworkresource.DeleteResponse{}
	h.r.Delete(h.ctx, req, &resp)
	return diagText(resp.Diagnostics.Errors())
}

func diagText(errs diag.Diagnostics) string {
	var parts []string
	for _, e := range errs {
		parts = append(parts, e.Summary()+": "+e.Detail())
	}
	return strings.Join(parts, "\n")
}

func TestClusterExtensionCreate(t *testing.T) {
	t.Run("a failed install fails the apply and stays in state", func(t *testing.T) {
		fastExtensionWaits(t, 5*time.Second)
		f := newExtensionAPI(t, "1.0.0")
		f.installScript = []string{"installing", "failed"}
		got, errText := newExtensionHarness(t, f).create(extPlanModel("", "active"))
		if !strings.Contains(errText, "Extension did not become active") || !strings.Contains(errText, "failed (installed version") || !strings.Contains(errText, "tainted") {
			t.Fatalf("error = %q", errText)
		}
		if got == nil || got.Status.ValueString() != "failed" || got.ID.ValueString() != testExtClusterID+"/"+testClusterExtensionID {
			t.Fatalf("the install must be kept in state with its status, got %+v", got)
		}
	})
	t.Run("a stuck install times out naming the last status and stays in state", func(t *testing.T) {
		fastExtensionWaits(t, 200*time.Millisecond)
		f := newExtensionAPI(t, "1.0.0")
		f.installScript = []string{"installing"}
		got, errText := newExtensionHarnessWithin(t, f, 30*time.Second).create(extPlanModel("", "active"))
		if !strings.Contains(errText, `last status "installing"`) {
			t.Fatalf("error = %q", errText)
		}
		if got == nil || got.Status.ValueString() != "installing" {
			t.Fatalf("the install must be kept in state, got %+v", got)
		}
	})
	t.Run("none reads once before the install and never polls", func(t *testing.T) {
		fastExtensionWaits(t, 5*time.Second)
		f := newExtensionAPI(t, "1.0.0")
		got, errText := newExtensionHarness(t, f).create(extPlanModel("", "none"))
		_, gets, installs, _, _ := f.counts()
		if errText != "" || gets != 1 || installs != 1 || got == nil || got.Status.ValueString() != "installing" {
			t.Fatalf("error=%q gets=%d installs=%d state=%+v", errText, gets, installs, got)
		}
	})
	t.Run("a version that is not the installed one fails and stays in state", func(t *testing.T) {
		fastExtensionWaits(t, 5*time.Second)
		f := newExtensionAPI(t, "1.0.0")
		got, errText := newExtensionHarness(t, f).create(extPlanModel("1.1.0", "active"))
		if !strings.Contains(errText, `"1.0.0"`) || !strings.Contains(errText, `"1.1.0"`) || !strings.Contains(errText, "Installed version does not match") {
			t.Fatalf("error = %q, want both versions named", errText)
		}
		if got == nil || got.InstalledVersion.ValueString() != "1.0.0" || got.Status.ValueString() != "active" {
			t.Fatalf("the install must be kept in state, got %+v", got)
		}
	})
	t.Run("without a wait a record with no installed version is not a mismatch when the available version matches", func(t *testing.T) {
		fastExtensionWaits(t, 5*time.Second)
		f := newExtensionAPI(t, "1.1.0")
		empty := ""
		f.installedOnCreate = &empty
		got, errText := newExtensionHarness(t, f).create(extPlanModel("1.1.0", "none"))
		_, gets, _, _, _ := f.counts()
		if errText != "" || gets != 1 || got == nil || got.Version.ValueString() != "1.1.0" {
			t.Fatalf("error=%q gets=%d state=%+v", errText, gets, got)
		}
	})
	t.Run("without a wait a record with an old installed version is not a mismatch either", func(t *testing.T) {
		fastExtensionWaits(t, 5*time.Second)
		f := newExtensionAPI(t, "1.1.0")
		old := "0.9.0"
		f.installedOnCreate = &old
		if _, errText := newExtensionHarness(t, f).create(extPlanModel("1.1.0", "none")); errText != "" {
			t.Fatalf("error = %q", errText)
		}
	})
	t.Run("without a wait a different available version fails and taints", func(t *testing.T) {
		fastExtensionWaits(t, 5*time.Second)
		f := newExtensionAPI(t, "1.0.0")
		got, errText := newExtensionHarness(t, f).create(extPlanModel("1.1.0", "none"))
		if !strings.Contains(errText, "Installed version does not match") || !strings.Contains(errText, `"1.0.0"`) || !strings.Contains(errText, "tainted") {
			t.Fatalf("error = %q", errText)
		}
		if got == nil || got.Status.ValueString() != "installing" {
			t.Fatalf("the install must be saved in state, got %+v", got)
		}
	})
	for _, wait := range []string{"none", "active"} {
		t.Run("an earlier removal is waited for before the install, wait_for "+wait, func(t *testing.T) {
			fastExtensionWaits(t, 5*time.Second)
			f := newExtensionAPI(t, "1.0.0")
			f.rec = &fakeInstall{status: "removing", installed: "1.0.0", removing: true, pending: []string{"removing", "removing"}}
			got, errText := newExtensionHarness(t, f).create(extPlanModel("", wait))
			if _, _, installs, _, _ := f.counts(); errText != "" || installs != 1 || got == nil {
				t.Fatalf("error=%q installs=%d state=%+v, want the install made after the removal", errText, installs, got)
			}
		})
	}
	t.Run("a failed read before the install is reported as a read error", func(t *testing.T) {
		fastExtensionWaits(t, 5*time.Second)
		f := newExtensionAPI(t, "1.0.0")
		f.failNextGet = true
		got, errText := newExtensionHarness(t, f).create(extPlanModel("", "none"))
		if _, _, installs, _, _ := f.counts(); !strings.Contains(errText, "Unable to read cluster extension") || installs != 0 || got != nil {
			t.Fatalf("error=%q installs=%d state=%+v", errText, installs, got)
		}
	})
	t.Run("a removal that does not finish fails before any install", func(t *testing.T) {
		fastExtensionWaits(t, 200*time.Millisecond)
		f := newExtensionAPI(t, "1.0.0")
		f.rec = &fakeInstall{status: "removing", installed: "1.0.0", removing: true, pending: slices.Repeat([]string{"removing"}, 100000)}
		got, errText := newExtensionHarnessWithin(t, f, 30*time.Second).create(extPlanModel("", "active"))
		if _, _, installs, _, _ := f.counts(); !strings.Contains(errText, "Extension is still being removed") || installs != 0 || got != nil {
			t.Fatalf("error=%q installs=%d state=%+v", errText, installs, got)
		}
	})
	t.Run("an install API error leaves nothing in state", func(t *testing.T) {
		fastExtensionWaits(t, 5*time.Second)
		f := newExtensionAPI(t, "1.0.0")
		f.seed("active", "1.0.0") // already installed: the API answers 409
		got, errText := newExtensionHarness(t, f).create(extPlanModel("", "none"))
		if got != nil || !strings.Contains(errText, "Unable to install extension") {
			t.Fatalf("state=%+v error=%q", got, errText)
		}
	})
}

func TestClusterExtensionUpdate(t *testing.T) {
	const waitActive = "active"
	prior := func(wait string) clusterExtensionModel {
		return extStateModel("", wait, "1.0.0", "1.1.0", "active")
	}
	t.Run("the new version is saved only once the cluster has restarted", func(t *testing.T) {
		fastExtensionWaits(t, 5*time.Second)
		f := newExtensionAPI(t, "1.1.0")
		f.seed("active", "1.0.0")
		f.restartScript = []string{"updating", "updating", "available"}
		got, errText := newExtensionHarness(t, f).update(extPlanModel("1.1.0", waitActive), prior(waitActive))
		if errText != "" || got == nil || got.Version.ValueString() != "1.1.0" || f.clusterReads != 3 {
			t.Fatalf("error=%q cluster reads=%d state=%+v", errText, f.clusterReads, got)
		}
	})
	t.Run("without a wait the cluster is not read", func(t *testing.T) {
		fastExtensionWaits(t, 5*time.Second)
		f := newExtensionAPI(t, "1.1.0")
		f.seed("active", "1.0.0")
		f.restartScript = []string{"updating"}
		_, errText := newExtensionHarness(t, f).update(extPlanModel("1.1.0", "none"), prior("none"))
		if errText != "" || f.clusterReads != 0 {
			t.Fatalf("error=%q cluster reads=%d", errText, f.clusterReads)
		}
	})
	t.Run("a restart that fails keeps the previous version until the cluster is available", func(t *testing.T) {
		fastExtensionWaits(t, 5*time.Second)
		f := newExtensionAPI(t, "1.1.0")
		f.seed("active", "1.0.0")
		f.restartScript = []string{"updating", "failed"}
		h := newExtensionHarness(t, f)
		got, errText := h.update(extPlanModel("1.1.0", waitActive), prior(waitActive))
		for _, want := range []string{"Cluster did not become available", "is failed", `"1.1.0"`} {
			if !strings.Contains(errText, want) {
				t.Fatalf("error = %q, want %q", errText, want)
			}
		}
		if got == nil || !got.Version.IsNull() || got.InstalledVersion.ValueString() != "1.1.0" {
			t.Fatalf("state = %+v, want the installed version read and the version still pending", got)
		}
		// The next apply finds the install already on the version, and still
		// does not save it before the cluster is available.
		if got, errText = h.update(extPlanModel("1.1.0", waitActive), *got); errText == "" || !got.Version.IsNull() {
			t.Fatalf("error=%q state=%+v, want the failed cluster reported again", errText, got)
		}
		f.cluster = nil
		got, errText = h.update(extPlanModel("1.1.0", waitActive), *got)
		if _, _, _, upgrades, _ := f.counts(); errText != "" || got.Version.ValueString() != "1.1.0" || upgrades != 1 {
			t.Fatalf("error=%q upgrades=%d state=%+v", errText, upgrades, got)
		}
	})
	t.Run("a restart that outlasts the wait names the cluster status", func(t *testing.T) {
		fastExtensionWaits(t, 200*time.Millisecond)
		f := newExtensionAPI(t, "1.1.0")
		f.seed("active", "1.0.0")
		f.restartScript = []string{"updating"}
		got, errText := newExtensionHarnessWithin(t, f, 30*time.Second).update(extPlanModel("1.1.0", waitActive), prior(waitActive))
		if !strings.Contains(errText, `with last status "updating"`) || got == nil || !got.Version.IsNull() {
			t.Fatalf("error=%q state=%+v", errText, got)
		}
	})
	t.Run("a 409 while the cluster restarts says so", func(t *testing.T) {
		fastExtensionWaits(t, 5*time.Second)
		f := newExtensionAPI(t, "1.1.0")
		f.seed("active", "1.0.0")
		f.beforeUpgrade = func() { f.cluster = []string{"updating"} } // another extension change
		got, errText := newExtensionHarness(t, f).update(extPlanModel("1.1.0", waitActive), prior(waitActive))
		if !strings.Contains(errText, "cannot be installed while the cluster is updating") || strings.Contains(errText, "pinned") {
			t.Fatalf("error = %q, want the refusal to name the cluster", errText)
		}
		if got == nil || !got.Version.IsNull() {
			t.Fatalf("the previous version must stay in state: %+v", got)
		}
	})
	t.Run("without an available version the upgrade is refused", func(t *testing.T) {
		fastExtensionWaits(t, 5*time.Second)
		f := newExtensionAPI(t, "")
		f.seed("active", "1.0.0")
		got, errText := newExtensionHarness(t, f).update(extPlanModel("1.1.0", waitActive), prior(waitActive))
		if !strings.Contains(errText, "reports no available version") || strings.Contains(errText, "Set version to") {
			t.Fatalf("error = %q", errText)
		}
		if _, _, _, upgrades, _ := f.counts(); upgrades != 0 || got == nil || !got.Version.IsNull() {
			t.Fatalf("upgrades=%d state=%+v", upgrades, got)
		}
	})
	t.Run("a version change upgrades once and waits for the new version", func(t *testing.T) {
		fastExtensionWaits(t, 5*time.Second)
		f := newExtensionAPI(t, "1.1.0")
		f.seed("active", "1.0.0")
		// The first read after the upgrade still shows the old install.
		f.upgradeScript = []string{"active", "installing", "active"}
		got, errText := newExtensionHarness(t, f).update(extPlanModel("1.1.0", waitActive), prior(waitActive))
		if _, _, _, upgrades, _ := f.counts(); errText != "" || upgrades != 1 {
			t.Fatalf("error=%q upgrades=%d", errText, upgrades)
		}
		if got.InstalledVersion.ValueString() != "1.1.0" || got.Version.ValueString() != "1.1.0" || got.Status.ValueString() != "active" {
			t.Fatalf("state = %+v", got)
		}
	})
	t.Run("an install already on the version is left alone", func(t *testing.T) {
		fastExtensionWaits(t, 5*time.Second)
		f := newExtensionAPI(t, "1.1.0")
		f.seed("active", "1.1.0") // upgraded by someone else after the plan
		got, errText := newExtensionHarness(t, f).update(extPlanModel("1.1.0", waitActive), prior(waitActive))
		if _, _, _, upgrades, _ := f.counts(); errText != "" || upgrades != 0 || got == nil || got.InstalledVersion.ValueString() != "1.1.0" || got.Version.ValueString() != "1.1.0" {
			t.Fatalf("error=%q upgrades=%d state=%+v", errText, upgrades, got)
		}
	})
	t.Run("a version published after the plan is refused before any upgrade call", func(t *testing.T) {
		fastExtensionWaits(t, 5*time.Second)
		f := newExtensionAPI(t, "1.2.0")
		f.seed("active", "1.0.0")
		got, errText := newExtensionHarness(t, f).update(extPlanModel("1.1.0", waitActive), prior(waitActive))
		for _, want := range []string{"Version cannot be upgraded to", "1.2.0", "1.1.0"} {
			if !strings.Contains(errText, want) {
				t.Fatalf("error = %q, want %q", errText, want)
			}
		}
		if _, _, _, upgrades, _ := f.counts(); upgrades != 0 {
			t.Fatalf("an upgrade call was made although it would install another version")
		}
		if got == nil || !got.Version.IsNull() || got.InstalledVersion.ValueString() != "1.0.0" {
			t.Fatalf("the version must not be recorded: %+v", got)
		}
	})
	t.Run("an upgrade a previous apply started is waited for, not refused", func(t *testing.T) {
		fastExtensionWaits(t, 5*time.Second)
		f := newExtensionAPI(t, "1.1.0")
		f.upgradeScript = []string{"installing", "active"}
		f.seedUpgrading("1.0.0", "1.1.0")
		got, errText := newExtensionHarness(t, f).update(extPlanModel("1.1.0", waitActive), prior(waitActive))
		if _, _, _, upgrades, _ := f.counts(); errText != "" || upgrades != 0 {
			t.Fatalf("error=%q upgrades=%d, want the running upgrade to be waited for", errText, upgrades)
		}
		if got == nil || got.InstalledVersion.ValueString() != "1.1.0" || got.Version.ValueString() != "1.1.0" || got.Status.ValueString() != "active" {
			t.Fatalf("state = %+v", got)
		}
	})
	t.Run("an operation in progress is refused without a wait: nothing confirms where it lands", func(t *testing.T) {
		fastExtensionWaits(t, 5*time.Second)
		f := newExtensionAPI(t, "1.1.0")
		f.seedUpgrading("1.0.0", "1.1.0")
		got, errText := newExtensionHarness(t, f).update(extPlanModel("1.1.0", "none"), prior("none"))
		for _, want := range []string{"Extension cannot be upgraded", "in progress", `wait_for = "active"`} {
			if !strings.Contains(errText, want) {
				t.Fatalf("error = %q, want %q", errText, want)
			}
		}
		if _, _, _, upgrades, _ := f.counts(); upgrades != 0 || got == nil || !got.Version.IsNull() {
			t.Fatalf("upgrades=%d state=%+v, want no upgrade and the previous version kept", upgrades, got)
		}
	})
	t.Run("an operation in progress that ends on the previous version is not recorded", func(t *testing.T) {
		// An unrelated operation reports the newer version as available but
		// leaves the install where it was: the wait never sees the version.
		fastExtensionWaits(t, 2*time.Second)
		f := newExtensionAPI(t, "1.1.0")
		f.rec = &fakeInstall{status: "installing", installed: "1.0.0", pending: []string{"installing", "active"}}
		got, errText := newExtensionHarnessWithin(t, f, 30*time.Second).update(extPlanModel("1.1.0", waitActive), prior(waitActive))
		if !strings.Contains(errText, "Extension did not become active") {
			t.Fatalf("error = %q, want the wait to fail", errText)
		}
		if _, _, _, upgrades, _ := f.counts(); upgrades != 0 || got == nil || !got.Version.IsNull() || got.InstalledVersion.ValueString() != "1.0.0" {
			t.Fatalf("upgrades=%d state=%+v, want the previous version kept", upgrades, got)
		}
	})
	t.Run("a failed install on the version is refused, not recorded", func(t *testing.T) {
		fastExtensionWaits(t, 5*time.Second)
		f := newExtensionAPI(t, "1.1.0")
		f.seed("failed", "1.1.0")
		got, errText := newExtensionHarness(t, f).update(extPlanModel("1.1.0", "none"), prior("none"))
		for _, want := range []string{"Extension cannot be upgraded", "failed", "-replace"} {
			if !strings.Contains(errText, want) {
				t.Fatalf("error = %q, want %q", errText, want)
			}
		}
		if _, _, _, upgrades, _ := f.counts(); upgrades != 0 || got == nil || !got.Version.IsNull() || got.Status.ValueString() != "failed" {
			t.Fatalf("upgrades=%d state=%+v, want no upgrade and the previous version kept", upgrades, got)
		}
	})
	t.Run("without a wait, an upgrade already failed on the read after it keeps the previous version", func(t *testing.T) {
		fastExtensionWaits(t, 5*time.Second)
		f := newExtensionAPI(t, "1.1.0")
		f.seed("active", "1.0.0")
		f.upgradeScript = []string{"failed"}
		got, errText := newExtensionHarness(t, f).update(extPlanModel("1.1.0", "none"), prior("none"))
		if !strings.Contains(errText, "Extension did not become active") || !strings.Contains(errText, "failed after the upgrade was accepted") {
			t.Fatalf("error = %q, want the failed upgrade reported", errText)
		}
		if _, _, _, upgrades, _ := f.counts(); upgrades != 1 || got == nil || !got.Version.IsNull() || got.Status.ValueString() != "failed" {
			t.Fatalf("upgrades=%d state=%+v, want one upgrade and the previous version kept", upgrades, got)
		}
	})
	t.Run("without a wait, an accepted upgrade still in progress saves the version", func(t *testing.T) {
		fastExtensionWaits(t, 5*time.Second)
		f := newExtensionAPI(t, "1.1.0")
		f.seed("active", "1.0.0")
		f.upgradeScript = []string{"installing", "active"}
		got, errText := newExtensionHarness(t, f).update(extPlanModel("1.1.0", "none"), prior("none"))
		if errText != "" || got == nil || got.Version.ValueString() != "1.1.0" {
			t.Fatalf("error=%q state=%+v, want the version saved", errText, got)
		}
	})
	t.Run("a 409 while another operation runs is refused, not counted as an upgrade", func(t *testing.T) {
		fastExtensionWaits(t, 5*time.Second)
		f := newExtensionAPI(t, "1.1.0")
		f.seed("active", "1.0.0")
		f.upgradeScript = []string{"installing", "active"}
		f.beforeUpgrade = func() {
			f.rec = &fakeInstall{status: "installing", installed: "1.0.0", pending: slices.Clone(f.upgradeScript), target: "1.1.0"}
		}
		got, errText := newExtensionHarness(t, f).update(extPlanModel("1.1.0", waitActive), prior(waitActive))
		if !strings.Contains(errText, "Extension cannot be upgraded") || !strings.Contains(errText, "installing") {
			t.Fatalf("error = %q, want the refusal naming the operation in progress", errText)
		}
		if got == nil || !got.Version.IsNull() {
			t.Fatalf("the previous version must stay in state: %+v", got)
		}
	})
	t.Run("a 409 after which the install runs the version is a success", func(t *testing.T) {
		fastExtensionWaits(t, 5*time.Second)
		f := newExtensionAPI(t, "1.1.0")
		f.seed("active", "1.0.0")
		f.beforeUpgrade = func() { f.rec = &fakeInstall{status: "active", installed: "1.1.0"} }
		got, errText := newExtensionHarness(t, f).update(extPlanModel("1.1.0", waitActive), prior(waitActive))
		if errText != "" || got == nil || got.Version.ValueString() != "1.1.0" || got.InstalledVersion.ValueString() != "1.1.0" {
			t.Fatalf("error=%q state=%+v", errText, got)
		}
	})
	t.Run("an operation in progress towards another version is refused", func(t *testing.T) {
		fastExtensionWaits(t, 5*time.Second)
		f := newExtensionAPI(t, "1.2.0")
		f.seedUpgrading("1.0.0", "1.2.0")
		got, errText := newExtensionHarness(t, f).update(extPlanModel("1.1.0", waitActive), prior(waitActive))
		for _, want := range []string{"Extension cannot be upgraded", `lands on version "1.2.0"`, `"1.1.0"`} {
			if !strings.Contains(errText, want) {
				t.Fatalf("error = %q, want %q", errText, want)
			}
		}
		if _, _, _, upgrades, _ := f.counts(); upgrades != 0 || got == nil || !got.Version.IsNull() {
			t.Fatalf("upgrades=%d state=%+v, want no upgrade and the previous version kept", upgrades, got)
		}
	})
	t.Run("an accepted upgrade to another version is refused", func(t *testing.T) {
		fastExtensionWaits(t, 5*time.Second)
		f := newExtensionAPI(t, "1.1.0")
		f.seed("active", "1.0.0")
		// A newer version is published between the read and the upgrade call.
		f.beforeUpgrade = func() { f.latest = "1.2.0" }
		got, errText := newExtensionHarness(t, f).update(extPlanModel("1.1.0", waitActive), prior(waitActive))
		for _, want := range []string{"Extension upgraded to another version", `"1.2.0"`, `"1.1.0"`} {
			if !strings.Contains(errText, want) {
				t.Fatalf("error = %q, want %q", errText, want)
			}
		}
		if got == nil || !got.Version.IsNull() {
			t.Fatalf("the previous version must stay in state: %+v", got)
		}
	})
	t.Run("an install being removed is not already on the version", func(t *testing.T) {
		fastExtensionWaits(t, 5*time.Second)
		f := newExtensionAPI(t, "1.1.0")
		f.rec = &fakeInstall{status: "removing", installed: "1.1.0", removing: true, pending: []string{"removing"}}
		got, errText := newExtensionHarness(t, f).update(extPlanModel("1.1.0", "none"), prior("none"))
		if !strings.Contains(errText, "Extension cannot be upgraded") || !strings.Contains(errText, "removing") {
			t.Fatalf("error = %q, want a refusal naming the removal", errText)
		}
		if got == nil || !got.Version.IsNull() {
			t.Fatalf("the previous version must stay in state: %+v", got)
		}
	})
	t.Run("a stale installed version in state does not skip the live check", func(t *testing.T) {
		fastExtensionWaits(t, 5*time.Second)
		f := newExtensionAPI(t, "1.1.0")
		f.seed("active", "1.0.0") // the install was downgraded or reinstalled outside Terraform
		stale := extStateModel("", waitActive, "1.1.0", "1.1.0", "active")
		got, errText := newExtensionHarness(t, f).update(extPlanModel("1.1.0", waitActive), stale)
		if _, _, _, upgrades, _ := f.counts(); errText != "" || upgrades != 1 || got == nil || got.InstalledVersion.ValueString() != "1.1.0" {
			t.Fatalf("error=%q upgrades=%d state=%+v, want the upgrade made from the live install", errText, upgrades, got)
		}
	})
	for _, wait := range []string{"none", waitActive} {
		t.Run("a failed install is refused, wait_for "+wait, func(t *testing.T) {
			fastExtensionWaits(t, 10*time.Second)
			f := newExtensionAPI(t, "1.1.0")
			f.seed("failed", "1.0.0")
			got, errText := newExtensionHarness(t, f).update(extPlanModel("1.1.0", wait), extStateModel("", wait, "1.0.0", "1.1.0", "failed"))
			for _, want := range []string{"Extension cannot be upgraded", `"1.1.0"`, "failed", `"1.0.0"`, "needs an active extension"} {
				if !strings.Contains(errText, want) {
					t.Fatalf("error = %q, want %q", errText, want)
				}
			}
			if got == nil || !got.Version.IsNull() || got.Status.ValueString() != "failed" || got.InstalledVersion.ValueString() != "1.0.0" {
				t.Fatalf("the version must not be recorded: %+v", got)
			}
		})
	}
	t.Run("a pinned install is refused after the API answers 409, without a wait", func(t *testing.T) {
		fastExtensionWaits(t, 10*time.Second)
		f := newExtensionAPI(t, "1.1.0")
		f.seed("active", "1.0.0")
		f.pinned = true
		got, errText := newExtensionHarness(t, f).update(extPlanModel("1.1.0", waitActive), prior(waitActive))
		if _, _, _, upgrades, _ := f.counts(); !strings.Contains(errText, "Extension cannot be upgraded") || !strings.Contains(errText, "active at version \"1.0.0\"") || upgrades != 1 {
			t.Fatalf("error=%q upgrades=%d", errText, upgrades)
		}
		if got == nil || !got.Version.IsNull() {
			t.Fatalf("the version must not be recorded: %+v", got)
		}
	})
	t.Run("without a wait the upgrade is re-read and stored as reported", func(t *testing.T) {
		fastExtensionWaits(t, 5*time.Second)
		f := newExtensionAPI(t, "1.1.0")
		f.seed("active", "1.0.0")
		got, errText := newExtensionHarness(t, f).update(extPlanModel("1.1.0", "none"), prior("none"))
		if _, _, _, upgrades, _ := f.counts(); errText != "" || upgrades != 1 {
			t.Fatalf("error=%q upgrades=%d", errText, upgrades)
		}
		if got.Status.ValueString() != "installing" || got.InstalledVersion.ValueString() != "1.0.0" {
			t.Fatalf("state must hold what the API reports, got %+v", got)
		}
	})
	t.Run("a failed upgrade keeps the install in state and the upgrade pending", func(t *testing.T) {
		fastExtensionWaits(t, 5*time.Second)
		f := newExtensionAPI(t, "1.1.0")
		f.seed("active", "1.0.0")
		f.upgradeScript = []string{"installing", "failed"}
		got, errText := newExtensionHarness(t, f).update(extPlanModel("1.1.0", waitActive), prior(waitActive))
		if !strings.Contains(errText, "Extension did not become active") || !strings.Contains(errText, "failed (installed version") || !strings.Contains(errText, "retries the upgrade") {
			t.Fatalf("error = %q", errText)
		}
		if got == nil || got.Status.ValueString() != "failed" || got.InstalledVersion.ValueString() != "1.0.0" {
			t.Fatalf("state = %+v", got)
		}
		if !got.Version.IsNull() {
			t.Fatalf("version must stay at its previous value so the next plan retries, got %v", got.Version)
		}
	})
	t.Run("a stuck upgrade times out naming the last status", func(t *testing.T) {
		fastExtensionWaits(t, 200*time.Millisecond)
		f := newExtensionAPI(t, "1.1.0")
		f.seed("active", "1.0.0")
		f.upgradeScript = []string{"installing"}
		got, errText := newExtensionHarnessWithin(t, f, 30*time.Second).update(extPlanModel("1.1.0", waitActive), prior(waitActive))
		if !strings.Contains(errText, `last status "installing" and installed version "1.0.0"`) || got == nil || got.Status.ValueString() != "installing" || !got.Version.IsNull() {
			t.Fatalf("error=%q state=%+v", errText, got)
		}
	})
	t.Run("an upgrade that ends on another version fails the wait at once", func(t *testing.T) {
		fastExtensionWaits(t, 10*time.Second)
		f := newExtensionAPI(t, "1.1.0")
		f.seed("active", "1.0.0")
		f.upgradeLandsOn = "1.2.0" // published while the upgrade ran
		got, errText := newExtensionHarnessWithin(t, f, 30*time.Second).update(extPlanModel("1.1.0", waitActive), prior(waitActive))
		if !strings.Contains(errText, `active on version "1.2.0"`) || !strings.Contains(errText, "retries the upgrade") {
			t.Fatalf("error = %q", errText)
		}
		if got == nil || got.InstalledVersion.ValueString() != "1.2.0" || !got.Version.IsNull() {
			t.Fatalf("state = %+v, want what the API reports and the version still pending", got)
		}
	})
	t.Run("a change that is not a version change makes no upgrade", func(t *testing.T) {
		fastExtensionWaits(t, 5*time.Second)
		f := newExtensionAPI(t, "1.1.0")
		f.seed("active", "1.0.0")
		got, errText := newExtensionHarness(t, f).update(extPlanModel("", waitActive), prior("none"))
		if _, _, _, upgrades, _ := f.counts(); errText != "" || upgrades != 0 || got.InstalledVersion.ValueString() != "1.0.0" {
			t.Fatalf("error=%q upgrades=%d state=%+v", errText, upgrades, got)
		}
	})
	t.Run("a version equal to the installed one makes no upgrade", func(t *testing.T) {
		fastExtensionWaits(t, 5*time.Second)
		f := newExtensionAPI(t, "1.1.0")
		f.seed("active", "1.0.0")
		_, errText := newExtensionHarness(t, f).update(extPlanModel("1.0.0", waitActive), prior(waitActive))
		if _, _, _, upgrades, _ := f.counts(); errText != "" || upgrades != 0 {
			t.Fatalf("error=%q upgrades=%d", errText, upgrades)
		}
	})
	t.Run("an upgrade API error changes nothing", func(t *testing.T) {
		fastExtensionWaits(t, 5*time.Second)
		f := newExtensionAPI(t, "1.1.0")
		f.seed("active", "1.0.0")
		f.upgradeStatus = http.StatusForbidden
		got, errText := newExtensionHarness(t, f).update(extPlanModel("1.1.0", waitActive), prior(waitActive))
		if !strings.Contains(errText, "Unable to upgrade extension") || got == nil || !got.Version.IsNull() {
			t.Fatalf("error=%q state=%+v", errText, got)
		}
	})
	t.Run("an install that is gone is an error and changes nothing", func(t *testing.T) {
		fastExtensionWaits(t, 5*time.Second)
		f := newExtensionAPI(t, "1.1.0") // nothing installed
		got, errText := newExtensionHarness(t, f).update(extPlanModel("1.1.0", waitActive), prior(waitActive))
		if _, _, _, upgrades, _ := f.counts(); !strings.Contains(errText, "Unable to read cluster extension") || upgrades != 0 || got == nil || !got.Version.IsNull() {
			t.Fatalf("error=%q upgrades=%d state=%+v", errText, upgrades, got)
		}
	})
}

func TestClusterExtensionDelete(t *testing.T) {
	t.Run("active waits until the install is gone", func(t *testing.T) {
		fastExtensionWaits(t, 5*time.Second)
		f := newExtensionAPI(t, "1.0.0")
		f.seed("active", "1.0.0")
		errText := newExtensionHarness(t, f).del(extStateModel("", "active", "1.0.0", "1.0.0", "active"))
		_, _, _, _, deletes := f.counts()
		if rec := f.snapshot(); errText != "" || deletes != 1 || rec != nil {
			t.Fatalf("error=%q deletes=%d rec=%+v", errText, deletes, rec)
		}
	})
	t.Run("none does not wait", func(t *testing.T) {
		fastExtensionWaits(t, 5*time.Second)
		f := newExtensionAPI(t, "1.0.0")
		f.seed("active", "1.0.0")
		errText := newExtensionHarness(t, f).del(extStateModel("", "none", "1.0.0", "1.0.0", "active"))
		_, gets, _, _, deletes := f.counts()
		if rec := f.snapshot(); errText != "" || deletes != 1 || gets != 0 || rec == nil {
			t.Fatalf("error=%q deletes=%d gets=%d rec=%+v", errText, deletes, gets, rec)
		}
	})
	t.Run("an install that is already gone is not an error", func(t *testing.T) {
		fastExtensionWaits(t, 5*time.Second)
		f := newExtensionAPI(t, "1.0.0")
		if errText := newExtensionHarness(t, f).del(extStateModel("", "active", "1.0.0", "1.0.0", "active")); errText != "" {
			t.Fatalf("error = %q", errText)
		}
	})
	t.Run("an install that never goes away times out naming the last status", func(t *testing.T) {
		fastExtensionWaits(t, 200*time.Millisecond)
		f := newExtensionAPI(t, "1.0.0")
		f.removeScript = slices.Repeat([]string{"removing"}, 100000)
		f.seed("active", "1.0.0")
		errText := newExtensionHarnessWithin(t, f, 30*time.Second).del(extStateModel("", "active", "1.0.0", "1.0.0", "active"))
		if !strings.Contains(errText, `last status "removing"`) {
			t.Fatalf("error = %q", errText)
		}
	})
}

func TestClusterExtensionRead(t *testing.T) {
	read := func(t *testing.T, f *extensionAPI, state clusterExtensionModel) (*clusterExtensionModel, string) {
		t.Helper()
		h := newExtensionHarness(t, f)
		stateRaw := h.raw(&state)
		resp := frameworkresource.ReadResponse{State: tfsdk.State{Schema: h.schema, Raw: stateRaw}}
		h.r.Read(h.ctx, frameworkresource.ReadRequest{State: tfsdk.State{Schema: h.schema, Raw: stateRaw}}, &resp)
		return h.stored(resp.State), diagText(resp.Diagnostics.Errors())
	}
	t.Run("state from a release without wait_for reads as none and keeps the version", func(t *testing.T) {
		f := newExtensionAPI(t, "1.0.0")
		f.seed("active", "1.0.0")
		got, errText := read(t, f, extStateModel("1.5.0", "", "1.0.0", "1.0.0", "active"))
		if errText != "" || got == nil || got.WaitFor.ValueString() != "none" {
			t.Fatalf("error=%q state=%+v", errText, got)
		}
		if got.Version.ValueString() != "1.5.0" {
			t.Fatalf("version was overwritten: %v", got.Version)
		}
	})
	t.Run("a configured wait_for is kept", func(t *testing.T) {
		f := newExtensionAPI(t, "1.0.0")
		f.seed("active", "1.0.0")
		got, _ := read(t, f, extStateModel("", "active", "1.0.0", "1.0.0", "active"))
		if got == nil || got.WaitFor.ValueString() != "active" {
			t.Fatalf("state = %+v", got)
		}
	})
	t.Run("an install that is gone is removed from state", func(t *testing.T) {
		f := newExtensionAPI(t, "1.0.0")
		got, errText := read(t, f, extStateModel("", "active", "1.0.0", "1.0.0", "active"))
		if got != nil || errText != "" {
			t.Fatalf("state=%+v error=%q", got, errText)
		}
	})
}

func TestClusterExtensionModifyPlan(t *testing.T) {
	type tc struct {
		name        string
		latest      string // empty: the API reports no available version
		installed   bool
		live        string // the installed version the API reports; "1.0.0" when empty
		liveStatus  string // the status the API reports; "active" when empty
		state       *clusterExtensionModel
		plan        *clusterExtensionModel
		wantReads   int
		wantError   string
		wantUnknown bool
	}
	pm := func(version string) *clusterExtensionModel {
		m := extStateModel(version, "active", "1.0.0", "1.2.0", "active")
		return &m
	}
	pmp := func(version string, params map[string]string) *clusterExtensionModel {
		m := extStateModel(version, "active", "1.0.0", "1.2.0", "active")
		if params != nil {
			m.Parameters = types.MapValueMust(types.StringType, map[string]attr.Value{"sender": types.StringValue(params["sender"])})
		}
		return &m
	}
	otherExtension := pmp("1.5.0", nil)
	otherExtension.ExtensionID = types.StringValue("66666666-6666-6666-6666-666666666666")
	otherCluster := pmp("1.5.0", nil)
	otherCluster.ClusterID = types.StringValue("22222222-2222-2222-2222-222222222222")
	unknownParameters := pmp("1.0.0", map[string]string{"sender": "a"})
	unknownParameters.Parameters = types.MapUnknown(types.StringType)
	unknownValue := pmp("1.0.0", map[string]string{"sender": "a"})
	unknownValue.Parameters = types.MapValueMust(types.StringType, map[string]attr.Value{"sender": types.StringUnknown()})
	unknownCluster := pm("1.5.0")
	unknownCluster.ClusterID = types.StringUnknown()
	unknownExtension := pm("1.5.0")
	unknownExtension.ExtensionID = types.StringUnknown()
	unknownVersion := pm("")
	unknownVersion.Version = types.StringUnknown()
	for _, c := range []tc{
		{name: "create", state: nil, plan: pm("1.2.0")},
		{name: "destroy", state: pm(""), plan: nil},
		{name: "no version", state: pm(""), plan: pm("")},
		{name: "version removed", state: pm("1.0.0"), plan: pm("")},
		{name: "unknown version", state: pm(""), plan: unknownVersion},
		{name: "unchanged version", state: pm("1.2.0"), plan: pm("1.2.0")},
		{name: "version equal to the installed one", latest: "1.2.0", installed: true, state: pm(""), plan: pm("1.0.0"), wantReads: 1},
		{
			// State says 1.0.0 is installed, but the install runs 0.9.0: the
			// stale value must not skip the check.
			name: "version equal to a stale installed version", latest: "1.2.0", installed: true, live: "0.9.0", state: pm(""), plan: pm("1.0.0"),
			wantReads: 1, wantError: "publish version 1.0.0 first",
		},
		{name: "unchanged parameters and version", state: pmp("1.0.0", map[string]string{"sender": "a"}), plan: pmp("1.0.0", map[string]string{"sender": "a"})},
		{name: "changed parameters without a version", state: pm(""), plan: pmp("", map[string]string{"sender": "b"})},
		{name: "unknown parameters, version unchanged", state: pmp("1.0.0", map[string]string{"sender": "a"}), plan: unknownParameters},
		{name: "a parameter value that is unknown, version unchanged", state: pmp("1.0.0", map[string]string{"sender": "a"}), plan: unknownValue},
		{name: "unknown cluster_id with a version change", state: pm(""), plan: unknownCluster},
		{name: "unknown extension_id with a version change", state: pm(""), plan: unknownExtension},
		{name: "a different extension", state: pm(""), plan: otherExtension},
		{name: "a different cluster", state: pm(""), plan: otherCluster},
		{
			name: "changed parameters, version unchanged but not the latest", latest: "1.2.0", installed: true,
			state: pmp("1.0.0", map[string]string{"sender": "a"}), plan: pmp("1.0.0", map[string]string{"sender": "b"}),
			wantReads: 1,
			wantError: "The Skycloak API installs and upgrades an extension only to its latest available version, 1.2.0. Set version to 1.2.0, or publish version 1.0.0 first.",
		},
		{
			name: "changed parameters, version equal to the installed one but not the latest", latest: "1.2.0", installed: true,
			state: pm("1.0.0"), plan: pmp("1.0.0", map[string]string{"sender": "b"}),
			wantReads: 1, wantError: "publish version 1.0.0 first",
		},
		{
			name: "changed parameters, version the latest", latest: "1.2.0", installed: true,
			state: pmp("1.2.0", map[string]string{"sender": "a"}), plan: pmp("1.2.0", map[string]string{"sender": "b"}),
			wantReads: 1,
		},
		{
			name: "the latest version", latest: "1.2.0", installed: true, state: pm(""), plan: pm("1.2.0"),
			wantReads: 1, wantUnknown: true,
		},
		{
			name: "not the latest version", latest: "1.2.0", installed: true, state: pm(""), plan: pm("1.5.0"),
			wantReads: 1,
			wantError: "The Skycloak API installs and upgrades an extension only to its latest available version, 1.2.0. Set version to 1.2.0, or publish version 1.5.0 first.",
		},
		{
			name: "no available version", latest: "", installed: true, state: pm(""), plan: pm("1.5.0"),
			wantReads: 1, wantError: "reports no available version",
		},
		{
			name: "version equal to a failed install", latest: "1.2.0", installed: true, liveStatus: "failed", state: pm(""), plan: pm("1.0.0"),
			wantReads: 1, wantError: "Version cannot be upgraded to",
		},
		{
			name: "install not found", latest: "1.2.0", installed: false, state: pm(""), plan: pm("1.2.0"),
			wantReads: 1, wantError: "Unable to read cluster extension",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newExtensionAPI(t, c.latest)
			if c.installed {
				live := c.live
				if live == "" {
					live = "1.0.0"
				}
				status := c.liveStatus
				if status == "" {
					status = "active"
				}
				f.seed(status, live)
			}
			h := newExtensionHarness(t, f)
			req := frameworkresource.ModifyPlanRequest{
				Plan:  tfsdk.Plan{Schema: h.schema, Raw: h.raw(c.plan)},
				State: tfsdk.State{Schema: h.schema, Raw: h.raw(c.state)},
			}
			resp := frameworkresource.ModifyPlanResponse{Plan: req.Plan}
			h.r.ModifyPlan(h.ctx, req, &resp)

			requests, _, _, upgrades, _ := f.counts()
			if requests != c.wantReads || upgrades != 0 {
				t.Fatalf("requests = %d (upgrades %d), want %d reads and no upgrade", requests, upgrades, c.wantReads)
			}
			errText := diagText(resp.Diagnostics.Errors())
			if c.wantError == "" && errText != "" {
				t.Fatalf("unexpected error: %s", errText)
			}
			if c.wantError != "" && !strings.Contains(errText, c.wantError) {
				t.Fatalf("error = %q, want %q", errText, c.wantError)
			}
			if c.wantUnknown {
				for _, name := range []string{"installed_version", "available_version", "status", "installed_at"} {
					var v types.String
					resp.Diagnostics.Append(resp.Plan.GetAttribute(h.ctx, path.Root(name), &v)...)
					if !v.IsUnknown() {
						t.Errorf("%s = %v, want unknown", name, v)
					}
				}
				var up types.Bool
				resp.Diagnostics.Append(resp.Plan.GetAttribute(h.ctx, path.Root("upgrade_available"), &up)...)
				if !up.IsUnknown() {
					t.Errorf("upgrade_available = %v, want unknown", up)
				}
				for _, name := range []string{"extension_name", "source"} {
					var v types.String
					resp.Diagnostics.Append(resp.Plan.GetAttribute(h.ctx, path.Root(name), &v)...)
					if v.IsUnknown() {
						t.Errorf("%s must stay known", name)
					}
				}
			}
		})
	}
}

func TestClusterExtensionCreateVersionCheck(t *testing.T) {
	t.Run("without a wait a null available version is not a mismatch", func(t *testing.T) {
		fastExtensionWaits(t, 5*time.Second)
		f := newExtensionAPI(t, "") // the API reports available_version as null
		got, errText := newExtensionHarness(t, f).create(extPlanModel("1.1.0", "none"))
		if errText != "" || got == nil || got.Version.ValueString() != "1.1.0" {
			t.Fatalf("error=%q state=%+v", errText, got)
		}
	})
	t.Run("with a wait the installed version is compared, not the available one", func(t *testing.T) {
		fastExtensionWaits(t, 5*time.Second)
		f := newExtensionAPI(t, "1.1.0")
		old := "0.9.0"
		f.installedOnCreate = &old // the record says 1.1.0 is available, the install ends at 0.9.0
		got, errText := newExtensionHarness(t, f).create(extPlanModel("1.1.0", "active"))
		if !strings.Contains(errText, "Installed version does not match") || !strings.Contains(errText, `"0.9.0"`) {
			t.Fatalf("error = %q, want the installed version 0.9.0 named", errText)
		}
		if got == nil || got.InstalledVersion.ValueString() != "0.9.0" || got.Status.ValueString() != "active" {
			t.Fatalf("the install must be kept in state, got %+v", got)
		}
	})
	t.Run("an install that is being removed fails the wait and stays in state", func(t *testing.T) {
		fastExtensionWaits(t, 2*time.Second)
		f := newExtensionAPI(t, "1.0.0")
		f.installScript = []string{"installing", "removing"}
		got, errText := newExtensionHarnessWithin(t, f, 30*time.Second).create(extPlanModel("", "active"))
		if !strings.Contains(errText, "being removed") || !strings.Contains(errText, "tainted") {
			t.Fatalf("error = %q", errText)
		}
		if got == nil || got.Status.ValueString() != "removing" {
			t.Fatalf("the install must be kept in state, got %+v", got)
		}
	})
}

// An absent available_version is null in state, never an empty string.
func TestClusterExtensionNullAvailableVersion(t *testing.T) {
	check := func(t *testing.T, name string, got *clusterExtensionModel) {
		t.Helper()
		if got == nil || !got.AvailableVersion.IsNull() {
			t.Fatalf("%s: available_version = %+v, want null", name, got)
		}
	}
	t.Run("create", func(t *testing.T) {
		fastExtensionWaits(t, 5*time.Second)
		for _, wait := range []string{"none", "active"} {
			f := newExtensionAPI(t, "")
			got, errText := newExtensionHarness(t, f).create(extPlanModel("", wait))
			if errText != "" {
				t.Fatal(errText)
			}
			check(t, "create "+wait, got)
		}
	})
	t.Run("update", func(t *testing.T) {
		fastExtensionWaits(t, 5*time.Second)
		f := newExtensionAPI(t, "")
		f.seed("active", "1.0.0")
		got, errText := newExtensionHarness(t, f).update(extPlanModel("", "active"), extStateModel("", "none", "1.0.0", "", "active"))
		if errText != "" {
			t.Fatal(errText)
		}
		check(t, "update", got)
	})
	t.Run("read", func(t *testing.T) {
		f := newExtensionAPI(t, "")
		f.seed("active", "1.0.0")
		h := newExtensionHarness(t, f)
		stateRaw := h.raw(ptr(extStateModel("", "none", "1.0.0", "1.0.0", "active")))
		resp := frameworkresource.ReadResponse{State: tfsdk.State{Schema: h.schema, Raw: stateRaw}}
		h.r.Read(h.ctx, frameworkresource.ReadRequest{State: tfsdk.State{Schema: h.schema, Raw: stateRaw}}, &resp)
		check(t, "read", h.stored(resp.State))
	})
}

func ptr[T any](v T) *T { return &v }

func TestClusterExtensionUpdateRules(t *testing.T) {
	const waitActive = "active"
	t.Run("only wait_for changed: no upgrade although installed differs from the version", func(t *testing.T) {
		fastExtensionWaits(t, 10*time.Second)
		f := newExtensionAPI(t, "1.1.0")
		f.seed("active", "1.0.0")
		got, errText := newExtensionHarness(t, f).update(extPlanModel("1.1.0", waitActive), extStateModel("1.1.0", "none", "1.0.0", "1.1.0", "active"))
		// No upgrade was requested, so the wait is for the install as it is, not
		// for a version nobody asked for: it ends without an error.
		_, _, _, upgrades, _ := f.counts()
		if upgrades != 0 || errText != "" {
			t.Fatalf("error=%q upgrades=%d, want no error and no upgrade: the version did not change", errText, upgrades)
		}
		if got.InstalledVersion.ValueString() != "1.0.0" || got.WaitFor.ValueString() != waitActive {
			t.Fatalf("state = installed %s wait_for %s, want installed 1.0.0 and wait_for active", got.InstalledVersion, got.WaitFor)
		}
	})
	t.Run("removing version never upgrades", func(t *testing.T) {
		fastExtensionWaits(t, 5*time.Second)
		f := newExtensionAPI(t, "1.1.0")
		f.seed("active", "1.0.0")
		got, errText := newExtensionHarness(t, f).update(extPlanModel("", waitActive), extStateModel("1.1.0", "none", "1.0.0", "1.1.0", "active"))
		_, _, _, upgrades, _ := f.counts()
		if errText != "" || upgrades != 0 || got == nil || got.InstalledVersion.ValueString() != "1.0.0" || !got.Version.IsNull() {
			t.Fatalf("error=%q upgrades=%d state=%+v", errText, upgrades, got)
		}
	})
	t.Run("the read after a 409 fails: nothing is recorded", func(t *testing.T) {
		fastExtensionWaits(t, 2*time.Second)
		f := newExtensionAPI(t, "1.1.0")
		f.seed("active", "1.0.0")
		f.pinned = true
		f.failGetAfterConflict = true
		got, errText := newExtensionHarnessWithin(t, f, 30*time.Second).update(extPlanModel("1.1.0", waitActive), extStateModel("", waitActive, "1.0.0", "1.1.0", "active"))
		if !strings.Contains(errText, "Unable to read cluster extension") || !strings.Contains(errText, "boom") {
			t.Fatalf("error = %q", errText)
		}
		if got == nil || !got.Version.IsNull() {
			t.Fatalf("the version must not be recorded: %+v", got)
		}
	})
	t.Run("an install that is being removed fails the upgrade wait and keeps the previous version", func(t *testing.T) {
		fastExtensionWaits(t, 2*time.Second)
		f := newExtensionAPI(t, "1.1.0")
		f.seed("active", "1.0.0")
		f.upgradeScript = []string{"installing", "removing"}
		got, errText := newExtensionHarnessWithin(t, f, 30*time.Second).update(extPlanModel("1.1.0", waitActive), extStateModel("", waitActive, "1.0.0", "1.1.0", "active"))
		if !strings.Contains(errText, "being removed") {
			t.Fatalf("error = %q", errText)
		}
		if got == nil || got.Status.ValueString() != "removing" || !got.Version.IsNull() {
			t.Fatalf("state = %+v", got)
		}
	})
	t.Run("a wait that fails without an upgrade does not blame an upgrade", func(t *testing.T) {
		fastExtensionWaits(t, 2*time.Second)
		f := newExtensionAPI(t, "1.1.0")
		f.seed("installing", "1.0.0")
		f.mu.Lock()
		f.rec.pending = []string{"failed"}
		f.mu.Unlock()
		got, errText := newExtensionHarnessWithin(t, f, 30*time.Second).update(extPlanModel("", waitActive), extStateModel("", "none", "1.0.0", "1.1.0", "installing"))
		if !strings.Contains(errText, "Extension did not become active") || strings.Contains(errText, "upgrade") {
			t.Fatalf("error = %q, want the failure without a word about an upgrade", errText)
		}
		if got == nil || got.Status.ValueString() != "failed" || got.WaitFor.ValueString() != waitActive {
			t.Fatalf("state = %+v", got)
		}
	})
	t.Run("a wait that fails on an install already on the version keeps the previous version", func(t *testing.T) {
		fastExtensionWaits(t, 2*time.Second)
		f := newExtensionAPI(t, "1.1.0")
		f.seed("active", "1.1.0")
		f.mu.Lock()
		f.rec.pending = []string{"active", "failed"} // active on the first read, failed in the wait
		f.mu.Unlock()
		got, errText := newExtensionHarnessWithin(t, f, 30*time.Second).update(extPlanModel("1.1.0", waitActive), extStateModel("", waitActive, "1.0.0", "1.1.0", "active"))
		if !strings.Contains(errText, "Extension did not become active") || !strings.Contains(errText, "previous version stays in state") {
			t.Fatalf("error = %q", errText)
		}
		if _, _, _, upgrades, _ := f.counts(); upgrades != 0 || got == nil || got.Status.ValueString() != "failed" || !got.Version.IsNull() {
			t.Fatalf("upgrades=%d state=%+v, want no upgrade and the previous version kept", upgrades, got)
		}
	})
	t.Run("a version that matches a failed install is not recorded", func(t *testing.T) {
		fastExtensionWaits(t, 2*time.Second)
		f := newExtensionAPI(t, "1.1.0")
		f.seed("installing", "1.0.0")
		f.mu.Lock()
		f.rec.pending = []string{"failed"}
		f.mu.Unlock()
		got, errText := newExtensionHarnessWithin(t, f, 30*time.Second).update(extPlanModel("1.0.0", waitActive), extStateModel("", "none", "1.0.0", "1.1.0", "installing"))
		if !strings.Contains(errText, "Extension cannot be upgraded") || !strings.Contains(errText, "failed") {
			t.Fatalf("error = %q, want the failed install refused", errText)
		}
		if _, _, _, upgrades, _ := f.counts(); upgrades != 0 || got == nil || !got.Version.IsNull() {
			t.Fatalf("upgrades=%d state=%+v, want the previous version kept so the next plan retries", upgrades, got)
		}
	})
}

// A create that installs another version than the configured one is tainted,
// and the next apply reinstalls it.
func TestClusterExtensionResourceMismatchedCreateIsReinstalled(t *testing.T) {
	fastExtensionWaits(t, 5*time.Second)
	f := newExtensionAPI(t, "1.0.0")
	active := `wait_for = "active"`
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy: func(*terraform.State) error {
			if rec := f.snapshot(); rec != nil {
				return fmt.Errorf("install leaked: %+v", rec)
			}
			return nil
		},
		Steps: []resource.TestStep{
			{
				Config:      clusterExtensionConfig(f.server.URL, active, `version = "1.1.0"`),
				ExpectError: regexp.MustCompile(`(?s)Installed\s+version\s+does\s+not\s+match.*tainted`),
			},
			{
				Config: clusterExtensionConfig(f.server.URL, active, `version = "1.0.0"`),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(clusterExtensionAddr, plancheck.ResourceActionDestroyBeforeCreate)},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(clusterExtensionAddr, "installed_version", "1.0.0"),
					resource.TestCheckResourceAttr(clusterExtensionAddr, "version", "1.0.0"),
					func(*terraform.State) error {
						if _, _, installs, _, deletes := f.counts(); installs != 2 || deletes != 1 {
							return fmt.Errorf("the mismatched install must be removed and reinstalled: installs=%d deletes=%d", installs, deletes)
						}
						return nil
					},
				),
			},
		},
	})
}

// The fake must answer as the spec does, or the tests built on it prove nothing.
func TestExtensionFakeFollowsTheSpec(t *testing.T) {
	f := newExtensionAPI(t, "1.1.0")
	client := skycloak.New(f.server.URL, "unused", "")
	list := func() skycloak.ClusterExtension {
		t.Helper()
		got, err := client.GetClusterExtension(t.Context(), testExtClusterID, testClusterExtensionID)
		if err != nil {
			t.Fatal(err)
		}
		return *got
	}
	f.seed("active", "1.0.0")
	if got := list(); !got.UpgradeAvailable {
		t.Fatalf("an active install behind the latest version can be upgraded: %+v", got)
	}
	f.mu.Lock()
	f.pinned = true
	f.mu.Unlock()
	if got := list(); got.UpgradeAvailable {
		t.Fatalf("a pinned install must report upgrade_available false: %+v", got)
	}
	f.mu.Lock()
	f.pinned = false
	f.rec.status = "installing"
	f.mu.Unlock()
	if got := list(); got.UpgradeAvailable {
		t.Fatalf("an install that is not active must report upgrade_available false: %+v", got)
	}

	// An uninstall answers 202 with the install, as `removing`.
	req, err := http.NewRequestWithContext(t.Context(), http.MethodDelete, f.server.URL+"/clusters/"+testExtClusterID+"/extensions/"+testClusterExtensionID, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("API-Version", skycloak.DefaultAPIVersion)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var body struct {
		Status      string `json:"status"`
		ExtensionID string `json:"extension_id"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil || resp.StatusCode != http.StatusAccepted || body.Status != "removing" || body.ExtensionID != testClusterExtensionID {
		t.Fatalf("DELETE = %d %+v (%v), want 202 with the removing install", resp.StatusCode, body, err)
	}
}
