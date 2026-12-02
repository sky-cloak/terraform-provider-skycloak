package skycloak

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/sky-cloak/terraform-provider-skycloak/internal/platformclient"
)

// DefaultPlatformEndpoint is the server address in the Platform API spec.
const DefaultPlatformEndpoint = "https://api.skycloak.io"

// PlatformClient wraps the generated Platform API client. It carries the same
// retry transport, timeout and User-Agent as Client and authenticates with a
// Platform API key sent as a bearer token.
type PlatformClient struct {
	gen       *platformclient.ClientWithResponses
	workspace workspaceCache
}

// NewPlatform builds a PlatformClient. endpoint defaults to
// DefaultPlatformEndpoint when empty and must be an absolute HTTPS URL.
func NewPlatform(endpoint, apiKey string, opts ...Option) (*PlatformClient, error) {
	if endpoint == "" {
		endpoint = DefaultPlatformEndpoint
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" {
		return nil, fmt.Errorf("invalid platform endpoint: want an absolute HTTPS URL")
	}

	// The generated client expects a base URL ending in a slash.
	if !strings.HasSuffix(u.EscapedPath(), "/") {
		u.Path += "/"
		if u.RawPath != "" {
			u.RawPath += "/"
		}
	}
	u.RawQuery, u.Fragment, u.RawFragment = "", "", ""
	u.ForceQuery = false

	cfg := &config{httpClient: &http.Client{Timeout: 30 * time.Second}, userAgent: "skycloak-go/dev"}
	for _, o := range opts {
		o(cfg)
	}
	httpClient := *cfg.httpClient
	httpClient.Transport = &retryTransport{base: httpClient.Transport, maxRetries: 4}
	checkRedirect := httpClient.CheckRedirect
	httpClient.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if req.URL.Scheme != "https" {
			return fmt.Errorf("platform API redirects must use HTTPS")
		}
		if checkRedirect != nil {
			return checkRedirect(req, via)
		}
		if len(via) >= 10 {
			return fmt.Errorf("stopped after 10 redirects")
		}
		return nil
	}

	editor := func(_ context.Context, req *http.Request) error {
		req.Header.Set("Authorization", "Bearer "+apiKey)
		req.Header.Set("Accept", "application/json")
		if cfg.userAgent != "" {
			req.Header.Set("User-Agent", cfg.userAgent)
		}
		return nil
	}

	gen, err := platformclient.NewClientWithResponses(u.String(),
		platformclient.WithHTTPClient(&httpClient),
		platformclient.WithRequestEditorFn(editor),
	)
	if err != nil {
		return nil, fmt.Errorf("invalid platform endpoint: %w", err)
	}
	return &PlatformClient{gen: gen}, nil
}

// API returns the generated Platform API client for the calls the facade does
// not wrap.
func (c *PlatformClient) API() *platformclient.ClientWithResponses { return c.gen }
