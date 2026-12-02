package provider

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/ephemeral"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

func TestWorkspaceAPIKeyEphemeralSchema(t *testing.T) {
	var resp ephemeral.SchemaResponse
	(&workspaceAPIKeyEphemeral{}).Schema(context.Background(), ephemeral.SchemaRequest{}, &resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("schema: %v", resp.Diagnostics)
	}
	secret := resp.Schema.Attributes["secret"]
	if !secret.IsComputed() || !secret.IsSensitive() {
		t.Error("secret must be computed and sensitive")
	}
	if !resp.Schema.Attributes["name"].IsRequired() {
		t.Error("name must be required")
	}
}

func TestProviderServesAPIKeyEphemeralResource(t *testing.T) {
	p := &skycloakProvider{}
	if got := len(p.EphemeralResources(context.Background())); got != 1 {
		t.Fatalf("ephemeral resources = %d, want 1", got)
	}
}

// ephemeralServer returns a provider server configured against the fake API
// and the object type of the ephemeral resource's configuration.
func ephemeralServer(t *testing.T, srv *httptest.Server) (tfprotov6.ProviderServer, tftypes.Object) {
	t.Helper()
	ctx := context.Background()
	server, err := apiKeyTestProvider(srv)["skycloak"]()
	if err != nil {
		t.Fatal(err)
	}
	schemaResp, err := server.GetProviderSchema(ctx, &tfprotov6.GetProviderSchemaRequest{})
	if err != nil {
		t.Fatal(err)
	}
	provType := schemaResp.Provider.ValueType().(tftypes.Object)
	vals := map[string]tftypes.Value{}
	for name, typ := range provType.AttributeTypes {
		vals[name] = tftypes.NewValue(typ, nil)
	}
	vals["platform_endpoint"] = tftypes.NewValue(tftypes.String, srv.URL)
	vals["platform_api_key"] = tftypes.NewValue(tftypes.String, "pk_test")
	cfg, err := tfprotov6.NewDynamicValue(provType, tftypes.NewValue(provType, vals))
	if err != nil {
		t.Fatal(err)
	}
	cfgResp, err := server.ConfigureProvider(ctx, &tfprotov6.ConfigureProviderRequest{Config: &cfg})
	if err != nil || len(cfgResp.Diagnostics) > 0 {
		t.Fatalf("configure: %v %v", err, cfgResp.Diagnostics)
	}
	return server, schemaResp.EphemeralResourceSchemas["skycloak_workspace_api_key"].ValueType().(tftypes.Object)
}

func ephemeralConfig(t *testing.T, typ tftypes.Object, set map[string]tftypes.Value) *tfprotov6.DynamicValue {
	t.Helper()
	vals := map[string]tftypes.Value{}
	for name, at := range typ.AttributeTypes {
		vals[name] = tftypes.NewValue(at, nil)
	}
	for k, v := range set {
		vals[k] = v
	}
	dv, err := tfprotov6.NewDynamicValue(typ, tftypes.NewValue(typ, vals))
	if err != nil {
		t.Fatal(err)
	}
	return &dv
}

func TestWorkspaceAPIKeyEphemeralOpenAndClose(t *testing.T) {
	ctx := context.Background()
	api := &fakeAPIKeyAPI{keys: map[string]map[string]any{}}
	srv := httptest.NewTLSServer(api)
	defer srv.Close()
	server, typ := ephemeralServer(t, srv)

	scopes := tftypes.NewValue(tftypes.Set{ElementType: tftypes.String},
		[]tftypes.Value{tftypes.NewValue(tftypes.String, "projects:read")})
	cfg := ephemeralConfig(t, typ, map[string]tftypes.Value{
		"name":       tftypes.NewValue(tftypes.String, "ci"),
		"project_id": tftypes.NewValue(tftypes.String, apiKeyTestProject),
		"scopes":     scopes,
		"expires_at": tftypes.NewValue(tftypes.String, "2027-01-31T00:00:00Z"),
	})
	open, err := server.OpenEphemeralResource(ctx, &tfprotov6.OpenEphemeralResourceRequest{
		TypeName: "skycloak_workspace_api_key", Config: cfg,
	})
	if err != nil || len(open.Diagnostics) > 0 {
		t.Fatalf("open: %v %s", err, open.Diagnostics[0].Detail)
	}
	result, err := open.Result.Unmarshal(typ)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]tftypes.Value
	if err := result.As(&got); err != nil {
		t.Fatal(err)
	}
	var secret, id string
	_ = got["secret"].As(&secret)
	_ = got["id"].As(&id)
	if secret != "secret-1" || id == "" {
		t.Fatalf("secret = %q, id = %q", secret, id)
	}

	api.mu.Lock()
	sent := api.keys[id]
	api.mu.Unlock()
	if sent["name"] != "ci" || sent["projectId"] != apiKeyTestProject || sent["expiresAt"] != "2027-01-31T00:00:00Z" {
		t.Errorf("fields sent to the API: %v", sent)
	}
	if s, _ := sent["scopes"].([]any); len(s) != 1 || s[0] != "projects:read" {
		t.Errorf("scopes sent to the API: %v", sent["scopes"])
	}

	closeResp, err := server.CloseEphemeralResource(ctx, &tfprotov6.CloseEphemeralResourceRequest{
		TypeName: "skycloak_workspace_api_key", Private: open.Private,
	})
	if err != nil || len(closeResp.Diagnostics) > 0 {
		t.Fatalf("close: %v %v", err, closeResp.Diagnostics)
	}
	if api.revoked != 1 || len(api.keys) != 0 {
		t.Errorf("revoked = %d, keys left = %d, want 1 and 0", api.revoked, len(api.keys))
	}
}

func TestWorkspaceAPIKeyEphemeralCloseIgnoresNotFound(t *testing.T) {
	ctx := context.Background()
	api := &fakeAPIKeyAPI{keys: map[string]map[string]any{}}
	srv := httptest.NewTLSServer(api)
	defer srv.Close()
	server, typ := ephemeralServer(t, srv)

	open, err := server.OpenEphemeralResource(ctx, &tfprotov6.OpenEphemeralResourceRequest{
		TypeName: "skycloak_workspace_api_key",
		Config:   ephemeralConfig(t, typ, map[string]tftypes.Value{"name": tftypes.NewValue(tftypes.String, "ci")}),
	})
	if err != nil || len(open.Diagnostics) > 0 {
		t.Fatalf("open: %v %s", err, open.Diagnostics[0].Detail)
	}
	// The key is gone before the run closes it.
	api.mu.Lock()
	api.keys = map[string]map[string]any{}
	api.mu.Unlock()

	// The fake answers a delete of a missing key with 204; make it answer 404.
	notFound := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"not found"}}`))
	}))
	defer notFound.Close()
	server2, _ := ephemeralServer(t, notFound)
	closeResp, err := server2.CloseEphemeralResource(ctx, &tfprotov6.CloseEphemeralResourceRequest{
		TypeName: "skycloak_workspace_api_key", Private: open.Private,
	})
	if err != nil || len(closeResp.Diagnostics) > 0 {
		t.Fatalf("close after 404: %v %v", err, closeResp.Diagnostics)
	}
}
