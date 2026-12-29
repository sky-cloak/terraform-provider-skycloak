package skycloak

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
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

// isTransientReadError reports whether a failed read is worth polling again:
// the connection failed, or the API answered 429 or a 5xx. Anything else, such
// as a 401 or a 404, will not fix itself while the wait runs.
func isTransientReadError(err error) bool {
	if e, ok := AsAPIError(err); ok {
		return e.StatusCode == http.StatusTooManyRequests || e.StatusCode >= http.StatusInternalServerError
	}
	var urlErr *url.Error
	var netErr net.Error
	return errors.As(err, &urlErr) || errors.As(err, &netErr) || errors.Is(err, io.ErrUnexpectedEOF)
}

// timeoutDetail is what a timed out wait adds to its error: the last install
// read and the last failed read, so a stuck install and an unreachable API do
// not look alike.
func timeoutDetail(ext *ClusterExtension, readErr error, withVersion bool) string {
	var out string
	if ext != nil {
		out = fmt.Sprintf(" with last status %q", ext.Status)
		if withVersion {
			out += fmt.Sprintf(" and installed version %q", ext.InstalledVersion)
		}
	}
	if readErr != nil {
		out += fmt.Sprintf(" (last read failed: %v)", readErr)
	}
	return out
}

// WaitForClusterExtension polls the install until it is `active`. When
// wantVersion is not empty the install must also report it as the installed
// version, so an upgrade that has not started yet is not mistaken for a
// finished one. fromVersion is the version the wait starts from: an install
// that is active on neither fromVersion nor wantVersion ended on a version
// nobody asked for, for example because a newer one was published meanwhile,
// and the wait fails at once instead of running into the timeout. So does an
// install that was seen `installing` and is then active on fromVersion again:
// the operation ended without the upgrade. Before that, active on fromVersion
// only means the upgrade has not started yet. A `failed`
// install returns the install together with an error. A read that fails
// because of the network, or with a 429 or a 5xx, is polled again. The last
// install read is returned with a timeout or cancellation error, so the caller
// can keep it in state.
func (c *Client) WaitForClusterExtension(ctx context.Context, clusterID, extensionID, wantVersion, fromVersion string) (ext *ClusterExtension, err error) {
	ticker := time.NewTicker(ClusterExtensionPollInterval)
	defer ticker.Stop()

	var lastReadErr error
	sawInstalling := false
	defer func() {
		if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == context.DeadlineExceeded && (ext != nil || lastReadErr != nil) {
			err = fmt.Errorf("extension %s on cluster %s timed out%s: %w", extensionID, clusterID, timeoutDetail(ext, lastReadErr, true), err)
		}
	}()

	for {
		current, getErr := c.GetClusterExtension(ctx, clusterID, extensionID)
		switch {
		case getErr == nil:
			lastReadErr = nil
			ext = current
			switch current.Status {
			case ClusterExtensionActive:
				if wantVersion == "" || current.InstalledVersion == wantVersion {
					return ext, nil
				}
				if fromVersion != "" && current.InstalledVersion != fromVersion {
					return ext, fmt.Errorf("extension %s on cluster %s is active on version %q, not the requested %q or the previous %q; another version was installed meanwhile",
						extensionID, clusterID, current.InstalledVersion, wantVersion, fromVersion)
				}
				if fromVersion != "" && sawInstalling {
					return ext, fmt.Errorf("extension %s on cluster %s is active again on the previous version %q after an operation, not on the requested %q",
						extensionID, clusterID, fromVersion, wantVersion)
				}
			case ClusterExtensionInstalling:
				sawInstalling = true
			case ClusterExtensionFailed:
				return ext, fmt.Errorf("extension %s on cluster %s failed (installed version %q)", extensionID, clusterID, current.InstalledVersion)
			case ClusterExtensionRemoving:
				return ext, fmt.Errorf("extension %s on cluster %s is being removed", extensionID, clusterID)
			}
		case ctx.Err() == nil && isTransientReadError(getErr):
			lastReadErr = getErr
		default:
			return ext, getErr
		}
		select {
		case <-ctx.Done():
			return ext, ctx.Err()
		case <-ticker.C:
		}
	}
}

// WaitForClusterExtensionGone polls until the install no longer exists. A read
// that fails because of the network, or with a 429 or a 5xx, is polled again.
func (c *Client) WaitForClusterExtensionGone(ctx context.Context, clusterID, extensionID string) (err error) {
	ticker := time.NewTicker(ClusterExtensionPollInterval)
	defer ticker.Stop()

	var last *ClusterExtension
	var lastReadErr error
	defer func() {
		if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == context.DeadlineExceeded && (last != nil || lastReadErr != nil) {
			err = fmt.Errorf("extension %s on cluster %s was still installed after the timeout,%s: %w", extensionID, clusterID, timeoutDetail(last, lastReadErr, false), err)
		}
	}()

	for {
		current, getErr := c.GetClusterExtension(ctx, clusterID, extensionID)
		switch {
		case getErr == nil:
			lastReadErr = nil
			last = current
			if current.Status == ClusterExtensionFailed {
				return fmt.Errorf("extension %s on cluster %s failed while it was being removed", extensionID, clusterID)
			}
		case IsNotFound(getErr):
			return nil
		case ctx.Err() == nil && isTransientReadError(getErr):
			lastReadErr = getErr
		default:
			return getErr
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

// WaitForClusterAvailable polls the cluster until it is `available`. A change to
// an extension restarts the cluster, and the install can report a new version
// while that restart is still running. A cluster that is failed, stopped or
// deleting ends the wait with an error. A degraded cluster is polled again, since
// it can read as degraded for a moment during a restart. So is a read that fails
// because of the network, or with a 429 or a 5xx.
func (c *Client) WaitForClusterAvailable(ctx context.Context, clusterID string) (err error) {
	ticker := time.NewTicker(ClusterExtensionPollInterval)
	defer ticker.Stop()

	var lastStatus string
	var lastReadErr error
	defer func() {
		if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == context.DeadlineExceeded {
			var detail string
			if lastStatus != "" {
				detail = fmt.Sprintf(" with last status %q", lastStatus)
			}
			if lastReadErr != nil {
				detail += fmt.Sprintf(" (last read failed: %v)", lastReadErr)
			}
			err = fmt.Errorf("cluster %s was not available before the timeout%s: %w", clusterID, detail, err)
		}
	}()

	for {
		current, getErr := c.GetCluster(ctx, clusterID)
		switch {
		case getErr == nil:
			lastReadErr = nil
			lastStatus = current.Status
			switch current.Status {
			case "available":
				return nil
			case "failed", "stopped", "deleting":
				return fmt.Errorf("cluster %s is %s", clusterID, current.Status)
			}
		case ctx.Err() == nil && isTransientReadError(getErr):
			lastReadErr = getErr
		default:
			return getErr
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}
