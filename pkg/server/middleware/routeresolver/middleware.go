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

package routeresolver

import (
	"context"
	"fmt"
	"net/http"

	"github.com/getkin/kin-openapi/routers"

	"github.com/unikorn-cloud/core/pkg/errors"
	"github.com/unikorn-cloud/core/pkg/openapi/helpers"
	servererrors "github.com/unikorn-cloud/core/pkg/server/errors"
)

type RouteInfo struct {
	Route      *routers.Route
	Parameters map[string]string
}

type RouteInfoKeyType int

const (
	RouteInfoKey RouteInfoKeyType = iota
)

func FromContext(ctx context.Context) (*RouteInfo, error) {
	v, ok := ctx.Value(RouteInfoKey).(*RouteInfo)
	if !ok {
		return nil, fmt.Errorf("%w: route info not in context", errors.ErrKey)
	}

	return v, nil
}

type resolvedHookKeyType int

const resolvedHookKey resolvedHookKeyType = iota

// WithResolvedHook returns a context in which Middleware calls hook with the
// route it resolves, before calling the next handler. Middleware placed before
// route resolution uses it to learn the route, and to tell when a request
// failed to resolve, because the resolver answers those requests itself.
func WithResolvedHook(ctx context.Context, hook func(*RouteInfo)) context.Context {
	return context.WithValue(ctx, resolvedHookKey, hook)
}

// RouteResolver performs the relatively costly translation from request URL to an
// OpenAPI route once and stashes it in the context for easy use by other middlewares.
type RouteResolver struct {
	schema *helpers.Schema
}

func New(schema *helpers.Schema) *RouteResolver {
	return &RouteResolver{
		schema: schema,
	}
}

type resolvedByKeyType int

const resolvedByKey resolvedByKeyType = iota

// NewContext stashes route info this resolver produced, for FromContext.
// Earlier middleware that called Resolve uses it so that Middleware does not
// resolve again; Middleware ignores route info stashed by another resolver.
func (m *RouteResolver) NewContext(ctx context.Context, info *RouteInfo) context.Context {
	ctx = context.WithValue(ctx, RouteInfoKey, info)

	return context.WithValue(ctx, resolvedByKey, m)
}

// Resolve finds the OpenAPI route for a request. A CORS preflight is resolved
// as the method it asks for, since that is the request the server would serve.
func (m *RouteResolver) Resolve(r *http.Request) (*RouteInfo, error) {
	if r.Method == http.MethodOptions {
		method := r.Header.Get("Access-Control-Request-Method")
		if method == "" {
			return nil, servererrors.OAuth2InvalidRequest("OPTIONS missing Access-Control-Request-Method header")
		}

		r = r.Clone(r.Context())
		r.Method = method
	}

	route, parameters, err := m.schema.FindRoute(r)
	if err != nil {
		return nil, err
	}

	info := &RouteInfo{
		Route:      route,
		Parameters: parameters,
	}

	return info, nil
}

func (m *RouteResolver) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		info, err := FromContext(r.Context())
		if err != nil || r.Context().Value(resolvedByKey) != m {
			info, err = m.Resolve(r)
			if err != nil {
				servererrors.HandleError(w, r, err)
				return
			}
		}

		if hook, ok := r.Context().Value(resolvedHookKey).(func(*RouteInfo)); ok {
			hook(info)
		}

		next.ServeHTTP(w, r.Clone(m.NewContext(r.Context(), info)))
	})
}
