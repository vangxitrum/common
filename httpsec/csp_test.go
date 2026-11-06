package httpsec_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"gitlab.internal/tuan.quang.tran/aioz-common/httpsec"
)

func TestARoutePolicyReplacesTheDefault(t *testing.T) {
	t.Parallel()

	csp, err := httpsec.NewContentSecurityPolicy(httpsec.SwaggerUIPolicy)
	require.NoError(t, err)
	docs := newHeaders(t, httpsec.HeadersConfig{}).Wrap(
		csp.Wrap(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})),
	)
	api := newHeaders(t, httpsec.HeadersConfig{}).Wrap(
		http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}),
	)

	rec := serve(docs, httptest.NewRequest(http.MethodGet, "/swagger/index.html", nil))
	require.Equal(t, []string{httpsec.SwaggerUIPolicy}, rec.Header().Values("Content-Security-Policy"),
		"one policy, the route's: two would both apply, and the stricter wins")
	require.Equal(t, "DENY", rec.Header().Get("X-Frame-Options"), "the other headers stay")

	rec = serve(api, httptest.NewRequest(http.MethodGet, "/v1/items", nil))
	require.Equal(t, "default-src 'none'; frame-ancestors 'none'", rec.Header().Get("Content-Security-Policy"))
}

func TestNewContentSecurityPolicyRejects(t *testing.T) {
	t.Parallel()

	for name, policy := range map[string]string{
		"an empty policy":     "",
		"a line break":        "default-src 'self'\r\nSet-Cookie: a=b",
		"a control character": "default-src\x00 'self'",
	} {
		_, err := httpsec.NewContentSecurityPolicy(policy)
		require.Error(t, err, name)
	}
}

func TestSwaggerUIPolicyAllowsOnlyThisServer(t *testing.T) {
	t.Parallel()

	require.Equal(t,
		"default-src 'self'; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'",
		httpsec.SwaggerUIPolicy)

	policy, err := httpsec.SwaggerUIPolicyWithConnectSrc()
	require.NoError(t, err)
	require.Equal(t, httpsec.SwaggerUIPolicy, policy, "no origins is the plain policy")
}

func TestSwaggerUIPolicyWithConnectSrc(t *testing.T) {
	t.Parallel()

	policy, err := httpsec.SwaggerUIPolicyWithConnectSrc(
		"https://API.example.com",
		"https://*.staging.example.com",
		"http://localhost:8080",
		"https://api.example.com:443",
	)
	require.NoError(t, err)
	require.Equal(t,
		"default-src 'self'; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; "+
			"connect-src 'self' https://api.example.com https://*.staging.example.com http://localhost:8080; frame-ancestors 'none'",
		policy, "lowercased, default port dropped, duplicates once, the rest unchanged")

	csp, err := httpsec.NewContentSecurityPolicy(policy)
	require.NoError(t, err, "the result is a valid route policy")
	rec := httptest.NewRecorder()
	csp.Apply(rec.Header())
	require.Equal(t, policy, rec.Header().Get("Content-Security-Policy"))
}

func TestSwaggerUIPolicyWithConnectSrcRejects(t *testing.T) {
	t.Parallel()

	for name, origin := range map[string]string{
		"an empty origin":         "",
		"any origin":              "*",
		"a scheme alone":          "https:",
		"a keyword":               "'unsafe-eval'",
		"no scheme":               "api.example.com",
		"another scheme":          "ftp://api.example.com",
		"a path":                  "https://api.example.com/v1",
		"a trailing slash":        "https://api.example.com/",
		"a second directive":      "https://api.example.com; script-src *",
		"a space":                 "https://api.example.com https://evil.example",
		"a line break":            "https://api.example.com\r\nSet-Cookie: a=b",
		"user info":               "https://u@api.example.com",
		"a wildcard on a TLD":     "https://*.com",
		"a wildcard mid-host":     "https://api.*.example.com",
		"an invalid port":         "https://api.example.com:0",
		"an IPv6 literal":         "https://[::1]",
		"a comma-joined list":     "https://a.example.com,https://b.example.com",
		"a host with a semicolon": "https://api;.example.com",
	} {
		_, err := httpsec.SwaggerUIPolicyWithConnectSrc("https://ok.example.com", origin)
		require.Error(t, err, name)
	}
}
