package tlsconfig

import "crypto/tls"

// Connection is what a log line or a metric says about a TLS connection.
//
// Both fields come from closed sets, so either is safe as a metric tag.
type Connection struct {
	// Version is "1.0", "1.1", "1.2", "1.3" or "unknown".
	Version string

	// Group is "pq" for a post-quantum key exchange, "classical" for any
	// other, and "none" when no key exchange was recorded (TLS 1.2 with RSA
	// key transport).
	Group string
}

// Describe reduces a connection state to its bounded description.
func Describe(state tls.ConnectionState) Connection {
	return Connection{
		Version: versionName(state.Version),
		Group:   groupName(state.CurveID),
	}
}

func versionName(version uint16) string {
	switch version {
	case tls.VersionTLS10:
		return "1.0"
	case tls.VersionTLS11:
		return "1.1"
	case tls.VersionTLS12:
		return "1.2"
	case tls.VersionTLS13:
		return "1.3"
	default:
		return "unknown"
	}
}

func groupName(group tls.CurveID) string {
	switch {
	case group == 0:
		return "none"
	case IsPostQuantum(group):
		return "pq"
	default:
		return "classical"
	}
}
