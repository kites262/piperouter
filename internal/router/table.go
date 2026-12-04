// Package router implements the PipeRouter route table: top-to-bottom
// ordered first-match evaluation on exact inbound listen + path-segment
// boundary prefix (or exact path), and escaped-path rewrite. Static routes
// serve a single local file and do not participate in URL rewrite.
package router

import (
	"fmt"
	"net/url"
	"sort"
	"strings"

	"github.com/kites262/piperouter/internal/config"
	"github.com/kites262/piperouter/internal/overwrite"
)

// Route is one compiled listen+prefix→backend mapping.
//
// For Type == config.RouteTypeProxy, Target is non-nil and TransportName
// names the egress pool entry. For Type == config.RouteTypeStatic, File is
// the absolute path of the single file to serve and Target is nil.
//
// PrefixSlash and TargetBase are precomputed in BuildTable so the request
// hot path never concatenates or trims those strings per match/rewrite.
type Route struct {
	Name                string
	Type                string // config.RouteTypeProxy | config.RouteTypeStatic
	Listen              string // canonical: "*" or lowercase host[:port]
	Prefix              string // validated: "/" or no trailing slash
	PrefixSlash         string // Prefix + "/"; empty for Exact or root "/"
	Exact               bool   // match only path == Prefix (config "match: exact")
	Target              *url.URL
	TargetBase          string // Target.EscapedPath() with trailing "/" trimmed; proxy only
	File                string // absolute path; static only
	StripPrefix         bool
	StripForwardHeaders bool
	TransportName       string
	Overwrite           *overwrite.Plan
}

// IsStatic reports whether this route serves a local file.
func (r *Route) IsStatic() bool { return r != nil && r.Type == config.RouteTypeStatic }

// Table is an immutable set of enabled routes evaluated strictly in
// configuration order (top-to-bottom, first match wins). Build a new Table
// on every config swap; never mutate one.
type Table struct {
	ordered []*Route // enabled routes in exact configuration order, for MatchHost
	byName  []*Route // sorted by name, for Routes
}

// BuildTable compiles the enabled routes of a validated configuration,
// preserving their declaration order for top-to-bottom matching.
// Disabled routes are skipped. The input is assumed to be pre-validated;
// an unparsable proxy target is a programming error and returns an error.
//
// baseDir is the configuration file's directory (config.ConfigBaseDir).
// Static targets are resolved to an absolute path here exactly once per
// config swap and stored on Route.File — the request hot path never joins
// or Abs's paths. Pass "" only when all static targets are already absolute.
func BuildTable(routes []config.RouteConfig, baseDir string) (*Table, error) {
	t := &Table{}
	for _, rc := range routes {
		if !rc.IsEnabled() {
			continue
		}
		listen := rc.EffectiveListen()
		if listen == "" {
			return nil, fmt.Errorf("route %q: listen is required", rc.Name)
		}
		r := &Route{
			Name:                rc.Name,
			Type:                rc.EffectiveType(),
			Listen:              listen,
			Prefix:              rc.Prefix,
			Exact:               rc.MatchesExactly(),
			StripPrefix:         rc.StripsPrefix(),
			StripForwardHeaders: rc.StripsForwardHeaders(),
			TransportName:       rc.TransportName(),
		}
		// PrefixSlash is only used by prefix (non-exact, non-root) Match.
		if !r.Exact && r.Prefix != "/" {
			r.PrefixSlash = r.Prefix + "/"
		}
		switch r.Type {
		case config.RouteTypeStatic:
			if rc.Static == nil {
				return nil, fmt.Errorf("route %q: missing static options", rc.Name)
			}
			// Resolve once at build time; serveStatic only reads r.File.
			abs, err := config.ResolveStaticFilePath(rc.Static.File, baseDir)
			if err != nil {
				return nil, fmt.Errorf("route %q: %w", rc.Name, err)
			}
			r.File = abs
		default:
			if rc.Proxy == nil {
				return nil, fmt.Errorf("route %q: missing proxy options", rc.Name)
			}
			target, err := url.Parse(rc.Proxy.Target)
			if err != nil {
				return nil, fmt.Errorf("route %q: invalid target: %w", rc.Name, err)
			}
			r.Target = target
			r.TargetBase = strings.TrimSuffix(target.EscapedPath(), "/")
		}
		t.ordered = append(t.ordered, r)
		t.byName = append(t.byName, r)
	}
	sort.Slice(t.byName, func(i, j int) bool {
		return t.byName[i].Name < t.byName[j].Name
	})
	return t, nil
}

// Match returns the first enabled route matching an empty-Host request on
// escapedPath (so only listen == "*" routes match), or nil if none matches.
// Prefer MatchHost when an inbound Host header is available.
func (t *Table) Match(escapedPath string) *Route {
	route, _ := t.MatchHost("", escapedPath)
	return route
}

// MatchHost resolves an inbound request with Host header reqHost and
// r.URL.EscapedPath() escapedPath, returning the first enabled Route in
// configuration order whose Listen and Prefix/Match conditions both hold,
// together with the computed canonical listen value for the request
// (normalized inbound host[:port], or "*" when reqHost is empty).
//
// Matching rules (evaluated strictly top-to-bottom; first match wins):
//  1. Listen condition:
//     - route.Listen == "*" matches any inbound Host;
//     - otherwise route.Listen must equal the normalized inbound Host
//       EXACTLY (e.g. "r8.ink" matches only "r8.ink", and "r8.ink:8443"
//       matches only "r8.ink:8443").
//  2. Path condition:
//     - Exact (match: exact): escapedPath == route.Prefix;
//     - Prefix (match: prefix): route.Prefix == "/" or
//       escapedPath == route.Prefix or strings.HasPrefix(escapedPath, route.Prefix+"/").
func (t *Table) MatchHost(reqHost, escapedPath string) (route *Route, listen string) {
	norm := config.NormalizeRequestHost(reqHost)
	if norm == "" {
		listen = config.ListenAll
	} else {
		listen = norm
	}

	for _, r := range t.ordered {
		if r.Listen != config.ListenAll && (norm == "" || r.Listen != norm) {
			continue
		}
		if r.Exact {
			if escapedPath == r.Prefix {
				return r, listen
			}
			continue
		}
		if r.Prefix == "/" || escapedPath == r.Prefix || strings.HasPrefix(escapedPath, r.PrefixSlash) {
			return r, listen
		}
	}
	return nil, listen
}

// Routes returns the enabled routes in stable order (sorted by name).
// The returned slice is a copy; the routes themselves are shared.
func (t *Table) Routes() []*Route {
	out := make([]*Route, len(t.byName))
	copy(out, t.byName)
	return out
}

// Len reports the number of enabled routes in the table.
func (t *Table) Len() int { return len(t.byName) }
