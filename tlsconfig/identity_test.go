package tlsconfig_test

import (
	"crypto/x509"
	"net/url"
	"testing"

	"github.com/stretchr/testify/require"

	"gitlab.internal/tuan.quang.tran/aioz-common/tlsconfig"
)

func TestIdentity(t *testing.T) {
	uri := func(raw string) *url.URL {
		u, err := url.Parse(raw)
		require.NoError(t, err)
		return u
	}

	for name, tc := range map[string]struct {
		uris []*url.URL
		want string
		ok   bool
	}{
		"one identity":         {uris: []*url.URL{uri("spiffe://aioz/billing")}, want: "billing", ok: true},
		"other URIs ignored":   {uris: []*url.URL{uri("https://example.com"), uri("spiffe://aioz/worker")}, want: "worker", ok: true},
		"none":                 {},
		"another trust domain": {uris: []*url.URL{uri("spiffe://other/billing")}},
		"two is ambiguous":     {uris: []*url.URL{uri("spiffe://aioz/a"), uri("spiffe://aioz/b")}},
		"a path is not a name": {uris: []*url.URL{uri("spiffe://aioz/ns/billing")}},
	} {
		t.Run(name, func(t *testing.T) {
			got, ok := tlsconfig.Identity(&x509.Certificate{URIs: tc.uris})
			require.Equal(t, tc.ok, ok)
			require.Equal(t, tc.want, got)
		})
	}

	u, err := tlsconfig.IdentityURI("billing")
	require.NoError(t, err)
	require.Equal(t, "spiffe://aioz/billing", u.String())

	for _, bad := range []string{"", "Billing", "-x", "x-", "a/b", "a.b"} {
		_, err := tlsconfig.IdentityURI(bad)
		require.Error(t, err, bad)
	}
}
