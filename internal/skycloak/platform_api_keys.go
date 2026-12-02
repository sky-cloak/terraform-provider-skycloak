package skycloak

import (
	"context"
	"net/http"
	"time"

	"github.com/sky-cloak/terraform-provider-skycloak/internal/platformclient"
)

// WorkspaceAPIKey mirrors the Platform API ApiKey resource. Secret is only set
// on the answer to a create; the API never shows it again.
type WorkspaceAPIKey struct {
	ID          string
	WorkspaceID string
	Name        string
	Prefix      string
	Scopes      []string
	ProjectID   string
	ExpiresAt   string
	CreatedAt   string
	LastUsedAt  string
	Secret      string
}

// WorkspaceAPIKeyCreate is what a create sends. Scopes nil leaves the choice to
// the API, which grants every read scope. Empty ProjectID covers the whole
// workspace, and a nil ExpiresAt never expires.
type WorkspaceAPIKeyCreate struct {
	Name      string
	Scopes    []string
	ProjectID string
	ExpiresAt *time.Time
}

func apiKeyFromAPI(k *platformclient.ApiKey) *WorkspaceAPIKey {
	out := &WorkspaceAPIKey{Name: k.Name}
	if k.Id != nil {
		out.ID = k.Id.String()
	}
	if k.WorkspaceId != nil {
		out.WorkspaceID = k.WorkspaceId.String()
	}
	if k.Prefix != nil {
		out.Prefix = *k.Prefix
	}
	if k.Scopes != nil {
		out.Scopes = scopeStrings(*k.Scopes)
	}
	if k.ProjectId != nil {
		out.ProjectID = k.ProjectId.String()
	}
	if k.ExpiresAt != nil {
		out.ExpiresAt = fmtTime(*k.ExpiresAt)
	}
	if k.CreatedAt != nil {
		out.CreatedAt = fmtTime(*k.CreatedAt)
	}
	if k.LastUsedAt != nil {
		out.LastUsedAt = fmtTime(*k.LastUsedAt)
	}
	return out
}

func scopeStrings(in []platformclient.Scope) []string {
	out := make([]string, len(in))
	for i, s := range in {
		out[i] = string(s)
	}
	return out
}

// CreateWorkspaceAPIKey issues an API key in the key's workspace. The returned
// key carries the secret, which is shown only once.
func (c *PlatformClient) CreateWorkspaceAPIKey(ctx context.Context, in WorkspaceAPIKeyCreate) (*WorkspaceAPIKey, error) {
	ws, err := c.WorkspaceID(ctx)
	if err != nil {
		return nil, err
	}
	body := platformclient.ApiKey{Name: in.Name, ExpiresAt: in.ExpiresAt}
	if in.Scopes != nil {
		scopes := make([]platformclient.Scope, len(in.Scopes))
		for i, s := range in.Scopes {
			scopes[i] = platformclient.Scope(s)
		}
		body.Scopes = &scopes
	}
	if in.ProjectID != "" {
		id := platformID(in.ProjectID)
		body.ProjectId = &id
	}
	resp, err := c.gen.ApiKeysCreateWithResponse(ctx, platformID(ws), body)
	if err != nil {
		return nil, err
	}
	if resp.JSON201 == nil {
		return nil, statusError(resp.HTTPResponse, resp.Body)
	}
	k := resp.JSON201
	out := apiKeyFromAPI(&platformclient.ApiKey{
		CreatedAt: k.CreatedAt, ExpiresAt: k.ExpiresAt, Id: k.Id, LastUsedAt: k.LastUsedAt, Name: k.Name,
		Prefix: k.Prefix, ProjectId: k.ProjectId, Scopes: k.Scopes, WorkspaceId: k.WorkspaceId,
	})
	if k.Secret != nil {
		out.Secret = *k.Secret
	}
	return out, nil
}

// GetWorkspaceAPIKey reads one API key of the key's workspace, without its secret.
func (c *PlatformClient) GetWorkspaceAPIKey(ctx context.Context, id string) (*WorkspaceAPIKey, error) {
	ws, err := c.WorkspaceID(ctx)
	if err != nil {
		return nil, err
	}
	resp, err := c.gen.ApiKeysReadWithResponse(ctx, platformID(ws), platformID(id))
	if err != nil {
		return nil, err
	}
	if resp.JSON200 == nil {
		return nil, statusError(resp.HTTPResponse, resp.Body)
	}
	return apiKeyFromAPI(resp.JSON200), nil
}

// RevokeWorkspaceAPIKey revokes an API key; it stops working at once.
func (c *PlatformClient) RevokeWorkspaceAPIKey(ctx context.Context, id string) error {
	ws, err := c.WorkspaceID(ctx)
	if err != nil {
		return err
	}
	resp, err := c.gen.ApiKeysRevokeWithResponse(ctx, platformID(ws), platformID(id))
	if err != nil {
		return err
	}
	if resp.StatusCode() != http.StatusNoContent {
		return statusError(resp.HTTPResponse, resp.Body)
	}
	return nil
}
