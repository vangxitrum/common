package debug

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/common/expfmt"
	"github.com/spacemonkeygo/monkit/v3"
	"github.com/stretchr/testify/require"

	"gitlab.internal/tuan.quang.tran/aioz-common/deployenv"
)

var testInfo = deployenv.Info{
	Service:  "testapp",
	Env:      "staging",
	Role:     "api",
	Instance: "testinstance",
}

// scrape GETs /metrics from a server built on registry and parses it the way
// Prometheus would, returning each series' value keyed by its sorted label
// set (__name__ included).
func scrape(t *testing.T, srv *Server) map[string]float64 {
	t.Helper()

	rec := httptest.NewRecorder()
	srv.server.Handler.ServeHTTP(
		rec,
		httptest.NewRequest(http.MethodGet, "/metrics", nil),
	)
	require.Equal(t, http.StatusOK, rec.Code)
	return parseExposition(t, rec.Body.Bytes())
}

func parseExposition(t *testing.T, body []byte) map[string]float64 {
	t.Helper()

	var parser expfmt.TextParser
	families, err := parser.TextToMetricFamilies(bytes.NewReader(body))
	require.NoError(t, err, "a scrape must parse:\n%s", body)

	got := map[string]float64{}
	for name, mf := range families {
		for _, m := range mf.GetMetric() {
			parts := make([]string, 0, 1+len(m.GetLabel()))
			parts = append(parts, fmt.Sprintf("__name__=%q", name))
			for _, lp := range m.GetLabel() {
				parts = append(
					parts,
					fmt.Sprintf("%s=%q", lp.GetName(), lp.GetValue()),
				)
			}
			sort.Strings(parts)
			got["{"+strings.Join(parts, ",")+"}"] = m.GetUntyped().GetValue()
		}
	}
	return got
}

func newTestServer(
	t *testing.T,
	registry *monkit.Registry,
	cfg Config,
) *Server {
	t.Helper()
	if cfg.Info == (deployenv.Info{}) {
		cfg.Info = testInfo
	}
	return NewServer(testLogger(t), nil, registry, cfg)
}

// What the monitor's dashboards rely on: every series carries the process's
// info as app/env/instance/role, a tag value is escaped, and a monkit tag
// named like an info label cannot override it (a duplicate label name would
// fail the whole scrape).
func TestMetricsAreLabeledWithTheInfo(t *testing.T) {
	registry := monkit.NewRegistry()
	scope := registry.ScopeNamed("testscope")
	scope.Counter("widgets", monkit.NewSeriesTag("kind", "say \"hi\"\nback\\slash")).
		Inc(3)
	scope.Counter("spoofed", monkit.NewSeriesTag("role", "from-tag"), monkit.NewSeriesTag("field", "x")).
		Inc(1)

	got := scrape(t, newTestServer(t, registry, Config{}))

	require.Equal(
		t,
		3.0,
		got[`{__name__="widgets",app="testapp",env="staging",field="value",instance="testinstance",kind="say \"hi\"\nback\\slash",role="api",scope="testscope"}`],
	)
	require.Equal(
		t,
		1.0,
		got[`{__name__="spoofed",app="testapp",env="staging",field="value",instance="testinstance",role="api",scope="testscope"}`],
	)
}

// An info field left blank is not served as an empty label.
func TestMetricsOmitBlankInfoLabels(t *testing.T) {
	registry := monkit.NewRegistry()
	registry.ScopeNamed("s").Counter("c").Inc(1)

	got := scrape(
		t,
		newTestServer(
			t,
			registry,
			Config{Info: deployenv.Info{Service: "svc", Instance: "i"}},
		),
	)

	require.Equal(
		t,
		1.0,
		got[`{__name__="c",app="svc",field="value",instance="i",scope="s"}`],
	)
}

// The regression against the old delta /metrics: a second scrape returns the
// running total, which is what rate() needs.
func TestMetricsAreCumulative(t *testing.T) {
	registry := monkit.NewRegistry()
	counter := registry.ScopeNamed("s").Counter("c")
	counter.Inc(2)
	srv := newTestServer(t, registry, Config{})

	key := `{__name__="c",app="testapp",env="staging",field="value",instance="testinstance",role="api",scope="s"}`
	require.Equal(t, 2.0, scrape(t, srv)[key])
	counter.Inc(3)
	require.Equal(t, 5.0, scrape(t, srv)[key])
}

// client_golang histograms are flattened as a scrape of them would be,
// including the +Inf bucket histogram_quantile needs, and with bounds
// printed exactly (10 stays 10).
func TestMetricsFlattenGathererHistograms(t *testing.T) {
	reg := prometheus.NewRegistry()
	histogram := prometheus.NewHistogram(prometheus.HistogramOpts{
		Name:    "request_seconds",
		Buckets: []float64{0.1, 10},
	})
	histogram.Observe(0.5)
	reg.MustRegister(histogram)

	h := newMetricsHandler(
		testLogger(t),
		monkit.NewRegistry(),
		MetricsConfig{},
		testInfo,
	)
	h.gatherer = reg
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	got := parseExposition(t, rec.Body.Bytes())

	base := `app="testapp",env="staging",instance="testinstance"`
	require.Equal(
		t,
		0.0,
		got[`{__name__="request_seconds_bucket",`+base+`,le="0.1",role="api"}`],
	)
	require.Equal(
		t,
		1.0,
		got[`{__name__="request_seconds_bucket",`+base+`,le="10",role="api"}`],
	)
	require.Equal(
		t,
		1.0,
		got[`{__name__="request_seconds_bucket",`+base+`,le="+Inf",role="api"}`],
	)
	require.Equal(
		t,
		1.0,
		got[`{__name__="request_seconds_count",`+base+`,role="api"}`],
	)
}

// Prometheus asks for gzip; a large registry is mostly repeated label text.
func TestMetricsGzip(t *testing.T) {
	registry := monkit.NewRegistry()
	registry.ScopeNamed("s").Counter("c").Inc(1)
	srv := newTestServer(t, registry, Config{})

	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	srv.server.Handler.ServeHTTP(rec, req)

	require.Equal(t, "gzip", rec.Header().Get("Content-Encoding"))
	zr, err := gzip.NewReader(rec.Body)
	require.NoError(t, err)
	body, err := io.ReadAll(zr)
	require.NoError(t, err)
	require.Contains(
		t,
		parseExposition(t, body),
		`{__name__="c",app="testapp",env="staging",field="value",instance="testinstance",role="api",scope="s"}`,
	)
}

// /info shows what the series are labeled with, a blank instance filled in.
func TestInfoServesTheResolvedRecord(t *testing.T) {
	info := testInfo
	info.Instance = ""
	srv := NewServer(
		testLogger(t),
		nil,
		monkit.NewRegistry(),
		Config{Info: info},
	)

	rec := httptest.NewRecorder()
	srv.server.Handler.ServeHTTP(
		rec,
		httptest.NewRequest(http.MethodGet, "/info", nil),
	)

	var got deployenv.Info
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	host, _ := os.Hostname()
	want := info
	want.Instance = host
	require.Equal(t, want, got)
	require.Equal(t, want, srv.Info())
}

// A typo in the env stops startup instead of serving series no dashboard
// selects.
func TestRunFailsOnAnUnknownEnv(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func() { _ = listener.Close() }()

	srv := NewServer(
		testLogger(t),
		listener,
		monkit.NewRegistry(),
		Config{Info: deployenv.Info{Env: "prod"}},
	)

	require.ErrorContains(
		t,
		srv.Run(context.Background()),
		deployenv.InfoEnvSetting,
	)
}
