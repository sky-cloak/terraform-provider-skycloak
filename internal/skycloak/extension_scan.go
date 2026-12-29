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

// ExtensionScanPollInterval is how often WaitForExtensionScan re-reads the
// extension. Tests may shorten it.
var ExtensionScanPollInterval = 5 * time.Second

// Malware scan results reported for a custom extension.
const (
	extensionScanReady    = "ready"
	extensionScanRejected = "rejected"
	extensionScanFailed   = "failed"
)

// ErrExtensionSuperseded is returned by WaitForExtensionScan when another
// publish replaced the JAR the wait was started for.
var ErrExtensionSuperseded = errors.New("the extension was replaced by another publish before its scan ended")

// WaitForExtensionScan polls the extension that an upload or a publish
// returned (written) until the scan of that JAR is "ready".
//
// The API reports one scan status per extension, not per upload, so every read
// must still show the JAR that was written: the same version, file size and
// file name. When another publish replaces it, the status read from then on
// belongs to the other JAR, and the wait ends with ErrExtensionSuperseded.
//
// A "rejected" or "failed" scan ends the wait with an error naming the scan
// message. A read that fails on the network, or with a 429 or a 5xx, is
// retried until the context ends; any other failed read, such as a 401 or a
// 404, ends the wait at once. The extension last read is returned with any
// error. On timeout the error names the last status and the last failed read.
func (c *Client) WaitForExtensionScan(ctx context.Context, written *ExtensionInfo) (*ExtensionInfo, error) {
	ticker := time.NewTicker(ExtensionScanPollInterval)
	defer ticker.Stop()
	lastStatus := "none"
	var last *ExtensionInfo
	var lastReadErr error
	for {
		ext, err := c.GetExtension(ctx, written.ID)
		if err != nil {
			// The wait's own context decides whether it ended: an HTTP timeout
			// also reads as a deadline error. A read the deadline cut short says
			// nothing about the API, so the last real failure is reported.
			if ctx.Err() != nil {
				return last, scanTimeoutError(ctx, written.ID, lastStatus, lastReadErr)
			}
			if !isTransientScanReadError(err) {
				return last, err
			}
			lastReadErr = err
		} else {
			last, lastReadErr = ext, nil
			if !sameExtensionJar(written, ext) {
				return ext, fmt.Errorf("%w: the scan was for version %s (%d bytes, %q), the active JAR is now version %s (%d bytes, %q)",
					ErrExtensionSuperseded, written.Version, written.FileSizeBytes, written.OriginalJarName, ext.Version, ext.FileSizeBytes, ext.OriginalJarName)
			}
			if ext.ScanStatus != "" {
				lastStatus = ext.ScanStatus
			}
			switch ext.ScanStatus {
			case extensionScanReady:
				return ext, nil
			case extensionScanRejected, extensionScanFailed:
				msg := ""
				if ext.ScanMessage != "" {
					msg = ": " + ext.ScanMessage
				}
				return ext, fmt.Errorf("the scan of extension %s ended with status %s%s", written.ID, ext.ScanStatus, msg)
			}
		}
		select {
		case <-ctx.Done():
			return last, scanTimeoutError(ctx, written.ID, lastStatus, lastReadErr)
		case <-ticker.C:
		}
	}
}

// sameExtensionJar reports whether read still shows the JAR that was written.
// Both sides come from the API, so a field the API does not change on publish
// compares equal and only narrows the check. The size and file name are
// compared only when the write response carried them, so a response that
// leaves them out cannot fail every wait.
//
// Every publish archives the active version into previous_versions, so the
// history tells a later publish apart even when it has the same version, size
// and file name: the list grows by one, or, if the API caps its length, its
// newest entry changes.
func sameExtensionJar(written, read *ExtensionInfo) bool {
	return read.Version == written.Version &&
		(written.FileSizeBytes == 0 || read.FileSizeBytes == written.FileSizeBytes) &&
		(written.OriginalJarName == "" || read.OriginalJarName == written.OriginalJarName) &&
		len(read.PreviousVersions) == len(written.PreviousVersions) &&
		newestPrevious(read) == newestPrevious(written)
}

// newestPrevious is the most recently archived version, or the zero value when
// none was archived. The API lists previous versions oldest first.
func newestPrevious(e *ExtensionInfo) ExtensionVersion {
	if len(e.PreviousVersions) == 0 {
		return ExtensionVersion{}
	}
	return e.PreviousVersions[len(e.PreviousVersions)-1]
}

func scanTimeoutError(ctx context.Context, extensionID, lastStatus string, readErr error) error {
	detail := ""
	if readErr != nil {
		detail = fmt.Sprintf(", last read failed: %v", readErr)
	}
	return fmt.Errorf("timed out waiting for the scan of extension %s (last status: %s%s): %w", extensionID, lastStatus, detail, ctx.Err())
}

// isTransientScanReadError reports whether a failed read is worth polling
// again: the connection failed, or the API answered 429 or a 5xx. Anything
// else, such as a 401 or a 404, will not fix itself while the wait runs.
func isTransientScanReadError(err error) bool {
	if e, ok := AsAPIError(err); ok {
		return e.StatusCode == http.StatusTooManyRequests || e.StatusCode >= http.StatusInternalServerError
	}
	var urlErr *url.Error
	var netErr net.Error
	return errors.As(err, &urlErr) || errors.As(err, &netErr) || errors.Is(err, io.ErrUnexpectedEOF)
}
