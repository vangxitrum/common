package grpcapi

import (
	"context"
	"crypto/tls"
	"log/slog"
	"slices"

	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/peer"

	"gitlab.internal/tuan.quang.tran/aioz-common/deployenv"
	"gitlab.internal/tuan.quang.tran/aioz-common/tlsconfig"
)

// serverCredentials is the factory: the mode picks plaintext, TLS or mutual
// TLS, and everything else about TLS comes from tlsconfig.Internal.
func serverCredentials(
	log *slog.Logger,
	cfg TLSConfig,
	info deployenv.Info,
) (credentials.TransportCredentials, error) {
	mode, err := tlsconfig.ParseMode("tls.mode", cfg.Mode)
	if err != nil {
		return nil, Error.Wrap(err)
	}

	if mode == tlsconfig.ModeOff {
		if info.Env == deployenv.Production {
			return nil, Error.Errorf(
				"tls.mode off is refused in production; use tls or mtls",
			)
		}
		log.Warn(
			"grpc server is plaintext (tls.mode off); calls and their metadata cross the network unencrypted",
		)
		return insecure.NewCredentials(), nil
	}

	config, err := tlsconfig.Server(tlsconfig.Internal, cfg.server())
	if err != nil {
		return nil, Error.Wrap(err)
	}

	if mode == tlsconfig.ModeMutual {
		allowed := slices.Clone(cfg.AllowedClients)
		config.VerifyConnection = func(state tls.ConnectionState) error {
			return checkCaller(log, allowed, state)
		}
	}
	return credentials.NewTLS(config), nil
}

// checkCaller runs in the handshake, after the client certificate has been
// verified against the CA. Refusing here rather than in an interceptor means
// a caller that is not allowed reaches nothing: no handler, no stream, no
// health check, no reflection.
func checkCaller(
	log *slog.Logger,
	allowed []string,
	state tls.ConnectionState,
) error {
	if len(state.PeerCertificates) == 0 {
		// RequireAndVerifyClientCert has already refused this; a second
		// check costs nothing and does not depend on that setting.
		return Error.Errorf("no client certificate")
	}
	name, ok := tlsconfig.Identity(state.PeerCertificates[0])
	if len(allowed) == 0 {
		return nil
	}
	if !ok || !slices.Contains(allowed, name) {
		log.Warn(
			"grpc client refused: its certificate names no allowed service",
			"identity",
			name,
			"subject",
			state.PeerCertificates[0].Subject.String(),
		)
		return Error.Errorf("client %q is not allowed", name)
	}
	return nil
}

// CallerFrom returns the service name of the mutual-TLS client making the
// call, read from its certificate's spiffe://aioz/<name> URI SAN, or false
// when the connection is not mutual TLS or the certificate names no service.
func CallerFrom(ctx context.Context) (string, bool) {
	p, ok := peer.FromContext(ctx)
	if !ok {
		return "", false
	}
	tlsInfo, ok := p.AuthInfo.(credentials.TLSInfo)
	if !ok || len(tlsInfo.State.PeerCertificates) == 0 {
		return "", false
	}
	return tlsconfig.Identity(tlsInfo.State.PeerCertificates[0])
}
