package skycloak

import (
	"context"
	"fmt"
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

// WaitForExtensionScan polls an extension until its scan is "ready". It
// returns the extension together with an error when the scan is "rejected" or
// "failed", naming the scan message. Any other status, including no status,
// keeps polling until the context ends; the error then names the last status
// seen.
func (c *Client) WaitForExtensionScan(ctx context.Context, extensionID string) (*ExtensionInfo, error) {
	ticker := time.NewTicker(ExtensionScanPollInterval)
	defer ticker.Stop()
	lastStatus := "none"
	var last *ExtensionInfo
	for {
		ext, err := c.GetExtension(ctx, extensionID)
		if err != nil {
			if ctx.Err() != nil {
				return last, fmt.Errorf("timed out waiting for the scan of extension %s (last status: %s): %w", extensionID, lastStatus, ctx.Err())
			}
			return last, err
		}
		last = ext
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
			return ext, fmt.Errorf("the scan of extension %s ended with status %s%s", extensionID, ext.ScanStatus, msg)
		}
		select {
		case <-ctx.Done():
			return last, fmt.Errorf("timed out waiting for the scan of extension %s (last status: %s): %w", extensionID, lastStatus, ctx.Err())
		case <-ticker.C:
		}
	}
}
