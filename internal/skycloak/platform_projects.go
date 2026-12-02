package skycloak

import (
	"context"
	"fmt"
	"net/http"
	"sync"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"

	"github.com/sky-cloak/terraform-provider-skycloak/internal/platformclient"
)

// Project states, as the Platform API reports them.
const (
	ProjectStateActive    = "active"
	ProjectStateSuspended = "suspended"
	ProjectStateDeleted   = "deleted"
)

// Project mirrors the Platform API Project resource.
type Project struct {
	ID          string
	WorkspaceID string
	Name        string
	Region      string
	Environment string
	DisplayName string
	Address     string
	Issuer      string
	State       string
	CreatedAt   string
}

// ProjectCreate is what a create sends. Environment is left to the API's
// default when empty.
type ProjectCreate struct {
	DisplayName string
	Region      string
	Environment string
}

// ProjectUpdate is what an update sends. A nil field is left as it is.
type ProjectUpdate struct {
	DisplayName *string
	Environment *string
}

// projectResult converts an API project and refuses one without an environment,
// which every project has.
func projectResult(p *platformclient.Project) (*Project, error) {
	if p.Environment == nil || *p.Environment == "" {
		return nil, fmt.Errorf("the Platform API answered a project without an environment")
	}
	return projectFromAPI(p), nil
}

func projectFromAPI(p *platformclient.Project) *Project {
	out := &Project{
		Region:      string(p.Region),
		DisplayName: p.DisplayName,
	}
	if p.Id != nil {
		out.ID = p.Id.String()
	}
	if p.WorkspaceId != nil {
		out.WorkspaceID = p.WorkspaceId.String()
	}
	if p.Name != nil {
		out.Name = *p.Name
	}
	if p.Environment != nil {
		out.Environment = string(*p.Environment)
	}
	if p.Address != nil {
		out.Address = *p.Address
	}
	if p.Issuer != nil {
		out.Issuer = *p.Issuer
	}
	if p.State != nil {
		out.State = string(*p.State)
	}
	if p.CreatedAt != nil {
		out.CreatedAt = fmtTime(*p.CreatedAt)
	}
	return out
}

// platformID parses an ID the caller holds. An invalid one yields the zero
// UUID, which the API answers with a 404, as for the managed Keycloak client.
func platformID(s string) platformclient.Id {
	id, _ := uuid.Parse(s)
	return id
}

// workspaceCache remembers the workspace an API key belongs to.
type workspaceCache struct {
	mu sync.Mutex
	id string
}

// WorkspaceID returns the ID of the workspace the Platform API key belongs to.
// A key sees only its own workspace, so the provider needs no workspace
// argument; the answer is kept for the life of the client.
func (c *PlatformClient) WorkspaceID(ctx context.Context) (string, error) {
	c.workspace.mu.Lock()
	defer c.workspace.mu.Unlock()
	if c.workspace.id != "" {
		return c.workspace.id, nil
	}
	resp, err := c.gen.WorkspacesListWithResponse(ctx, &platformclient.WorkspacesListParams{})
	if err != nil {
		return "", err
	}
	if resp.JSON200 == nil {
		return "", statusError(resp.HTTPResponse, resp.Body)
	}
	switch n := len(resp.JSON200.Items); n {
	case 1:
		if resp.JSON200.Items[0].Id == nil {
			return "", fmt.Errorf("the Platform API answered a workspace without an ID")
		}
		c.workspace.id = resp.JSON200.Items[0].Id.String()
		return c.workspace.id, nil
	case 0:
		return "", fmt.Errorf("the Platform API key does not belong to a workspace")
	default:
		return "", fmt.Errorf("the Platform API key can act on %d workspaces; expected one", n)
	}
}

// CreateProject creates a project in the key's workspace.
func (c *PlatformClient) CreateProject(ctx context.Context, in ProjectCreate) (*Project, error) {
	ws, err := c.WorkspaceID(ctx)
	if err != nil {
		return nil, err
	}
	body := platformclient.Project{
		DisplayName: in.DisplayName,
		Region:      platformclient.Region(in.Region),
	}
	if in.Environment != "" {
		env := platformclient.Environment(in.Environment)
		body.Environment = &env
	}
	resp, err := c.gen.ProjectsCreateWithResponse(ctx, platformID(ws), body)
	if err != nil {
		return nil, err
	}
	if resp.JSON201 == nil {
		return nil, statusError(resp.HTTPResponse, resp.Body)
	}
	return projectResult(resp.JSON201)
}

// GetProject reads one project of the key's workspace.
func (c *PlatformClient) GetProject(ctx context.Context, id string) (*Project, error) {
	ws, err := c.WorkspaceID(ctx)
	if err != nil {
		return nil, err
	}
	resp, err := c.gen.ProjectsReadWithResponse(ctx, platformID(ws), platformID(id))
	if err != nil {
		return nil, err
	}
	if resp.JSON200 == nil {
		return nil, statusError(resp.HTTPResponse, resp.Body)
	}
	return projectResult(resp.JSON200)
}

// UpdateProject changes a project's display name or environment.
func (c *PlatformClient) UpdateProject(ctx context.Context, id string, in ProjectUpdate) (*Project, error) {
	ws, err := c.WorkspaceID(ctx)
	if err != nil {
		return nil, err
	}
	body := platformclient.ProjectMergePatchUpdate{DisplayName: in.DisplayName}
	if in.Environment != nil {
		body.Environment = nullable.NewNullableWithValue(platformclient.Environment(*in.Environment))
	}
	resp, err := c.gen.ProjectsUpdateWithApplicationMergePatchPlusJSONBodyWithResponse(ctx, platformID(ws), platformID(id), body)
	if err != nil {
		return nil, err
	}
	if resp.JSON200 == nil {
		return nil, statusError(resp.HTTPResponse, resp.Body)
	}
	return projectResult(resp.JSON200)
}

// DeleteProject deletes a project. The API keeps it for a time and can bring
// it back, so a read right after may still answer with the deleted state.
func (c *PlatformClient) DeleteProject(ctx context.Context, id string) error {
	ws, err := c.WorkspaceID(ctx)
	if err != nil {
		return err
	}
	resp, err := c.gen.ProjectsDeleteWithResponse(ctx, platformID(ws), platformID(id))
	if err != nil {
		return err
	}
	if resp.StatusCode() != http.StatusNoContent {
		return statusError(resp.HTTPResponse, resp.Body)
	}
	return nil
}
