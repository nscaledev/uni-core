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

// Package reservedtags lets an operator reserve tag prefixes for the holders
// of an RBAC permission. See README.md.
package reservedtags

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/spf13/pflag"

	unikornv1core "github.com/unikorn-cloud/core/pkg/apis/unikorn/v1alpha1"
	servererrors "github.com/unikorn-cloud/core/pkg/server/errors"

	"sigs.k8s.io/controller-runtime/pkg/log"
)

var (
	ErrEmptyPrefix     = errors.New("reserved tag prefix is empty")
	ErrEmptyPermission = errors.New("reserved tag prefix has no permission")
	ErrOverlap         = errors.New("reserved tag prefixes overlap")
	ErrMalformed       = errors.New("reserved tag prefix is malformed")
)

// Options maps each reserved tag prefix to the RBAC permission whose holders own it.
type Options struct {
	Prefixes map[string]string
}

func (o *Options) AddFlags(f *pflag.FlagSet) {
	f.StringToStringVar(&o.Prefixes, "reserved-tag-prefixes", nil, "Reserved tag prefixes, as prefix=permission pairs, where permission is an Identity RBAC permission (endpoint) name such as example:tags. Only callers holding the permission may write tags under the prefix. A prefix may start with *. to match any number of leading labels, including none; the longest literal wins.")
}

// Validate refuses empty or malformed entries, plain prefixes where one starts
// with another, and wildcards sharing a literal. A wildcard may overlap a plain
// prefix or a longer wildcard: match picks the most specific.
func (o *Options) Validate() error {
	for prefix, permission := range o.Prefixes {
		if prefix == "" {
			return ErrEmptyPrefix
		}

		if permission == "" {
			return fmt.Errorf("%w: %q", ErrEmptyPermission, prefix)
		}

		// Catches a space after a comma, or a prefix containing "=" that
		// pflag split early, either of which would reserve the wrong thing,
		// and a wildcard with nothing after it.
		if strings.TrimSpace(prefix) != prefix || strings.TrimSpace(permission) != permission || strings.Contains(permission, "=") || prefix == "*." {
			return fmt.Errorf("%w: %q=%q", ErrMalformed, prefix, permission)
		}

		for other := range o.Prefixes {
			if overlaps(prefix, other) {
				return fmt.Errorf("%w: %q and %q", ErrOverlap, prefix, other)
			}
		}
	}

	return nil
}

// overlaps reports whether two distinct configured prefixes leave a tag
// without a defined owner: two plain prefixes where other starts with prefix,
// or two wildcards of the same literal. A wildcard may overlap anything else.
func overlaps(prefix, other string) bool {
	literal, wildcard := strings.CutPrefix(prefix, "*.")
	otherLiteral, otherWildcard := strings.CutPrefix(other, "*.")

	if other == prefix || wildcard != otherWildcard {
		return false
	}

	if wildcard {
		return strings.EqualFold(literal, otherLiteral)
	}

	return hasPrefixFold(otherLiteral, literal)
}

// Holds reports whether the caller holds the permission for the operation being
// served, at the scope of the resource being written. It must not record a
// refusal: a false answer is a normal outcome, not a denied request.
type Holds func(permission string) bool

// OnCreate refuses, with 403, a create carrying a tag under a prefix the
// caller does not own.
func (o *Options) OnCreate(ctx context.Context, tags unikornv1core.TagList, holds Holds) error {
	for _, tag := range tags {
		prefix, permission, ok := o.match(tag.Name)
		if !ok || holds(permission) {
			continue
		}

		log.FromContext(ctx).Info("reserved tag rejected on create", "prefix", prefix, "tag", tag.Name)

		return servererrors.HTTPForbidden(fmt.Sprintf("tag %q is reserved", tag.Name))
	}

	return nil
}

// OnUpdate returns the tags to store. Under a prefix the caller owns, the
// request decides. Under one it does not own, the stored tags are kept and
// the request is ignored. The result is the accepted request tags in request
// order, then the kept stored tags in stored order.
func (o *Options) OnUpdate(ctx context.Context, stored, incoming unikornv1core.TagList, holds Holds) unikornv1core.TagList {
	if len(o.Prefixes) == 0 {
		return incoming
	}

	out := make(unikornv1core.TagList, 0, len(incoming))

	// Prefixes where a non-owner tried to add a tag or change a value.
	changed := map[string]bool{}

	for _, tag := range incoming {
		prefix, permission, ok := o.match(tag.Name)
		if !ok || holds(permission) {
			out = append(out, tag)
			continue
		}

		if !stored.Contains(tag) {
			changed[prefix] = true
		}
	}

	for _, tag := range stored {
		if _, permission, ok := o.match(tag.Name); ok && !holds(permission) {
			out = append(out, tag)
		}
	}

	for prefix := range changed {
		log.FromContext(ctx).Info("reserved tag change ignored on update", "prefix", prefix)
	}

	return out
}

// match returns the reserved prefix the tag name falls under, as configured,
// and its permission. Where several match, the longest literal wins, a plain
// prefix beats a wildcard of the same literal, and two wildcards whose
// literals are equally long tie-break on the prefix string.
func (o *Options) match(name string) (string, string, bool) {
	var bestPrefix, bestPermission string

	best := -1

	for prefix, permission := range o.Prefixes {
		literal, wildcard := strings.CutPrefix(prefix, "*.")

		if !matches(name, literal, wildcard) {
			continue
		}

		// Longest literal first, then plain over wildcard, so map order never decides.
		score := 2 * utf8.RuneCountInString(literal)
		if !wildcard {
			score++
		}

		if score > best || score == best && prefix < bestPrefix {
			best, bestPrefix, bestPermission = score, prefix, permission
		}
	}

	return bestPrefix, bestPermission, best >= 0
}

// matches reports whether name starts with literal, or, for a wildcard, with
// literal preceded by zero or more labels each ending in ".". Labels stop at
// the first "/": the part after it is the key, and skipping into it would let
// the key choose the owner.
func matches(name, literal string, wildcard bool) bool {
	for {
		if hasPrefixFold(name, literal) {
			return true
		}

		if !wildcard {
			return false
		}

		i := strings.IndexAny(name, "./")
		if i < 0 || name[i] == '/' {
			return false
		}

		name = name[i+1:]
	}
}

// hasPrefixFold is strings.HasPrefix under Unicode simple case folding, as
// strings.EqualFold does. Rune by rune, because folded runes can differ in
// byte length.
func hasPrefixFold(s, prefix string) bool {
	for prefix != "" {
		if s == "" {
			return false
		}

		pr, pn := utf8.DecodeRuneInString(prefix)
		sr, sn := utf8.DecodeRuneInString(s)

		if !strings.EqualFold(string(pr), string(sr)) {
			return false
		}

		prefix, s = prefix[pn:], s[sn:]
	}

	return true
}
