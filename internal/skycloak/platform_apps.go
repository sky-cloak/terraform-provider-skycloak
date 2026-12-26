package skycloak

import (
	"context"
	"net/http"

	"github.com/oapi-codegen/nullable"

	"github.com/sky-cloak/terraform-provider-skycloak/internal/platformclient"
)

// App client types, as the Platform API reports them.
const (
	AppClientTypeConfidential = "confidential"
	AppClientTypePublic       = "public"
)

// App mirrors the Platform API App resource. ClientSecret is set only on the
// answer to a create.
type App struct {
	ID                               string
	ProjectID                        string
	Name                             string
	ClientID                         string
	ClientType                       string
	ClientSecret                     string
	GrantTypes                       []string
	RedirectURIs                     []string
	PostLogoutRedirectURIs           []string
	BackchannelLogoutURI             string
	BackchannelLogoutSessionRequired bool
	RequirePar                       bool
	RequireDpop                      bool
	AllowedResources                 []string
	CreatedAt                        string
}

// AppCreate is what a create sends. BackchannelLogoutURI is left out when empty.
type AppCreate struct {
	Name                             string
	ClientType                       string
	GrantTypes                       []string
	RedirectURIs                     []string
	PostLogoutRedirectURIs           []string
	BackchannelLogoutURI             string
	BackchannelLogoutSessionRequired bool
	RequirePar                       bool
	RequireDpop                      bool
	AllowedResources                 []string
}

// AppUpdate is what an update sends. A nil field is left as it is. A
// RemoveBackchannelLogoutURI removes the address.
type AppUpdate struct {
	Name                             *string
	GrantTypes                       *[]string
	RedirectURIs                     *[]string
	PostLogoutRedirectURIs           *[]string
	BackchannelLogoutURI             *string
	RemoveBackchannelLogoutURI       bool
	BackchannelLogoutSessionRequired *bool
	RequirePar                       *bool
	RequireDpop                      *bool
	AllowedResources                 *[]string
}

func valueOf[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}

func grantsToAPI(in []string) []platformclient.GrantType {
	out := make([]platformclient.GrantType, 0, len(in))
	for _, g := range in {
		out = append(out, platformclient.GrantType(g))
	}
	return out
}

func grantsFromAPI(in []platformclient.GrantType) []string {
	out := make([]string, 0, len(in))
	for _, g := range in {
		out = append(out, string(g))
	}
	return out
}

func orEmpty(in []string) []string {
	if in == nil {
		return []string{}
	}
	return in
}

func appFromAPI(a *platformclient.App) *App {
	out := &App{
		Name:                             a.Name,
		ClientType:                       string(a.ClientType),
		GrantTypes:                       grantsFromAPI(a.GrantTypes),
		RedirectURIs:                     orEmpty(a.RedirectUris),
		PostLogoutRedirectURIs:           orEmpty(valueOf(a.PostLogoutRedirectUris)),
		BackchannelLogoutURI:             valueOf(a.BackchannelLogoutUri),
		BackchannelLogoutSessionRequired: valueOf(a.BackchannelLogoutSessionRequired),
		RequirePar:                       valueOf(a.RequirePar),
		RequireDpop:                      valueOf(a.RequireDpop),
		AllowedResources:                 orEmpty(valueOf(a.AllowedResources)),
		ClientID:                         valueOf(a.ClientId),
	}
	if a.Id != nil {
		out.ID = a.Id.String()
	}
	if a.ProjectId != nil {
		out.ProjectID = a.ProjectId.String()
	}
	if a.CreatedAt != nil {
		out.CreatedAt = fmtTime(*a.CreatedAt)
	}
	return out
}

func appWithSecretFromAPI(a *platformclient.AppWithSecret) *App {
	out := appFromAPI(&platformclient.App{
		AllowedResources:                 a.AllowedResources,
		BackchannelLogoutSessionRequired: a.BackchannelLogoutSessionRequired,
		BackchannelLogoutUri:             a.BackchannelLogoutUri,
		ClientId:                         a.ClientId,
		ClientType:                       a.ClientType,
		CreatedAt:                        a.CreatedAt,
		GrantTypes:                       a.GrantTypes,
		Id:                               a.Id,
		Name:                             a.Name,
		PostLogoutRedirectUris:           a.PostLogoutRedirectUris,
		ProjectId:                        a.ProjectId,
		RedirectUris:                     a.RedirectUris,
		RequireDpop:                      a.RequireDpop,
		RequirePar:                       a.RequirePar,
	})
	out.ClientSecret = valueOf(a.ClientSecret)
	return out
}

// CreateApp registers an app in a project of the key's workspace. The client
// secret of a confidential app is in the answer only.
func (c *PlatformClient) CreateApp(ctx context.Context, projectID string, in AppCreate) (*App, error) {
	ws, err := c.WorkspaceID(ctx)
	if err != nil {
		return nil, err
	}
	postLogout := orEmpty(in.PostLogoutRedirectURIs)
	resources := orEmpty(in.AllowedResources)
	body := platformclient.App{
		Name:                             in.Name,
		ClientType:                       platformclient.ClientType(in.ClientType),
		GrantTypes:                       grantsToAPI(in.GrantTypes),
		RedirectUris:                     orEmpty(in.RedirectURIs),
		PostLogoutRedirectUris:           &postLogout,
		BackchannelLogoutSessionRequired: &in.BackchannelLogoutSessionRequired,
		RequirePar:                       &in.RequirePar,
		RequireDpop:                      &in.RequireDpop,
		AllowedResources:                 &resources,
	}
	if in.BackchannelLogoutURI != "" {
		body.BackchannelLogoutUri = &in.BackchannelLogoutURI
	}
	resp, err := c.gen.AppsCreateWithResponse(ctx, platformID(ws), platformID(projectID), body)
	if err != nil {
		return nil, err
	}
	if resp.JSON201 == nil {
		return nil, statusError(resp.HTTPResponse, resp.Body)
	}
	return appWithSecretFromAPI(resp.JSON201), nil
}

// GetApp reads one app of a project. The answer never holds the client secret.
func (c *PlatformClient) GetApp(ctx context.Context, projectID, id string) (*App, error) {
	ws, err := c.WorkspaceID(ctx)
	if err != nil {
		return nil, err
	}
	resp, err := c.gen.AppsReadWithResponse(ctx, platformID(ws), platformID(projectID), platformID(id))
	if err != nil {
		return nil, err
	}
	if resp.JSON200 == nil {
		return nil, statusError(resp.HTTPResponse, resp.Body)
	}
	return appFromAPI(resp.JSON200), nil
}

// UpdateApp changes the fields of an app that can change.
func (c *PlatformClient) UpdateApp(ctx context.Context, projectID, id string, in AppUpdate) (*App, error) {
	ws, err := c.WorkspaceID(ctx)
	if err != nil {
		return nil, err
	}
	body := platformclient.AppMergePatchUpdate{Name: in.Name, RedirectUris: in.RedirectURIs}
	if in.GrantTypes != nil {
		g := grantsToAPI(*in.GrantTypes)
		body.GrantTypes = &g
	}
	if in.PostLogoutRedirectURIs != nil {
		body.PostLogoutRedirectUris = nullable.NewNullableWithValue(*in.PostLogoutRedirectURIs)
	}
	if in.AllowedResources != nil {
		body.AllowedResources = nullable.NewNullableWithValue(*in.AllowedResources)
	}
	switch {
	case in.BackchannelLogoutURI != nil:
		body.BackchannelLogoutUri = nullable.NewNullableWithValue(*in.BackchannelLogoutURI)
	case in.RemoveBackchannelLogoutURI:
		body.BackchannelLogoutUri = nullable.NewNullNullable[string]()
	}
	if in.BackchannelLogoutSessionRequired != nil {
		body.BackchannelLogoutSessionRequired = nullable.NewNullableWithValue(*in.BackchannelLogoutSessionRequired)
	}
	if in.RequirePar != nil {
		body.RequirePar = nullable.NewNullableWithValue(*in.RequirePar)
	}
	if in.RequireDpop != nil {
		body.RequireDpop = nullable.NewNullableWithValue(*in.RequireDpop)
	}
	resp, err := c.gen.AppsUpdateWithApplicationMergePatchPlusJSONBodyWithResponse(ctx, platformID(ws), platformID(projectID), platformID(id), body)
	if err != nil {
		return nil, err
	}
	if resp.JSON200 == nil {
		return nil, statusError(resp.HTTPResponse, resp.Body)
	}
	return appFromAPI(resp.JSON200), nil
}

// DeleteApp deletes an app.
func (c *PlatformClient) DeleteApp(ctx context.Context, projectID, id string) error {
	ws, err := c.WorkspaceID(ctx)
	if err != nil {
		return err
	}
	resp, err := c.gen.AppsDeleteWithResponse(ctx, platformID(ws), platformID(projectID), platformID(id))
	if err != nil {
		return err
	}
	if resp.StatusCode() != http.StatusNoContent {
		return statusError(resp.HTTPResponse, resp.Body)
	}
	return nil
}
