package httpsec

import (
	"net/http"
	"strings"
)

// SwaggerUIPolicy is a Content-Security-Policy that lets Swagger UI, as
// gin-swagger and echo-swagger serve it, render from this server: its
// scripts, stylesheets and images, the inline styles it applies, its
// data: icons, and the fetch of the spec and the "Try it out" requests.
// Nothing loads from another origin and nothing may frame the page.
//
// script-src allows inline script because echo-swagger (v1.4.1) starts the UI
// from an inline <script> that embeds the service's own swagger settings, so
// no one hash fits every service. It is acceptable on the docs route alone:
// the page shows the spec and no user data. Never use this policy for a route
// that renders anything a user wrote.
//
// A docs page whose spec, or whose "Try it out" server, is on another origin
// uses SwaggerUIPolicyWithConnectSrc instead.
const SwaggerUIPolicy = swaggerUIPolicyHead + swaggerUIConnectSrc + swaggerUIPolicyTail

const (
	swaggerUIPolicyHead = "default-src 'self'; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; "
	swaggerUIConnectSrc = "connect-src 'self'"
	swaggerUIPolicyTail = "; frame-ancestors 'none'"
)

// SwaggerUIPolicyWithConnectSrc is SwaggerUIPolicy with origins added to
// connect-src, so Swagger UI may also fetch from them: a spec served from
// another host, or the API on another origin that "Try it out" calls (the
// servers or host the spec names). Everything else stays on this server.
//
// Each origin is exactly scheme://host[:port] over http or https, or
// https://*.example.com for every subdomain, checked as strictly as
// CORSConfig.AllowedOrigins: no "*", no path, no CSP keyword, no wildcard
// across a whole top-level domain. The origins usually come from config, so
// a bad one is an error to fail start-up on. With none it returns
// SwaggerUIPolicy.
//
// connect-src only lets the page send the request; the API must still allow
// the docs origin in its CORS config for the page to read the answer.
func SwaggerUIPolicyWithConnectSrc(origins ...string) (string, error) {
	var b strings.Builder
	b.WriteString(swaggerUIPolicyHead)
	b.WriteString(swaggerUIConnectSrc)
	seen := make(map[string]bool, len(origins))
	for _, origin := range origins {
		scheme, host, port, err := parseOriginPattern(origin)
		if err != nil {
			return "", Error.Errorf("connect-src: %w", err)
		}
		source := join(scheme, host, port)
		if seen[source] {
			continue
		}
		seen[source] = true
		b.WriteByte(' ')
		b.WriteString(source)
	}
	b.WriteString(swaggerUIPolicyTail)
	return b.String(), nil
}

// ContentSecurityPolicy is one validated Content-Security-Policy, for the
// routes that serve something other than JSON - an API's docs page - and so
// need a looser policy than the one Headers sets on every response.
type ContentSecurityPolicy struct {
	value string
}

// NewContentSecurityPolicy validates policy.
func NewContentSecurityPolicy(policy string) (*ContentSecurityPolicy, error) {
	if policy == "" {
		return nil, Error.Errorf("content security policy is empty")
	}
	if err := headerValue("content security policy", policy); err != nil {
		return nil, err
	}
	return &ContentSecurityPolicy{value: policy}, nil
}

// Apply sets the policy on dst, replacing the one Headers set.
func (p *ContentSecurityPolicy) Apply(dst http.Header) {
	dst.Set("Content-Security-Policy", p.value)
}

// Wrap sets the policy before next runs. Put it inside Headers.Wrap, so it
// replaces the default rather than being replaced by it.
func (p *ContentSecurityPolicy) Wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.Apply(w.Header())
		next.ServeHTTP(w, r)
	})
}
