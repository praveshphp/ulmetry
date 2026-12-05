// Package apm turns access-log lines into request metrics per service and
// route: request counts by status class and a latency histogram.
package apm

import (
	"path"
	"strings"
)

// RouteRule maps URLs matching Match to the route Name. Match is a path
// pattern where "*" stands for one segment and a trailing "/**" for any
// remainder: "/product/*" → "/product/:slug", "/api/v1/**" → "/api/v1/*".
type RouteRule struct {
	Match string `yaml:"match"`
	Name  string `yaml:"name"`
}

// Config controls normalisation. Zero values mean defaults.
type Config struct {
	Enabled      *bool       `yaml:"enabled"` // default true
	Routes       []RouteRule `yaml:"routes"`
	Ignore       []string    `yaml:"ignore"`        // paths (or patterns) not counted, e.g. /health
	StaticAssets string      `yaml:"static_assets"` // "group" (default) or "ignore"
	MaxRoutes    int         `yaml:"max_routes"`    // per service, default 300
}

// IsEnabled resolves the default.
func (c Config) IsEnabled() bool { return c.Enabled == nil || *c.Enabled }

const (
	routeStatic = "(static)"
	routeOther  = "(other)"
)

var staticExt = map[string]bool{
	".css": true, ".js": true, ".mjs": true, ".map": true, ".png": true, ".jpg": true, ".jpeg": true,
	".gif": true, ".svg": true, ".ico": true, ".webp": true, ".avif": true, ".woff": true, ".woff2": true,
	".ttf": true, ".eot": true, ".otf": true, ".mp4": true, ".webm": true, ".mp3": true,
}

// Normalize maps a request path to its route. ok is false when the
// request should not be counted (ignored path or ignored static file).
func (c *Config) Normalize(raw string) (route string, ok bool) {
	p := raw
	if i := strings.IndexAny(p, "?#"); i >= 0 {
		p = p[:i]
	}
	if p == "" || p[0] != '/' {
		p = "/" + p
	}
	if len(p) > 1 {
		p = strings.TrimRight(p, "/")
	}
	for _, ig := range c.Ignore {
		if ig == p || matchPattern(ig, p) {
			return "", false
		}
	}
	if staticExt[strings.ToLower(path.Ext(p))] {
		if c.StaticAssets == "ignore" {
			return "", false
		}
		return routeStatic, true
	}
	for _, r := range c.Routes {
		if matchPattern(r.Match, p) {
			return r.Name, true
		}
	}
	segs := strings.Split(p[1:], "/")
	for i, s := range segs {
		segs[i] = normalizeSegment(s)
	}
	return "/" + strings.Join(segs, "/"), true
}

// matchPattern matches "/a/*/c" (one segment per *) and "/a/**" (any rest).
func matchPattern(pattern, p string) bool {
	if pattern == "" {
		return false
	}
	if rest, ok := strings.CutSuffix(pattern, "/**"); ok {
		return p == rest || strings.HasPrefix(p, rest+"/") || (rest == "" && strings.HasPrefix(p, "/"))
	}
	ps := strings.Split(strings.Trim(pattern, "/"), "/")
	xs := strings.Split(strings.Trim(p, "/"), "/")
	if len(ps) != len(xs) {
		return false
	}
	for i := range ps {
		if ps[i] != "*" && ps[i] != xs[i] {
			return false
		}
	}
	return true
}

// normalizeSegment replaces identifiers in one path segment.
func normalizeSegment(s string) string {
	switch {
	case s == "":
		return s
	case isDigits(s):
		return ":id"
	case isUUID(s):
		return ":uuid"
	case len(s) >= 16 && isHex(s):
		return ":hash"
	case isDate(s):
		return ":date"
	case len(s) > 64 || (len(s) >= 20 && looksLikeToken(s)):
		return ":token"
	}
	return s
}

func isDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return len(s) > 0
}

func isHex(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
			return false
		}
	}
	return true
}

func isUUID(s string) bool {
	if len(s) != 36 || s[8] != '-' || s[13] != '-' || s[18] != '-' || s[23] != '-' {
		return false
	}
	return isHex(s[0:8]) && isHex(s[9:13]) && isHex(s[14:18]) && isHex(s[19:23]) && isHex(s[24:])
}

func isDate(s string) bool { // 2026-12-05
	return len(s) == 10 && s[4] == '-' && s[7] == '-' && isDigits(s[:4]) && isDigits(s[5:7]) && isDigits(s[8:])
}

// looksLikeToken: a long mixed run of letters and digits with no
// separators, e.g. session or reset tokens. Slugs (with '-') stay.
func looksLikeToken(s string) bool {
	digits, letters := 0, 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= '0' && c <= '9':
			digits++
		case c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '_':
			letters++
		default:
			return false
		}
	}
	return digits >= 3 && letters >= 3
}
