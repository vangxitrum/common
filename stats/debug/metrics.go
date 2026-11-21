package debug

import (
	"bufio"
	"compress/gzip"
	"io"
	"log/slog"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/spacemonkeygo/monkit/v3"

	"gitlab.internal/tuan.quang.tran/aioz-common/deployenv"
)

// MetricsConfig selects what GET /metrics serves.
type MetricsConfig struct {
	// IncludePrefixes, if non-empty, restricts the series to measurements
	// whose (sanitized) name starts with one of these prefixes. Empty means
	// every measurement, subject to ExcludePrefixes.
	IncludePrefixes []string `help:"measurement name prefixes to serve (comma-separated); empty serves everything" default:""`
	// ExcludePrefixes drops measurements whose (sanitized) name starts with
	// one of these prefixes. Applied after IncludePrefixes.
	ExcludePrefixes []string `help:"measurement name prefixes to drop (comma-separated), applied after include-prefixes" default:""`
	// DropQuantiles drops monkit's reservoir-sampled quantile fields
	// (r10/r50/r90/r99/rmin/rmax, emitted for every mon.Task/mon.Timer call
	// site) while keeping the exact count/sum/min/max/recent aggregates.
	// They are the largest source of series per call site.
	DropQuantiles bool `help:"drop mon.Task reservoir quantile fields (r10/r50/r90/r99/rmin/rmax); keeps count/sum/min/max" default:"true"`
	// IncludeDefaultGatherer also serves everything registered with
	// prometheus/client_golang's default registry, for services that
	// instrument with client_golang alongside monkit (the gin HTTP
	// middleware does). Off by default: monkit's environment stats already
	// cover what the Go collector would add.
	IncludeDefaultGatherer bool `help:"also serve metrics from prometheus/client_golang's default registry" default:"false"`
}

// quantileFields are the reservoir-sample field names monkit's
// DurationDist/IntDist/FloatDist emit alongside count/sum/min/max/recent.
// ravg is kept: unlike the others it has no exact counterpart.
var quantileFields = map[string]bool{
	"r10": true, "r50": true, "r90": true, "r99": true, "rmin": true, "rmax": true,
}

func (cfg MetricsConfig) dropField(field string) bool {
	return cfg.DropQuantiles && quantileFields[field]
}

// includeMeasurement applies IncludePrefixes/ExcludePrefixes to a sanitized
// measurement name.
func (cfg MetricsConfig) includeMeasurement(measurement string) bool {
	if len(cfg.IncludePrefixes) > 0 {
		included := false
		for _, prefix := range cfg.IncludePrefixes {
			if prefix != "" && strings.HasPrefix(measurement, prefix) {
				included = true
				break
			}
		}
		if !included {
			return false
		}
	}
	for _, prefix := range cfg.ExcludePrefixes {
		if prefix != "" && strings.HasPrefix(measurement, prefix) {
			return false
		}
	}
	return true
}

type label struct {
	Name, Value string
}

// series is one exposition line: a sorted label set, __name__ included.
type series struct {
	labels []label
	value  float64
}

// metricsHandler serves GET /metrics: the registry's raw cumulative values,
// every series labeled with this process's deployenv.Info. It is what the
// monitor scrapes, through the host's metrics gateway.
//
// Unlike PrometheusEndpoint (still behind /mon/), it applies no
// DeltaTransformer: Prometheus computes rate() and increase() itself and
// needs running totals to do it.
type metricsHandler struct {
	log      *slog.Logger
	registry *monkit.Registry
	gatherer prometheus.Gatherer
	cfg      MetricsConfig

	// infoLabels is app/env/instance/role, pre-built and pre-sorted, empty
	// ones left out: Prometheus treats an empty value as no label.
	infoLabels []label
	// reserved are the label names the handler sets itself. A monkit tag or
	// client_golang label with one of these names is dropped: a duplicate
	// label name fails the whole scrape, and the info must win.
	reserved map[string]bool
}

func newMetricsHandler(log *slog.Logger, registry *monkit.Registry, cfg MetricsConfig, info deployenv.Info) *metricsHandler {
	h := &metricsHandler{
		log:      log,
		registry: registry,
		cfg:      cfg,
		infoLabels: nonEmptyLabels(
			label{Name: "app", Value: info.Service},
			label{Name: "env", Value: info.Env},
			label{Name: "instance", Value: info.Instance},
			label{Name: "role", Value: info.Role},
		),
		reserved: map[string]bool{"__name__": true, "field": true},
	}
	for _, name := range []string{"app", "env", "instance", "role"} {
		h.reserved[name] = true
	}
	if cfg.IncludeDefaultGatherer {
		h.gatherer = prometheus.DefaultGatherer
	}
	return h
}

// ServeHTTP writes the series in the Prometheus text exposition format.
//
// Lines carry no timestamp, so Prometheus stamps them at scrape time, and no
// # TYPE line: monkit has no type information, and leaving everything untyped
// keeps a histogram's _bucket/_sum/_count lines valid without tracking the
// family they came from. The scrape job sets honor_labels: true so this
// process's instance label wins over the target's address.
func (h *metricsHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	all := h.collect()
	// The format requires every line of one metric name to be contiguous.
	sort.SliceStable(all, func(i, j int) bool {
		return all[i].labels[0].Value < all[j].labels[0].Value
	})

	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	var dst io.Writer = w
	if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
		w.Header().Set("Content-Encoding", "gzip")
		gz := gzip.NewWriter(w)
		defer func() { _ = gz.Close() }()
		dst = gz
	}

	out := bufio.NewWriter(dst)
	for _, s := range all {
		writeSeries(out, s)
	}
	_ = out.Flush()
}

// collect builds one series per sample from the registry and, when set, the
// gatherer. Each series' first label is __name__.
func (h *metricsHandler) collect() []series {
	all := h.collectMonkit()
	if h.gatherer != nil {
		all = append(all, h.collectGatherer()...)
	}
	return all
}

// collectMonkit produces one series per (measurement, field, tags) sample,
// with the same names and sanitizing PrometheusEndpoint uses.
func (h *metricsHandler) collectMonkit() []series {
	var out []series
	h.registry.Stats(func(key monkit.SeriesKey, field string, val float64) {
		measurement := sanitize(key.Measurement)
		if !h.cfg.includeMeasurement(measurement) || h.cfg.dropField(field) {
			return
		}

		tags := key.Tags.All()
		labels := make([]label, 0, len(tags)+1+len(h.infoLabels))
		labels = append(labels, label{Name: "field", Value: field})
		labels = append(labels, h.infoLabels...)
		for tag, tagVal := range tags {
			name := sanitize(tag)
			if h.reserved[name] {
				continue
			}
			labels = append(labels, label{Name: name, Value: tagVal})
		}
		out = append(out, newSeries(measurement, labels, val))
	})
	return out
}

// collectGatherer converts prometheus/client_golang metric families into
// series. A histogram or summary is flattened the way its text exposition is:
// one _sum series, one _count series, and one series per bucket or quantile.
func (h *metricsHandler) collectGatherer() []series {
	families, err := h.gatherer.Gather()
	if err != nil {
		// Gather returns partial results alongside an error, so the families
		// it did produce are still served.
		h.log.Warn("metrics gatherer reported an error", slog.Any("error", err))
	}

	out := make([]series, 0, len(families))
	for _, mf := range families {
		name := sanitize(mf.GetName())
		if !h.cfg.includeMeasurement(name) {
			continue
		}
		for _, m := range mf.GetMetric() {
			base := make([]label, 0, len(m.GetLabel())+len(h.infoLabels))
			base = append(base, h.infoLabels...)
			for _, lp := range m.GetLabel() {
				labelName := sanitize(lp.GetName())
				if h.reserved[labelName] {
					continue
				}
				base = append(base, label{Name: labelName, Value: lp.GetValue()})
			}
			out = append(out, familySeries(name, base, m)...)
		}
	}
	return out
}

// familySeries expands one client_golang metric into its series.
func familySeries(name string, base []label, m *dto.Metric) []series {
	emit := func(metricName string, extra []label, value float64) series {
		labels := make([]label, 0, len(base)+len(extra))
		labels = append(labels, base...)
		labels = append(labels, extra...)
		return newSeries(metricName, labels, value)
	}

	switch {
	case m.GetCounter() != nil:
		return []series{emit(name, nil, m.GetCounter().GetValue())}
	case m.GetGauge() != nil:
		return []series{emit(name, nil, m.GetGauge().GetValue())}
	case m.GetUntyped() != nil:
		return []series{emit(name, nil, m.GetUntyped().GetValue())}
	case m.GetSummary() != nil:
		s := m.GetSummary()
		out := []series{
			emit(name+"_sum", nil, s.GetSampleSum()),
			emit(name+"_count", nil, float64(s.GetSampleCount())),
		}
		for _, q := range s.GetQuantile() {
			out = append(out, emit(name, []label{{Name: "quantile", Value: formatFloat(q.GetQuantile())}}, q.GetValue()))
		}
		return out
	case m.GetHistogram() != nil:
		hist := m.GetHistogram()
		out := []series{
			emit(name+"_sum", nil, hist.GetSampleSum()),
			emit(name+"_count", nil, float64(hist.GetSampleCount())),
		}
		for _, b := range hist.GetBucket() {
			out = append(out, emit(name+"_bucket", []label{{Name: "le", Value: formatFloat(b.GetUpperBound())}},
				float64(b.GetCumulativeCount())))
		}
		// The +Inf bucket is implicit in the protobuf form but required in
		// the exposition; without it histogram_quantile has no upper bound.
		out = append(out, emit(name+"_bucket", []label{{Name: "le", Value: "+Inf"}}, float64(hist.GetSampleCount())))
		return out
	}
	return nil
}

// newSeries sorts labels by name and puts __name__ first.
//
// A stable order matters beyond looks: iteration over a monkit tag map is
// randomized, and the same series printed with its labels in a different
// order each scrape is still one series to Prometheus, but not to a diff.
func newSeries(name string, labels []label, value float64) series {
	sort.Slice(labels, func(i, j int) bool { return labels[i].Name < labels[j].Name })
	return series{
		labels: append([]label{{Name: "__name__", Value: name}}, labels...),
		value:  value,
	}
}

// nonEmptyLabels drops labels with an empty value.
func nonEmptyLabels(labels ...label) []label {
	out := labels[:0]
	for _, l := range labels {
		if l.Value != "" {
			out = append(out, l)
		}
	}
	return out
}

// writeSeries writes one exposition line: name{label="value",...} value.
func writeSeries(out *bufio.Writer, s series) {
	_, _ = out.WriteString(s.labels[0].Value)
	if len(s.labels) > 1 {
		_ = out.WriteByte('{')
		for i, l := range s.labels[1:] {
			if i > 0 {
				_ = out.WriteByte(',')
			}
			_, _ = out.WriteString(l.Name)
			_, _ = out.WriteString(`="`)
			_, _ = labelEscaper.WriteString(out, l.Value)
			_ = out.WriteByte('"')
		}
		_ = out.WriteByte('}')
	}
	_ = out.WriteByte(' ')
	// FormatFloat already spells the specials as the format wants them:
	// +Inf, -Inf and NaN.
	_, _ = out.WriteString(strconv.FormatFloat(s.value, 'g', -1, 64))
	_ = out.WriteByte('\n')
}

// labelEscaper escapes a label value for the text format, which allows only
// these three escapes.
var labelEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)

// formatFloat renders a bucket bound or quantile the way the text exposition
// format does: the shortest exact form, +Inf for infinity. The 'g' format
// with precision -1 never adds trailing zeros, so there is nothing to trim;
// trimming "0" would turn a bound of 10 into 1.
func formatFloat(f float64) string {
	return strconv.FormatFloat(f, 'g', -1, 64)
}
