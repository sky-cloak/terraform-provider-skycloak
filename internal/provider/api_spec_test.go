package provider

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers"
	"github.com/getkin/kin-openapi/routers/legacy"

	"github.com/sky-cloak/terraform-provider-skycloak/internal/skycloak"
)

var (
	apiSpecOnce   sync.Once
	apiSpecRouter routers.Router
	apiSpecErr    error
)

// loadAPISpec reads the OpenAPI document the client is generated from, once.
func loadAPISpec(t testing.TB) routers.Router {
	t.Helper()
	apiSpecOnce.Do(func() {
		doc, err := openapi3.NewLoader().LoadFromFile("../apiclient/openapi.yaml")
		if err != nil {
			apiSpecErr = err
			return
		}
		// Requests go to a test server, not to the document's server URL.
		doc.Servers = nil
		// The document puts these next to some $ref entries, which OpenAPI 3.0
		// leaves undefined; the client generator accepts them.
		apiSpecRouter, apiSpecErr = legacy.NewRouter(doc, openapi3.AllowExtraSiblingFields("default", "description"))
	})
	if apiSpecErr != nil {
		t.Fatalf("load the API spec: %v", apiSpecErr)
	}
	return apiSpecRouter
}

// validateAgainstAPISpec wraps a fake API so that every request the provider
// sends and every response the fake gives is checked against the API spec the
// client is generated from. A fake that drifts from the spec fails the test
// that uses it, instead of proving behaviour the real API never shows.
func validateAgainstAPISpec(t testing.TB, next http.Handler) http.Handler {
	t.Helper()
	router := loadAPISpec(t)
	// IncludeResponseStatus fails a response whose status the spec does not
	// declare for the operation, instead of accepting it unchecked.
	opts := &openapi3filter.Options{AuthenticationFunc: openapi3filter.NoopAuthenticationFunc, IncludeResponseStatus: true}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read the request body: %v", err)
		}
		route, params, err := router.FindRoute(r)
		if err != nil {
			t.Errorf("%s %s is not in the API spec: %v", r.Method, r.URL.Path, err)
			r.Body = io.NopCloser(bytes.NewReader(body))
			next.ServeHTTP(w, r)
			return
		}
		in := &openapi3filter.RequestValidationInput{Request: r, PathParams: params, Route: route, Options: opts}
		r.Body = io.NopCloser(bytes.NewReader(body))
		if err := openapi3filter.ValidateRequest(r.Context(), in); err != nil {
			t.Errorf("%s %s does not match the API spec: %v", r.Method, r.URL.Path, err)
		}
		r.Body = io.NopCloser(bytes.NewReader(body))

		rec := httptest.NewRecorder()
		next.ServeHTTP(rec, r)
		res := rec.Result()
		respBody := rec.Body.Bytes()
		out := &openapi3filter.ResponseValidationInput{RequestValidationInput: in, Status: res.StatusCode, Header: res.Header, Options: opts}
		out.SetBodyBytes(respBody)
		if err := openapi3filter.ValidateResponse(r.Context(), out); err != nil {
			t.Errorf("the %d answer to %s %s does not match the API spec: %v", res.StatusCode, r.Method, r.URL.Path, err)
		}
		for k, v := range res.Header {
			w.Header()[k] = v
		}
		w.WriteHeader(res.StatusCode)
		_, _ = w.Write(respBody)
	})
}

// recordingTB keeps the errors a check reports instead of failing the test.
type recordingTB struct {
	testing.TB
	mu     sync.Mutex
	errors []string
}

func (r *recordingTB) Errorf(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.errors = append(r.errors, fmt.Sprintf(format, args...))
}

// TestAPISpecValidationRejectsUndeclaredStatus answers a call with a status
// its operation does not declare. The check must report it, so a fake cannot
// prove behaviour on a status the real API never sends.
func TestAPISpecValidationRejectsUndeclaredStatus(t *testing.T) {
	rec := &recordingTB{TB: t}
	srv := httptest.NewServer(validateAgainstAPISpec(rec, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusTeapot)
		_, _ = w.Write([]byte(`{"type":"about:blank","title":"Teapot","status":418,"detail":"teapot"}`))
	})))
	defer srv.Close()

	req, err := http.NewRequest(http.MethodGet, srv.URL+"/clusters/"+testExtClusterID+"/extensions", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("API-Version", skycloak.DefaultAPIVersion)
	req.Header.Set("API-Key", "unused")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()

	rec.mu.Lock()
	defer rec.mu.Unlock()
	if len(rec.errors) != 1 || !strings.Contains(rec.errors[0], "the 418 answer") {
		t.Fatalf("errors = %q, want one error for the undeclared 418", rec.errors)
	}
}
