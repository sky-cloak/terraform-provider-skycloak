package provider

import (
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/ephemeral"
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
