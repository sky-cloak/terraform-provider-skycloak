package skycloak

import (
	"context"
	"net/http"
	"strings"

	"github.com/sky-cloak/terraform-provider-skycloak/internal/platformclient"
)

// Workspace member roles, as the Platform API names them.
const (
	MemberRoleOwner  = "owner"
	MemberRoleAdmin  = "admin"
	MemberRoleMember = "member"
)

// WorkspaceMember mirrors the Platform API WorkspaceMember resource. ProjectID
// is empty for a member of the whole workspace.
type WorkspaceMember struct {
	ID        string
	Name      string
	Email     string
	Role      string
	ProjectID string
	JoinedAt  string
}

// WorkspaceMemberUpdate is what an update sends. A nil field is left as it is.
// The API can limit a member to a project but has no call to lift the limit.
type WorkspaceMemberUpdate struct {
	Role      *string
	ProjectID *string
}

func memberFromAPI(m *platformclient.WorkspaceMember) *WorkspaceMember {
	out := &WorkspaceMember{
		ID:       m.Id.String(),
		Name:     m.Name,
		Email:    m.Email,
		Role:     string(m.Role),
		JoinedAt: fmtTime(m.JoinedAt),
	}
	if m.ProjectId != nil {
		out.ProjectID = m.ProjectId.String()
	}
	return out
}

// ListWorkspaceMembers returns every member of a workspace, oldest first.
func (c *PlatformClient) ListWorkspaceMembers(ctx context.Context, workspaceID string) ([]WorkspaceMember, error) {
	var out []WorkspaceMember
	params := &platformclient.MembersListParams{}
	for {
		resp, err := c.gen.MembersListWithResponse(ctx, platformID(workspaceID), params)
		if err != nil {
			return nil, err
		}
		if resp.JSON200 == nil {
			return nil, statusError(resp.HTTPResponse, resp.Body)
		}
		for i := range resp.JSON200.Items {
			out = append(out, *memberFromAPI(&resp.JSON200.Items[i]))
		}
		next := resp.JSON200.NextCursor
		if next == nil || *next == "" {
			return out, nil
		}
		params = &platformclient.MembersListParams{Cursor: next}
	}
}

// FindWorkspaceMember returns the member with the given email, matched without
// regard to case, or nil when the workspace has no such member.
func (c *PlatformClient) FindWorkspaceMember(ctx context.Context, workspaceID, email string) (*WorkspaceMember, error) {
	members, err := c.ListWorkspaceMembers(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	for i := range members {
		if strings.EqualFold(members[i].Email, email) {
			return &members[i], nil
		}
	}
	return nil, nil
}

// UpdateWorkspaceMember changes a member's role, project limit, or both.
func (c *PlatformClient) UpdateWorkspaceMember(ctx context.Context, workspaceID, memberID string, in WorkspaceMemberUpdate) (*WorkspaceMember, error) {
	var body platformclient.MemberRoleChange
	if in.Role != nil {
		role := platformclient.TeamRole(*in.Role)
		body.Role = &role
	}
	if in.ProjectID != nil {
		id := platformID(*in.ProjectID)
		body.ProjectId = &id
	}
	resp, err := c.gen.MembersUpdateWithResponse(ctx, platformID(workspaceID), platformID(memberID), body)
	if err != nil {
		return nil, err
	}
	if resp.JSON200 == nil {
		return nil, statusError(resp.HTTPResponse, resp.Body)
	}
	return memberFromAPI(resp.JSON200), nil
}

// RemoveWorkspaceMember removes a member from the workspace.
func (c *PlatformClient) RemoveWorkspaceMember(ctx context.Context, workspaceID, memberID string) error {
	resp, err := c.gen.MembersRemoveWithResponse(ctx, platformID(workspaceID), platformID(memberID))
	if err != nil {
		return err
	}
	if resp.StatusCode() != http.StatusNoContent {
		return statusError(resp.HTTPResponse, resp.Body)
	}
	return nil
}
