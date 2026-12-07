package tlsconfig

// Mode is whether a connection uses TLS, and whether both ends present a
// certificate. It is what a transport's config chooses between; grpcapi and
// grpcclient read it.
type Mode string

// The modes.
const (
	// ModeOff is plaintext. Every transport that offers it warns when it is
	// used, and refuses it in production.
	ModeOff Mode = "off"

	// ModeTLS authenticates the server only.
	ModeTLS Mode = "tls"

	// ModeMutual authenticates both ends, and with the Internal policy allows
	// only a post-quantum key exchange.
	ModeMutual Mode = "mtls"
)

// ParseMode reads a configured mode. Blank is an error rather than a default:
// whether a connection is encrypted is a decision, and a release build has to
// make it.
func ParseMode(setting, value string) (Mode, error) {
	switch mode := Mode(value); mode {
	case ModeOff, ModeTLS, ModeMutual:
		return mode, nil
	case "":
		return "", Error.Errorf(
			"%s must be set to %q, %q or %q",
			setting,
			ModeOff,
			ModeTLS,
			ModeMutual,
		)
	default:
		return "", Error.Errorf(
			"%s is %q; use %q, %q or %q",
			setting,
			value,
			ModeOff,
			ModeTLS,
			ModeMutual,
		)
	}
}
