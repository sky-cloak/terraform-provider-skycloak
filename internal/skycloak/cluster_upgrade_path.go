package skycloak

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/sky-cloak/terraform-provider-skycloak/internal/apiclient"
)

// Upgrade path timings.
const (
	UpgradeTimingNow               = "now"
	UpgradeTimingMaintenanceWindow = "maintenance_window"
)

// UpgradePathStatus values that end a path.
const (
	UpgradePathCompleted = "completed"
	UpgradePathFailed    = "failed"
	UpgradePathCancelled = "cancelled"
)

// UpgradePathRun is a cluster upgrade path: the request to take a cluster to a
// target version one version at a time, and how far it has got.
type UpgradePathRun struct {
	ID                string
	ClusterID         string
	FromVersion       string
	TargetVersion     string
	Timing            string
	Force             bool
	Status            string
	ReachedVersion    string
	InProgressVersion string
	CancelRequested   bool
	FailureReason     string
	CreatedAt         time.Time
	Steps             []UpgradePathRunStep
}

// UpgradePathRunStep is one version on an upgrade path.
type UpgradePathRunStep struct {
	Version string
	State   string
}

// Finished reports whether the path has ended.
func (p *UpgradePathRun) Finished() bool {
	switch p.Status {
	case UpgradePathCompleted, UpgradePathFailed, UpgradePathCancelled:
		return true
	}
	return false
}

// Active reports whether the path holds the cluster: it is pending or running.
func (p *UpgradePathRun) Active() bool {
	return p.Status == "pending" || p.Status == "running"
}

// UpgradePathBlocker is a version that stops an upgrade path from starting.
type UpgradePathBlocker struct {
	Version         string
	Kind            string
	Overridable     bool
	Detail          string
	Extensions      []string
	BreakingChanges []string
}

// UpgradePathRefusedError is returned when the API refuses to start a path. It
// lists every blocking version.
type UpgradePathRefusedError struct {
	Detail   string
	Blockers []UpgradePathBlocker
}

func (e *UpgradePathRefusedError) Error() string {
	var b strings.Builder
	b.WriteString("the upgrade path was refused")
	if e.Detail != "" {
		b.WriteString(": " + e.Detail)
	}
	for _, bl := range e.Blockers {
		fmt.Fprintf(&b, "\n  - %s (%s)", bl.Version, bl.Kind)
		if bl.Detail != "" {
			b.WriteString(": " + bl.Detail)
		}
		if len(bl.Extensions) > 0 {
			b.WriteString(" extensions: " + strings.Join(bl.Extensions, ", "))
		}
		if len(bl.BreakingChanges) > 0 {
			b.WriteString(" breaking changes: " + strings.Join(bl.BreakingChanges, "; "))
		}
		if bl.Overridable {
			b.WriteString(" (accepted with force)")
		}
	}
	return b.String()
}

// HasOverridable reports whether any blocker would be accepted with force.
func (e *UpgradePathRefusedError) HasOverridable() bool {
	for _, bl := range e.Blockers {
		if bl.Overridable {
			return true
		}
	}
	return false
}

func upgradePathRunFromAPI(p *apiclient.ClusterUpgradePathRun) *UpgradePathRun {
	out := &UpgradePathRun{
		ID: p.Id, ClusterID: p.ClusterId.String(), FromVersion: string(p.FromVersion),
		TargetVersion: string(p.TargetVersion), Timing: string(p.Timing), Force: p.Force,
		Status: p.Status, ReachedVersion: string(p.ReachedVersion),
		CancelRequested: boolDeref(p.CancelRequested), FailureReason: strDeref(p.FailureReason),
		CreatedAt: p.CreatedAt,
	}
	if p.InProgressVersion != nil {
		out.InProgressVersion = string(*p.InProgressVersion)
	}
	for _, s := range p.Steps {
		out.Steps = append(out.Steps, UpgradePathRunStep{Version: string(s.Version), State: s.State})
	}
	return out
}

// StartClusterUpgradePath takes a cluster to targetVersion one version at a
// time. The API accepts the request and runs the steps afterwards. A refusal
// is returned as *UpgradePathRefusedError.
func (c *Client) StartClusterUpgradePath(ctx context.Context, clusterID, targetVersion, timing string, force bool) (*UpgradePathRun, error) {
	body := apiclient.StartClusterUpgradePathJSONRequestBody{
		TargetVersion: apiclient.KeycloakVersion(targetVersion),
		Timing:        apiclient.ClusterUpgradePathTiming(timing),
	}
	if force {
		body.Force = &force
	}
	resp, err := c.gen.StartClusterUpgradePathWithResponse(ctx, cid(clusterID), &apiclient.StartClusterUpgradePathParams{APIVersion: c.ver()}, body)
	if err != nil {
		return nil, err
	}
	if resp.JSON202 != nil {
		return upgradePathRunFromAPI(resp.JSON202), nil
	}
	if r := resp.ApplicationproblemJSON422; r != nil {
		refused := &UpgradePathRefusedError{Detail: r.Detail}
		for _, bl := range r.Blockers {
			refused.Blockers = append(refused.Blockers, UpgradePathBlocker{
				Version: string(bl.Version), Kind: bl.Kind, Overridable: bl.Overridable, Detail: bl.Detail,
				Extensions: derefStrings(bl.Extensions), BreakingChanges: derefStrings(bl.BreakingChanges),
			})
		}
		return nil, refused
	}
	return nil, statusError(resp.HTTPResponse, resp.Body)
}

// GetClusterUpgradePathRun returns one upgrade path of a cluster.
func (c *Client) GetClusterUpgradePathRun(ctx context.Context, clusterID, pathID string) (*UpgradePathRun, error) {
	id, err := uuid.Parse(pathID)
	if err != nil {
		return nil, fmt.Errorf("invalid upgrade path id %q: %w", pathID, err)
	}
	resp, err := c.gen.GetClusterUpgradePathRunWithResponse(ctx, cid(clusterID), id, &apiclient.GetClusterUpgradePathRunParams{APIVersion: c.ver()})
	if err != nil {
		return nil, err
	}
	if resp.JSON200 == nil {
		return nil, statusError(resp.HTTPResponse, resp.Body)
	}
	return upgradePathRunFromAPI(resp.JSON200), nil
}

// ListClusterUpgradePaths returns the upgrade paths of a cluster, newest first.
func (c *Client) ListClusterUpgradePaths(ctx context.Context, clusterID string) ([]*UpgradePathRun, error) {
	resp, err := c.gen.ListClusterUpgradePathsWithResponse(ctx, cid(clusterID), &apiclient.ListClusterUpgradePathsParams{APIVersion: c.ver()})
	if err != nil {
		return nil, err
	}
	if resp.JSON200 == nil {
		return nil, statusError(resp.HTTPResponse, resp.Body)
	}
	out := make([]*UpgradePathRun, 0, len(*resp.JSON200))
	for i := range *resp.JSON200 {
		out = append(out, upgradePathRunFromAPI(&(*resp.JSON200)[i]))
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out, nil
}

// WaitForClusterUpgradePath polls a path every interval until it ends. It
// returns the path as last read together with the context error when ctx ends
// first, so a caller can still name the version the cluster reached.
func (c *Client) WaitForClusterUpgradePath(ctx context.Context, clusterID, pathID string, interval time.Duration) (*UpgradePathRun, error) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	var last *UpgradePathRun
	for {
		p, err := c.GetClusterUpgradePathRun(ctx, clusterID, pathID)
		if err != nil {
			if ctx.Err() != nil {
				return last, ctx.Err()
			}
			return last, err
		}
		last = p
		if p.Finished() {
			return p, nil
		}
		select {
		case <-ctx.Done():
			return last, ctx.Err()
		case <-ticker.C:
		}
	}
}

func derefStrings(p *[]string) []string {
	if p == nil {
		return nil
	}
	return *p
}
