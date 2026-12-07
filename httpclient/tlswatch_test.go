package httpclient_test

import (
	"context"
	"crypto/tls"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"gitlab.internal/tuan.quang.tran/aioz-common/httpclient"
	"gitlab.internal/tuan.quang.tran/aioz-common/stats/testcontext"
)

// recordingHandler keeps every log record, so a test can count warnings.
type recordingHandler struct {
	mu      sync.Mutex
	records []slog.Record
}

func (h *recordingHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h *recordingHandler) WithAttrs([]slog.Attr) slog.Handler       { return h }
func (h *recordingHandler) WithGroup(string) slog.Handler            { return h }

func (h *recordingHandler) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.records = append(h.records, r.Clone())
	return nil
}

// warnings returns the attributes of every warning, keyed by attribute name.
func (h *recordingHandler) warnings() []map[string]string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []map[string]string
	for _, r := range h.records {
		if r.Level != slog.LevelWarn {
			continue
		}
		attrs := map[string]string{}
		r.Attrs(func(a slog.Attr) bool {
			attrs[a.Key] = a.Value.String()
			return true
		})
		out = append(out, attrs)
	}
	return out
}

func tlsServer(t *testing.T, maxVersion uint16) *httptest.Server {
	t.Helper()
	server := httptest.NewUnstartedServer(status(http.StatusOK))
	server.TLS = &tls.Config{MaxVersion: maxVersion}
	server.StartTLS()
	t.Cleanup(server.Close)
	return server
}

func TestATLS12RemoteIsWarnedAboutOncePerHost(t *testing.T) {
	t.Parallel()

	ctx := testcontext.New(t)
	defer ctx.Cleanup()

	server := tlsServer(t, tls.VersionTLS12)

	config := testConfig(t)
	config.TLSSkipVerify = true
	logs := &recordingHandler{}
	client, err := httpclient.New(slog.New(logs), config)
	require.NoError(t, err)

	for range 3 {
		resp, err := get(t, ctx, client, server.URL)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
	}

	warnings := logs.warnings()
	require.Len(t, warnings, 1)
	require.Equal(t, "127.0.0.1", warnings[0]["host"])
	require.Equal(t, "1.2", warnings[0]["tls_version"])
	require.Equal(t, config.Name, warnings[0]["client"])

	// Every request is counted, not only the first.
	require.Equal(t, float64(3), seriesValue(t, "http_tls", config.Name, "value",
		map[string]string{"version": "1.2"}))
}

func TestATLS13RemoteIsCountedAndNotWarnedAbout(t *testing.T) {
	t.Parallel()

	ctx := testcontext.New(t)
	defer ctx.Cleanup()

	server := tlsServer(t, tls.VersionTLS13)

	config := testConfig(t)
	config.TLSSkipVerify = true
	logs := &recordingHandler{}
	client, err := httpclient.New(slog.New(logs), config)
	require.NoError(t, err)

	resp, err := get(t, ctx, client, server.URL)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())

	require.Empty(t, logs.warnings())
	// Go on both ends: the hybrid post-quantum key exchange is negotiated.
	require.Equal(t, float64(1), seriesValue(t, "http_tls", config.Name, "value",
		map[string]string{"version": "1.3", "group": "pq"}))
}

func TestTheWarningDoesNotDependOnMetrics(t *testing.T) {
	t.Parallel()

	ctx := testcontext.New(t)
	defer ctx.Cleanup()

	server := tlsServer(t, tls.VersionTLS12)

	config := testConfig(t)
	config.TLSSkipVerify = true
	config.Metrics = false
	logs := &recordingHandler{}
	client, err := httpclient.New(slog.New(logs), config)
	require.NoError(t, err)

	resp, err := get(t, ctx, client, server.URL)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())

	require.Len(t, logs.warnings(), 1)
}
