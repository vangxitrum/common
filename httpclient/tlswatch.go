package httpclient

import (
	"crypto/tls"
	"log/slog"
	"net/http"
	"sync"

	"github.com/spacemonkeygo/monkit/v3"

	"gitlab.internal/tuan.quang.tran/aioz-common/tlsconfig"
)

// maxWarnedHosts bounds the set of hosts already warned about. A NewOneShot
// client can talk to an unbounded number of hosts; when the set is full it is
// cleared, so a host may be warned about again, which is the cheaper failure.
const maxWarnedHosts = 1024

// tlsWatch reports remotes that negotiate less than TLS 1.3.
//
// It warns rather than refuses. The client still accepts TLS 1.2 because the
// third parties it calls are not ours to upgrade; what the team needs is to
// know which of them would break if the minimum were raised, and which already
// get a post-quantum key exchange. The warning answers the first question once
// per host, and the http_tls counter answers both for every request.
type tlsWatch struct {
	log     *slog.Logger
	name    string
	nameTag monkit.SeriesTag
	metrics bool

	mu       sync.Mutex
	warned   map[string]struct{}
	counters map[tlsconfig.Connection]*monkit.Counter
}

func newTLSWatch(log *slog.Logger, name string, nameTag monkit.SeriesTag, metrics bool) *tlsWatch {
	return &tlsWatch{
		log:      log,
		name:     name,
		nameTag:  nameTag,
		metrics:  metrics,
		warned:   map[string]struct{}{},
		counters: map[tlsconfig.Connection]*monkit.Counter{},
	}
}

func (w *tlsWatch) transport(next http.RoundTripper) http.RoundTripper {
	return roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		resp, err := next.RoundTrip(req)
		if err == nil && resp != nil && resp.TLS != nil {
			w.observe(req.URL.Hostname(), resp.TLS)
		}
		return resp, err
	})
}

func (w *tlsWatch) observe(host string, state *tls.ConnectionState) {
	conn := tlsconfig.Describe(*state)

	w.mu.Lock()
	var counter *monkit.Counter
	if w.metrics {
		// Both tags come from closed sets, so the map holds at most fifteen
		// counters however many hosts the client sees.
		counter = w.counters[conn]
		if counter == nil {
			counter = mon.Counter("http_tls", w.nameTag,
				monkit.NewSeriesTag("version", conn.Version),
				monkit.NewSeriesTag("group", conn.Group))
			w.counters[conn] = counter
		}
	}

	warn := false
	if state.Version < tls.VersionTLS13 {
		if _, seen := w.warned[host]; !seen {
			if len(w.warned) >= maxWarnedHosts {
				clear(w.warned)
			}
			w.warned[host] = struct{}{}
			warn = true
		}
	}
	w.mu.Unlock()

	if counter != nil {
		counter.Inc(1)
	}
	if warn {
		w.log.Warn("remote does not support TLS 1.3; its traffic has no post-quantum protection",
			slog.String("client", w.name),
			slog.String("host", host),
			slog.String("tls_version", conn.Version),
			slog.String("group", conn.Group))
	}
}
