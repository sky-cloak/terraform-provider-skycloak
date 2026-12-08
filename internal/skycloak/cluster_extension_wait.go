package skycloak

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"
)

// Cluster extension installation states reported by the API.
const (
	ClusterExtensionInstalling = "installing"
	ClusterExtensionActive     = "active"
	ClusterExtensionFailed     = "failed"
	ClusterExtensionRemoving   = "removing"
)

// ClusterExtensionPollInterval is how often an extension install is checked. Tests may shorten it.
var ClusterExtensionPollInterval = 10 * time.Second

// IsConflict reports whether err is a 409 from the API.
func IsConflict(err error) bool {
	var e *APIError
	return errors.As(err, &e) && e.StatusCode == http.StatusConflict
}

// WaitForClusterExtension polls the install until it is `active`. When
// wantVersion is not empty the install must also report it as the installed
// version, so an upgrade that has not started yet is not mistaken for a
// finished one. A `failed` install returns the install together with an error.
// The last install read is returned with a timeout or cancellation error, so
// the caller can keep it in state.
func (c *Client) WaitForClusterExtension(ctx context.Context, clusterID, extensionID, wantVersion string) (ext *ClusterExtension, err error) {
	ticker := time.NewTicker(ClusterExtensionPollInterval)
	defer ticker.Stop()

	defer func() {
		if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == context.DeadlineExceeded && ext != nil {
			err = fmt.Errorf("extension %s on cluster %s timed out with last status %q and installed version %q: %w",
				extensionID, clusterID, ext.Status, ext.InstalledVersion, err)
		}
	}()

	for {
		current, getErr := c.GetClusterExtension(ctx, clusterID, extensionID)
		if getErr != nil {
			return ext, getErr
		}
		ext = current
		switch current.Status {
		case ClusterExtensionActive:
			if wantVersion == "" || current.InstalledVersion == wantVersion {
				return ext, nil
			}
		case ClusterExtensionFailed:
			return ext, fmt.Errorf("extension %s on cluster %s failed (installed version %q)", extensionID, clusterID, current.InstalledVersion)
		case ClusterExtensionRemoving:
			return ext, fmt.Errorf("extension %s on cluster %s is being removed", extensionID, clusterID)
		}
		select {
		case <-ctx.Done():
			return ext, ctx.Err()
		case <-ticker.C:
		}
	}
}

// WaitForClusterExtensionGone polls until the install no longer exists.
func (c *Client) WaitForClusterExtensionGone(ctx context.Context, clusterID, extensionID string) (err error) {
	ticker := time.NewTicker(ClusterExtensionPollInterval)
	defer ticker.Stop()

	var lastStatus string
	defer func() {
		if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == context.DeadlineExceeded && lastStatus != "" {
			err = fmt.Errorf("extension %s on cluster %s was still installed after the timeout, with last status %q: %w",
				extensionID, clusterID, lastStatus, err)
		}
	}()

	for {
		current, getErr := c.GetClusterExtension(ctx, clusterID, extensionID)
		if getErr != nil {
			if IsNotFound(getErr) {
				return nil
			}
			return getErr
		}
		lastStatus = current.Status
		if current.Status == ClusterExtensionFailed {
			return fmt.Errorf("extension %s on cluster %s failed while it was being removed", extensionID, clusterID)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}
