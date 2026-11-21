package telemetry

import (
	"bufio"
	"net/http"
	"sort"
	"strconv"
	"strings"
)

// ServeHTTP writes the series a push would send, in the Prometheus text
// exposition format, so a scrape of this handler stores exactly what
// remote_write would have: same names, same labels, cumulative values.
//
// Lines carry no timestamp, so Prometheus stamps them at scrape time, and no
// # TYPE line: monkit has no type information, and leaving everything untyped
// keeps a histogram's _bucket/_sum/_count lines valid without tracking the
// family they came from. A scrape must set honor_labels: true to keep this
// process's instance label instead of the target's address.
func (client *Client) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	series := client.collect()
	// The format requires every line of one metric name to be contiguous.
	sort.SliceStable(series, func(i, j int) bool {
		return metricName(series[i]) < metricName(series[j])
	})

	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	out := bufio.NewWriter(w)
	for _, ts := range series {
		writeSeries(out, ts)
	}
	_ = out.Flush()
}

// metricName returns the __name__ label of ts.
func metricName(ts timeSeries) string {
	for _, l := range ts.Labels {
		if l.Name == "__name__" {
			return l.Value
		}
	}
	return ""
}

// writeSeries writes one exposition line: name{label="value",...} value.
func writeSeries(out *bufio.Writer, ts timeSeries) {
	_, _ = out.WriteString(metricName(ts))

	first := true
	for _, l := range ts.Labels {
		if l.Name == "__name__" {
			continue
		}
		if first {
			_ = out.WriteByte('{')
			first = false
		} else {
			_ = out.WriteByte(',')
		}
		_, _ = out.WriteString(l.Name)
		_, _ = out.WriteString(`="`)
		_, _ = labelEscaper.WriteString(out, l.Value)
		_ = out.WriteByte('"')
	}
	if !first {
		_ = out.WriteByte('}')
	}

	_ = out.WriteByte(' ')
	// FormatFloat already spells the specials as the format wants them:
	// +Inf, -Inf and NaN.
	_, _ = out.WriteString(strconv.FormatFloat(ts.Samples[0].Value, 'g', -1, 64))
	_ = out.WriteByte('\n')
}

// labelEscaper escapes a label value for the text format, which allows only
// these three escapes.
var labelEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)
