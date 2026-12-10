/*
Copyright 2026 Nscale.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package opentelemetry_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	semconv "go.opentelemetry.io/otel/semconv/v1.22.0"
	"go.opentelemetry.io/otel/trace"

	"github.com/unikorn-cloud/core/pkg/openapi/helpers"
	"github.com/unikorn-cloud/core/pkg/server/middleware/opentelemetry"
	"github.com/unikorn-cloud/core/pkg/server/middleware/routeresolver"
)

const schema = `
openapi: 3.0.3
info:
  title: opentelemetry test
  version: 1.0.0
paths:
  /api/v1/projects/{projectID}:
    parameters:
    - name: projectID
      in: path
      required: true
      schema:
        type: string
    get:
      responses:
        '200': {}
`

const (
	projectRoute = "/api/v1/projects/{projectID}"
	projectPath  = "/api/v1/projects/first"

	// A W3C traceparent header; the trace ID is its second field.
	incomingTraceParent = "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01"
	incomingTraceID     = "0af7651916cd43dd8448eb211c80319c"
)

// TestTracesResolvedRoutesOnly checks that a span is started for requests that
// resolve to a route in the schema, including CORS preflights for one, and for
// nothing else; that a span continues the trace a request arrives with; and
// that a rejected request's error carries no trace ID; and that a span is
// named after the method and route template, with the path as an attribute.
// The tracer provider and
// propagator are global, so this must stay the only test in the package that
// sets them.
func TestTracesResolvedRoutesOnly(t *testing.T) {
	t.Parallel()

	recorder := tracetest.NewSpanRecorder()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder)))
	otel.SetTextMapPropagator(propagation.TraceContext{})

	document, err := openapi3.NewLoader().LoadFromData([]byte(schema))
	require.NoError(t, err)

	spec, err := helpers.NewSchema(func() (*openapi3.T, error) { return document, nil })
	require.NoError(t, err)

	resolver := routeresolver.New(spec)

	var traceIDsInHandler []string

	router := chi.NewRouter()
	router.Use(opentelemetry.New("test", "v0", resolver).Middleware)
	router.Use(resolver.Middleware)
	router.Get(projectRoute, func(w http.ResponseWriter, r *http.Request) {
		traceIDsInHandler = append(traceIDsInHandler, trace.SpanContextFromContext(r.Context()).TraceID().String())

		w.WriteHeader(http.StatusServiceUnavailable)
	})

	requests := []struct {
		method    string
		path      string
		preflight string
		status    int
	}{
		{http.MethodGet, projectPath, "", http.StatusServiceUnavailable},
		{http.MethodGet, "/missing", "", http.StatusNotFound},
		{http.MethodDelete, projectPath, "", http.StatusNotFound},
		{http.MethodOptions, projectPath, http.MethodGet, http.StatusMethodNotAllowed},
		{http.MethodOptions, projectPath, "", http.StatusBadRequest},
	}

	for _, request := range requests {
		r := httptest.NewRequestWithContext(t.Context(), request.method, "http://example.com"+request.path, nil)
		r.Header.Set("Traceparent", incomingTraceParent)

		if request.preflight != "" {
			r.Header.Set("Access-Control-Request-Method", request.preflight)
		}

		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		assert.Equal(t, request.status, w.Code, request.method+" "+request.path)

		if request.status >= http.StatusBadRequest && request.status != http.StatusMethodNotAllowed {
			assert.NotContains(t, w.Body.String(), "trace_id", request.method+" "+request.path)
		}
	}

	assert.Equal(t, []string{incomingTraceID}, traceIDsInHandler)

	ended := recorder.Ended()
	names := make([]string, 0, len(ended))

	for _, span := range ended {
		assert.Equal(t, trace.SpanKindServer, span.SpanKind())
		assert.Contains(t, span.Attributes(), semconv.HTTPRoute(projectRoute))
		assert.Contains(t, span.Attributes(), semconv.URLPath(projectPath))

		names = append(names, span.Name())
	}

	assert.Equal(t, []string{"GET " + projectRoute, "OPTIONS " + projectRoute}, names)
}
