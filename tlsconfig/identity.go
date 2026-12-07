package tlsconfig

import (
	"crypto/x509"
	"net/url"
	"regexp"
	"strings"
)

// identityPrefix is the URI SAN prefix a client certificate carries its
// service name under, in the SPIFFE ID shape so cert-manager's csi-driver-spiffe
// or a SPIRE agent can issue the same certificates.
const identityPrefix = "spiffe://aioz/"

// identityName is what a service name may be: the same shape as a DNS label,
// so it is safe in a URI, a log line and a metric tag.
var identityName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// IdentityURI returns the URI SAN a client certificate for service name
// carries, such as spiffe://aioz/billing.
func IdentityURI(name string) (*url.URL, error) {
	if !identityName.MatchString(name) {
		return nil, Error.Errorf(
			"service name %q must be 1-63 lowercase letters, digits or '-', not starting or ending with '-'",
			name)
	}
	return url.Parse(identityPrefix + name)
}

// Identity returns the service name a client certificate was issued to, read
// from its spiffe://aioz/<name> URI SAN. It reports false for a certificate
// with no such SAN, or with more than one, which would make the caller
// ambiguous.
func Identity(cert *x509.Certificate) (string, bool) {
	var found string
	for _, uri := range cert.URIs {
		raw := uri.String()
		if !strings.HasPrefix(raw, identityPrefix) {
			continue
		}
		name := strings.TrimPrefix(raw, identityPrefix)
		if !identityName.MatchString(name) || found != "" {
			return "", false
		}
		found = name
	}
	return found, found != ""
}
