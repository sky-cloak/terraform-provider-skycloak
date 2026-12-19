package provider

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers"
	"github.com/getkin/kin-openapi/routers/legacy"
)

var (
	apiSpecOnce   sync.Once
	apiSpecRouter routers.Router
	apiSpecErr    error
)

// loadAPISpec reads the OpenAPI document the client is generated from, once.
func loadAPISpec(t *testing.T) routers.Router {
	t.Helper()
	apiSpecOnce.Do(func() {
		doc, err := openapi3.NewLoader().LoadFromFile("../apiclient/openapi.yaml")
		if err != nil {
			apiSpecErr = err
			return
		}
		// Requests go to a test server, not to the document's server URL.
		doc.Servers = nil
		apiSpecRouter, apiSpecErr = legacy.NewRouter(doc)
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
func validateAgainstAPISpec(t *testing.T, next http.Handler) http.Handler {
	t.Helper()
	router := loadAPISpec(t)
	opts := &openapi3filter.Options{AuthenticationFunc: openapi3filter.NoopAuthenticationFunc}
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
