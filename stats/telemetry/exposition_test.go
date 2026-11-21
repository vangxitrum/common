package telemetry

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/common/expfmt"
	"github.com/spacemonkeygo/monkit/v3"
	"github.com/stretchr/testify/require"
)

// scrape fetches the handler's output and parses it the way a Prometheus
// scrape would, returning each series' value keyed by its sorted label set.
func scrape(t *testing.T, client *Client) map[string]float64 {
	t.Helper()

	rec := httptest.NewRecorder()
	client.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	require.Equal(t, http.StatusOK, rec.Code)

	var parser expfmt.TextParser
	families, err := parser.TextToMetricFamilies(bytes.NewReader(rec.Body.Bytes()))
	require.NoError(t, err, "a scrape must parse:\n%s", rec.Body.String())

	got := map[string]float64{}
	for name, mf := range families {
		for _, m := range mf.GetMetric() {
			labels := make([]label, 0, 1+len(m.GetLabel()))
			labels = append(labels, label{Name: "__name__", Value: name})
			for _, lp := range m.GetLabel() {
				labels = append(labels, label{Name: lp.GetName(), Value: lp.GetValue()})
			}
			got[seriesKey(sortLabels(labels))] = m.GetUntyped().GetValue()
		}
	}
	return got
}

func seriesKey(labels []label) string {
	parts := make([]string, 0, len(labels))
	for _, l := range labels {
		parts = append(parts, fmt.Sprintf("%s=%q", l.Name, l.Value))
	}
	return "{" + strings.Join(parts, ",") + "}"
}

// pushed is the label sets a push of the same registry would send.
func pushed(client *Client) []string {
	series := client.collect()
	want := make([]string, 0, len(series))
	for _, ts := range series {
		want = append(want, seriesKey(ts.Labels))
	}
	return want
}

func keys(m map[string]float64) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// The point of the endpoint: a scrape stores exactly the series a push did,
// so dashboards built on pushed data keep working when a service moves to
// pull. Covers monkit and client_golang series, a histogram's flattening,
// and a tag value that needs escaping.
func TestServeHTTP_MatchesPush(t *testing.T) {
	registry := monkit.NewRegistry()
	scope := registry.ScopeNamed("testscope")
	scope.Counter("widgets", monkit.NewSeriesTag("kind", "say \"hi\"\nback\\slash")).Inc(3)
	scope.Meter("bytes").Mark(10)

	reg := prometheus.NewRegistry()
	histogram := prometheus.NewHistogram(prometheus.HistogramOpts{
		Name:    "request_seconds",
		Buckets: []float64{0.1, 1},
	})
	histogram.Observe(0.5)
	reg.MustRegister(histogram)

	client, err := NewClient(testLogger(), testConfig(""), registry, WithGatherer(reg))
	require.NoError(t, err)

	// Process stats move between two collections, so only the label sets
	// are compared in full; values are checked on the series this test owns.
	got := scrape(t, client)
	require.ElementsMatch(t, pushed(client), keys(got))
	require.Equal(t, 3.0, got[`{__name__="widgets",app="testapp",env="staging",field="value",instance="testinstance",kind="say \"hi\"\nback\\slash",role="testrole",scope="testscope"}`])
	require.Equal(t, 1.0, got[`{__name__="request_seconds_bucket",app="testapp",env="staging",instance="testinstance",le="+Inf",role="testrole"}`])
}

// Unlike stats/debug's /metrics, which hands out deltas, a second scrape
// returns the running total: rate() on a scraped delta would be meaningless.
func TestServeHTTP_Cumulative(t *testing.T) {
	registry := monkit.NewRegistry()
	counter := registry.ScopeNamed("s").Counter("c")
	counter.Inc(2)

	client, err := NewClient(testLogger(), testConfig(""), registry)
	require.NoError(t, err)

	key := `{__name__="c",app="testapp",env="staging",field="value",instance="testinstance",role="testrole",scope="s"}`
	require.Equal(t, 2.0, scrape(t, client)[key])
	counter.Inc(3)
	require.Equal(t, 5.0, scrape(t, client)[key])
}

// A tag named like a label the client sets would give the series a duplicate
// label name, which fails the whole scrape (and a remote_write batch).
func TestCollect_ReservedTagIsDropped(t *testing.T) {
	registry := monkit.NewRegistry()
	registry.ScopeNamed("s").Counter("c",
		monkit.NewSeriesTag("instance", "from-tag"),
		monkit.NewSeriesTag("field", "from-tag"),
	).Inc(1)

	client, err := NewClient(testLogger(), testConfig(""), registry)
	require.NoError(t, err)

	got, ok := find(client.collect(), "c", "value")
	require.True(t, ok)
	names := map[string]int{}
	for _, l := range got.Labels {
		names[l.Name]++
	}
	require.Equal(t, 1, names["instance"])
	require.Equal(t, 1, names["field"])
	require.Equal(t, "testinstance", labelValue(got, "instance"))

	// The scrape parses, which it would not with duplicate names.
	scrape(t, client)
}

// countingHandler counts log records by message.
type countingHandler struct {
	mu   sync.Mutex
	msgs map[string]int
}

func (h *countingHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h *countingHandler) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.msgs[r.Message]++
	return nil
}
func (h *countingHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *countingHandler) WithGroup(string) slog.Handler      { return h }

func (h *countingHandler) total() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, c := range h.msgs {
		n += c
	}
	return n
}

// A receiver that stays down must not write a warning every interval: one
// line when it starts failing, one when it recovers.
func TestPushOnce_LogsOncePerFailureStreak(t *testing.T) {
	recv := newCapture(t)
	recv.status = http.StatusServiceUnavailable

	registry := monkit.NewRegistry()
	registry.ScopeNamed("s").Counter("c").Inc(1)

	logs := &countingHandler{msgs: map[string]int{}}
	client, err := NewClient(slog.New(logs), testConfig(recv.URL), registry)
	require.NoError(t, err)

	ctx := context.Background()
	for range 3 {
		client.pushOnce(ctx)
	}
	require.Equal(t, 1, logs.total(), "three failed pushes should log once: %v", logs.msgs)

	recv.status = http.StatusNoContent
	client.pushOnce(ctx)
	client.pushOnce(ctx)
	require.Equal(t, 1, logs.msgs["telemetry push recovered"])
	require.Equal(t, 2, logs.total(), "%v", logs.msgs)
}

// A scrape-only client (no URL) must still serve, and Close must stop it:
// a Run that never returns hangs the service's shutdown.
func TestRun_ServeOnlyStopsOnClose(t *testing.T) {
	cfg := testConfig("")
	cfg.Listen = "127.0.0.1:0"
	client, err := NewClient(testLogger(), cfg, monkit.NewRegistry())
	require.NoError(t, err)

	done := make(chan error, 1)
	go func() { done <- client.Run(context.Background()) }()

	// Give serve time to reach Serve. A Close that lands earlier works too:
	// Serve after Shutdown returns ErrServerClosed at once.
	time.Sleep(50 * time.Millisecond)
	require.NoError(t, client.Close())

	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after Close")
	}
}
