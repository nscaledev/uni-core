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

package routeresolver_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/routers"
	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/unikorn-cloud/core/pkg/openapi/helpers"
	"github.com/unikorn-cloud/core/pkg/server/middleware/routeresolver"
)

const schema = `
openapi: 3.0.3
info:
  title: routeresolver test
  version: 1.0.0
paths:
  /api/v1/things:
    get:
      responses:
        '200': {}
`

const (
	thingsPath = "/api/v1/things"
	thingsURL  = "http://example.com" + thingsPath
)

func newSchema(t *testing.T) *helpers.Schema {
	t.Helper()

	document, err := openapi3.NewLoader().LoadFromData([]byte(schema))
	require.NoError(t, err)

	spec, err := helpers.NewSchema(func() (*openapi3.T, error) { return document, nil })
	require.NoError(t, err)

	return spec
}

// stashing returns middleware that stashes info as resolved by owner, and
// records what the hook is later told.
func stashing(owner *routeresolver.RouteResolver, info *routeresolver.RouteInfo, hooked **routeresolver.RouteInfo) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := routeresolver.WithResolvedHook(r.Context(), func(info *routeresolver.RouteInfo) { *hooked = info })
			next.ServeHTTP(w, r.WithContext(owner.NewContext(ctx, info)))
		})
	}
}

// TestReusesOwnResolvedRoute checks that route info this resolver stashed
// earlier is passed on to the hook and the handler as is: resolving again
// would produce a different RouteInfo.
func TestReusesOwnResolvedRoute(t *testing.T) {
	t.Parallel()

	resolver := routeresolver.New(newSchema(t))
	resolved := &routeresolver.RouteInfo{Route: &routers.Route{Path: "/stashed"}}

	var hooked, handled *routeresolver.RouteInfo

	router := chi.NewRouter()
	router.Use(stashing(resolver, resolved, &hooked))
	router.Use(resolver.Middleware)
	router.Get(thingsPath, func(w http.ResponseWriter, r *http.Request) {
		info, err := routeresolver.FromContext(r.Context())
		require.NoError(t, err)

		handled = info

		w.WriteHeader(http.StatusOK)
	})

	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, thingsURL, nil))

	assert.Equal(t, http.StatusOK, w.Code)
	assert.Same(t, resolved, hooked)
	assert.Same(t, resolved, handled)
}

// TestIgnoresOtherResolversRoute checks that route info stashed by a
// different resolver is not reused: the request is resolved afresh, and the
// handler sees this resolver's own result.
func TestIgnoresOtherResolversRoute(t *testing.T) {
	t.Parallel()

	resolver := routeresolver.New(newSchema(t))
	other := routeresolver.New(newSchema(t))
	resolved := &routeresolver.RouteInfo{Route: &routers.Route{Path: "/stashed"}}

	var hooked, handled *routeresolver.RouteInfo

	router := chi.NewRouter()
	router.Use(stashing(other, resolved, &hooked))
	router.Use(resolver.Middleware)
	router.Get(thingsPath, func(w http.ResponseWriter, r *http.Request) {
		info, err := routeresolver.FromContext(r.Context())
		require.NoError(t, err)

		handled = info

		w.WriteHeader(http.StatusOK)
	})

	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, thingsURL, nil))

	assert.Equal(t, http.StatusOK, w.Code)
	assert.NotSame(t, resolved, hooked)
	assert.Same(t, hooked, handled)
	assert.Equal(t, thingsPath, handled.Route.Path)
}
