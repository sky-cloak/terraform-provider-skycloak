package skycloak

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/sky-cloak/terraform-provider-skycloak/internal/platformclient"
)

// DefaultPlatformEndpoint is the server address in the Platform API spec.
const DefaultPlatformEndpoint = "https://api.skycloak.io"

// PlatformClient wraps the generated Platform API client. It carries the same
// retry transport, timeout and User-Agent as Client and authenticates with a
// Platform API key sent as a bearer token.
type PlatformClient struct {
	gen *platformclient.ClientWithResponses
}

// NewPlatform builds a PlatformClient. endpoint defaults to
// DefaultPlatformEndpoint when empty; a value that is not an absolute http or
// https URL is an error.
func NewPlatform(endpoint, apiKey string, opts ...Option) (*PlatformClient, error) {
	if endpoint == "" {
		endpoint = DefaultPlatformEndpoint
	}
	u, err := url.Parse(endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("invalid platform endpoint %q: want an absolute http or https URL", endpoint)
	}

	cfg := &config{httpClient: &http.Client{Timeout: 30 * time.Second}, userAgent: "skycloak-go/dev"}
	for _, o := range opts {
		o(cfg)
	}
	cfg.httpClient.Transport = &retryTransport{base: cfg.httpClient.Transport, maxRetries: 4}

	editor := func(_ context.Context, req *http.Request) error {
		req.Header.Set("Authorization", "Bearer "+apiKey)
		req.Header.Set("Accept", "application/json")
		if cfg.userAgent != "" {
			req.Header.Set("User-Agent", cfg.userAgent)
		}
		return nil
	}

	gen, err := platformclient.NewClientWithResponses(endpoint,
		platformclient.WithHTTPClient(cfg.httpClient),
		platformclient.WithRequestEditorFn(editor),
	)
	if err != nil {
		return nil, fmt.Errorf("invalid platform endpoint %q: %w", endpoint, err)
	}
	return &PlatformClient{gen: gen}, nil
}

// API returns the generated Platform API client for the calls the facade does
// not wrap.
func (c *PlatformClient) API() *platformclient.ClientWithResponses { return c.gen }
