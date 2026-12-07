package grpcclient_test

import (
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"gitlab.internal/tuan.quang.tran/aioz-common/deployenv"
	"gitlab.internal/tuan.quang.tran/aioz-common/grpcclient"
)

func config() grpcclient.Config {
	return grpcclient.Config{
		Name:             "test",
		Target:           "dns:///invoice.internal:9090",
		TLS:              grpcclient.TLSConfig{Mode: "off"},
		CallTimeout:      30 * time.Second,
		MaxRecvMsgSize:   4 << 20,
		MaxSendMsgSize:   4 << 20,
		KeepAliveTime:    5 * time.Minute,
		KeepAliveTimeout: 20 * time.Second,
	}
}

func TestValidate(t *testing.T) {
	t.Parallel()
	require.NoError(t, config().Validate())

	for name, mutate := range map[string]func(*grpcclient.Config){
		"no target":                      func(c *grpcclient.Config) { c.Target = "" },
		"blank mode, as a release binds": func(c *grpcclient.Config) { c.TLS.Mode = "" },
		"unknown mode":                   func(c *grpcclient.Config) { c.TLS.Mode = "yes" },
		"off with a CA":                  func(c *grpcclient.Config) { c.TLS.CAFile = "ca.pem" },
		"tls with a client certificate":  func(c *grpcclient.Config) { c.TLS = grpcclient.TLSConfig{Mode: "tls", CertFile: "a", KeyFile: "b"} },
		"mtls without a certificate":     func(c *grpcclient.Config) { c.TLS = grpcclient.TLSConfig{Mode: "mtls"} },
		"negative timeout":               func(c *grpcclient.Config) { c.CallTimeout = -1 },
		"zero message size":              func(c *grpcclient.Config) { c.MaxRecvMsgSize = 0 },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := config()
			mutate(&c)
			require.Error(t, c.Validate())
		})
	}
}

func TestPlaintextIsRefusedInProduction(t *testing.T) {
	t.Parallel()

	_, err := grpcclient.New(slog.New(slog.DiscardHandler), config(),
		grpcclient.WithInfo(deployenv.Info{Env: deployenv.Production}))
	require.ErrorContains(t, err, "refused in production")

	conn, err := grpcclient.New(slog.New(slog.DiscardHandler), config(),
		grpcclient.WithInfo(deployenv.Info{Env: deployenv.Staging}))
	require.NoError(t, err)
	require.NoError(t, conn.Close())
}

func TestMissingCertificateFilesFailAtConstruction(t *testing.T) {
	t.Parallel()

	c := config()
	c.TLS = grpcclient.TLSConfig{Mode: "mtls", CertFile: "/nonexistent.pem", KeyFile: "/nonexistent.key.pem"}
	_, err := grpcclient.New(slog.New(slog.DiscardHandler), c)
	require.Error(t, err)
}
