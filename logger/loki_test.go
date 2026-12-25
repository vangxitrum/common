package logger

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"gitlab.internal/tuan.quang.tran/aioz-common/httpclient"
)

type lokiEntry struct {
	stream   map[string]string
	stamp    string
	line     string
	fields   map[string]any
	metadata map[string]string
	arity    int
}

type lokiPush struct {
	method  string
	path    string
	header  http.Header
	streams []map[string]string
	entries []lokiEntry
}

type lokiRecorder struct {
	*httptest.Server

	mu     sync.Mutex
	status int
	pushes []lokiPush
}

func newLokiRecorder(t *testing.T) *lokiRecorder {
	t.Helper()

	r := &lokiRecorder{status: http.StatusNoContent}
	r.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		push, err := decodeLokiPush(req)
		assert.NoError(t, err)

		r.mu.Lock()
		defer r.mu.Unlock()
		r.pushes = append(r.pushes, push)
		w.WriteHeader(r.status)
	}))
	t.Cleanup(r.Close)
	return r
}

func (r *lokiRecorder) setStatus(status int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.status = status
}

func (r *lokiRecorder) snapshot() []lokiPush {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]lokiPush(nil), r.pushes...)
}

func decodeLokiPush(req *http.Request) (lokiPush, error) {
	push := lokiPush{method: req.Method, path: req.URL.Path, header: req.Header.Clone()}

	body := io.Reader(req.Body)
	if req.Header.Get("Content-Encoding") == "gzip" {
		unzipped, err := gzip.NewReader(req.Body)
		if err != nil {
			return push, err
		}
		body = unzipped
	}
	raw, err := io.ReadAll(body)
	if err != nil {
		return push, err
	}

	var payload struct {
		Streams []struct {
			Stream map[string]string   `json:"stream"`
			Values [][]json.RawMessage `json:"values"`
		} `json:"streams"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return push, err
	}
	for _, stream := range payload.Streams {
		push.streams = append(push.streams, stream.Stream)
		for _, value := range stream.Values {
			entry, err := decodeLokiValue(value)
			if err != nil {
				return push, err
			}
			entry.stream = stream.Stream
			push.entries = append(push.entries, entry)
		}
	}
	return push, nil
}

func decodeLokiValue(value []json.RawMessage) (lokiEntry, error) {
	entry := lokiEntry{arity: len(value)}
	if len(value) != 2 && len(value) != 3 {
		return entry, fmt.Errorf("value tuple has %d elements", len(value))
	}
	if err := json.Unmarshal(value[0], &entry.stamp); err != nil {
		return entry, err
	}
	if err := json.Unmarshal(value[1], &entry.line); err != nil {
		return entry, err
	}
	if err := json.Unmarshal([]byte(entry.line), &entry.fields); err != nil {
		return entry, fmt.Errorf("log line is not JSON: %w", err)
	}
	if len(value) == 3 {
		if err := json.Unmarshal(value[2], &entry.metadata); err != nil {
			return entry, err
		}
	}
	return entry, nil
}

func lokiMessages(pushes []lokiPush) []string {
	var messages []string
	for _, push := range pushes {
		for _, entry := range push.entries {
			message, _ := entry.fields["msg"].(string)
			messages = append(messages, message)
		}
	}
	return messages
}

func testLokiConfig(url string) LokiConfig {
	return LokiConfig{
		URL:           url,
		BatchSize:     1,
		FlushInterval: time.Hour,
		Timeout:       5 * time.Second,
		Service:       "testsvc",
		Role:          "api",
		Env:           "staging",
		Host:          "testhost",
	}
}

func shipLoki(
	t *testing.T,
	configure func(*LokiConfig),
	level slog.Level,
	msg string,
	attrs map[string]any,
) (lokiPush, lokiEntry) {
	t.Helper()

	recv := newLokiRecorder(t)
	cfg := testLokiConfig(recv.URL)
	if configure != nil {
		configure(&cfg)
	}
	sink := newLokiSink(cfg)
	require.NoError(t, sink.Handle(level, time.Now(), msg, attrs))
	require.NoError(t, sink.Close())

	pushes := recv.snapshot()
	require.Len(t, pushes, 1)
	require.Len(t, pushes[0].entries, 1)
	return pushes[0], pushes[0].entries[0]
}

func TestLokiSink_BatchesUntilFull(t *testing.T) {
	recv := newLokiRecorder(t)
	cfg := testLokiConfig(recv.URL)
	cfg.BatchSize = 3
	sink := newLokiSink(cfg)
	defer func() { _ = sink.Close() }()

	require.NoError(t, sink.Handle(slog.LevelInfo, time.Now(), "one", nil))
	require.NoError(t, sink.Handle(slog.LevelInfo, time.Now(), "two", nil))
	require.Empty(t, recv.snapshot(), "a partial batch waits")

	require.NoError(t, sink.Handle(slog.LevelInfo, time.Now(), "three", nil))
	pushes := recv.snapshot()
	require.Len(t, pushes, 1)
	require.Equal(t, []string{"one", "two", "three"}, lokiMessages(pushes))
}

func TestLokiSink_PeriodicFlush(t *testing.T) {
	recv := newLokiRecorder(t)
	cfg := testLokiConfig(recv.URL)
	cfg.BatchSize = 100
	cfg.FlushInterval = 20 * time.Millisecond
	sink := newLokiSink(cfg)
	defer func() { _ = sink.Close() }()

	require.NoError(t, sink.Handle(slog.LevelInfo, time.Now(), "quiet", nil))
	require.Eventually(t, func() bool {
		return len(recv.snapshot()) == 1
	}, 3*time.Second, 5*time.Millisecond)
	require.Equal(t, []string{"quiet"}, lokiMessages(recv.snapshot()))
}

func TestLokiSink_CloseFlushesOnceAndIsIdempotent(t *testing.T) {
	recv := newLokiRecorder(t)
	cfg := testLokiConfig(recv.URL)
	cfg.BatchSize = 100
	sink := newLokiSink(cfg)

	require.NoError(t, sink.Handle(slog.LevelInfo, time.Now(), "last words", nil))
	require.NoError(t, sink.Close())
	require.NoError(t, sink.Close())
	require.Equal(t, []string{"last words"}, lokiMessages(recv.snapshot()))
	require.Len(t, recv.snapshot(), 1)
}

func TestLokiSink_ByteBudgetFlushesEarly(t *testing.T) {
	recv := newLokiRecorder(t)
	cfg := testLokiConfig(recv.URL)
	cfg.BatchSize = 1000
	cfg.MaxBatchBytes = 2048
	sink := newLokiSink(cfg)
	defer func() { _ = sink.Close() }()

	want := make([]string, 0, 10)
	for i := range 10 {
		msg := strconv.Itoa(i) + strings.Repeat("x", 400)
		want = append(want, msg)
		require.NoError(t, sink.Handle(slog.LevelInfo, time.Now(), msg, nil))
	}
	require.NotEmpty(t, recv.snapshot(), "the byte budget flushes before BatchSize and Close")

	require.NoError(t, sink.Close())
	pushes := recv.snapshot()
	require.Equal(t, want, lokiMessages(pushes))
	for _, push := range pushes {
		size := 0
		for _, entry := range push.entries {
			size += len(entry.line)
		}
		require.LessOrEqual(t, size, cfg.MaxBatchBytes)
	}
}

func TestLokiSink_TruncatesAnOversizedLine(t *testing.T) {
	for name, tc := range map[string]struct {
		msg   string
		attrs map[string]any
	}{
		"multibyte message": {msg: strings.Repeat("é", 10_000)},
		"escaped message":   {msg: strings.Repeat("\x01", 10_000)},
		"attribute": {
			msg:   "big attribute",
			attrs: map[string]any{"payload": strings.Repeat("y", 10_000)},
		},
		"nested attribute": {
			msg:   "big list",
			attrs: map[string]any{"payload": strings.Split(strings.Repeat("y,", 5_000), ",")},
		},
		"many attributes": {
			msg:   "wide record",
			attrs: manyAttrs(1_000),
		},
	} {
		t.Run(name, func(t *testing.T) {
			recv := newLokiRecorder(t)
			cfg := testLokiConfig(recv.URL)
			cfg.BatchSize = 3
			cfg.MaxLineBytes = 1024
			sink := newLokiSink(cfg)
			defer func() { _ = sink.Close() }()

			now := time.Now()
			require.NoError(t, sink.Handle(slog.LevelInfo, now, "before", map[string]any{"k": "v"}))
			require.NoError(t, sink.Handle(slog.LevelInfo, now.Add(time.Second), tc.msg, tc.attrs))
			require.NoError(t, sink.Handle(slog.LevelInfo, now.Add(2*time.Second), "after", map[string]any{"k": "v"}))

			pushes := recv.snapshot()
			require.Len(t, pushes, 1)
			entries := pushes[0].entries
			require.Len(t, entries, 3)

			require.LessOrEqual(t, len(entries[1].line), cfg.MaxLineBytes)
			require.Contains(t, entries[1].line, "truncated")
			require.NotContains(t, entries[1].line, "\uFFFD")
			require.NotEmpty(t, entries[1].fields["msg"])

			for i, msg := range map[int]string{0: "before", 2: "after"} {
				require.Equal(t, msg, entries[i].fields["msg"])
				require.Equal(t, "v", entries[i].fields["k"])
				require.NotContains(t, entries[i].line, "truncated")
			}
		})
	}
}

func manyAttrs(n int) map[string]any {
	attrs := make(map[string]any, n)
	for i := range n {
		attrs["attr_"+strconv.Itoa(i)] = i
	}
	return attrs
}

func TestLokiSink_SplitsLabelsFromTheLine(t *testing.T) {
	instant := time.Date(2026, time.March, 1, 20, 30, 45, 123456789, time.UTC)
	recv := newLokiRecorder(t)
	sink := newLokiSink(testLokiConfig(recv.URL))
	defer func() { _ = sink.Close() }()

	require.NoError(t, sink.Handle(
		slog.LevelInfo,
		instant.In(time.FixedZone("UTC+7", 7*3600)),
		"paid",
		map[string]any{
			"component": "billing",
			"user_id":   "u-1",
			"attempt":   3,
			"logged_at": instant,
		},
	))

	pushes := recv.snapshot()
	require.Len(t, pushes, 1)
	require.Len(t, pushes[0].entries, 1)
	entry := pushes[0].entries[0]
	require.Equal(t, map[string]string{
		"app":       "testsvc",
		"role":      "api",
		"env":       "staging",
		"host":      "testhost",
		"level":     "info",
		"component": "billing",
	}, entry.stream)
	require.Equal(t, strconv.FormatInt(instant.UnixNano(), 10), entry.stamp)
	require.Equal(t, "paid", entry.fields["msg"])
	require.Equal(t, "INFO", entry.fields["level"])
	require.Equal(t, "2026-03-01T20:30:45.123456789Z", entry.fields["time"])
	require.Equal(t, "u-1", entry.fields["user_id"])
	require.EqualValues(t, 3, entry.fields["attempt"])
	require.NotContains(t, entry.fields, "logged_at")
}

func TestLokiSink_LevelLabelIsLowercase(t *testing.T) {
	for level, want := range map[slog.Level]string{
		slog.LevelDebug: "debug",
		slog.LevelInfo:  "info",
		slog.LevelWarn:  "warn",
		slog.LevelError: "error",
		LevelCritical:   "critical",
	} {
		t.Run(want, func(t *testing.T) {
			_, entry := shipLoki(t, nil, level, "event", nil)
			require.Equal(t, want, entry.stream["level"])
		})
	}
}

func TestLokiSink_StreamLabelsAreConfigurable(t *testing.T) {
	_, entry := shipLoki(t, func(cfg *LokiConfig) {
		cfg.StreamLabels = []string{"feed"}
		cfg.Role = ""
		cfg.Env = ""
	}, slog.LevelInfo, "event", map[string]any{"feed": "noaa", "component": "crawler"})

	require.Equal(t, map[string]string{
		"app":   "testsvc",
		"host":  "testhost",
		"level": "info",
		"feed":  "noaa",
	}, entry.stream)
	require.Equal(t, "crawler", entry.fields["component"])
}

func TestLokiSink_GroupsAndOrdersStreams(t *testing.T) {
	recv := newLokiRecorder(t)
	cfg := testLokiConfig(recv.URL)
	cfg.BatchSize = 5
	sink := newLokiSink(cfg)
	defer func() { _ = sink.Close() }()

	base := time.Date(2026, time.March, 1, 20, 30, 45, 0, time.UTC)
	for _, record := range []struct {
		level     slog.Level
		component string
		offset    time.Duration
		msg       string
	}{
		{slog.LevelInfo, "api", 3 * time.Second, "api late"},
		{slog.LevelInfo, "worker", 2 * time.Second, "worker"},
		{slog.LevelInfo, "api", 1 * time.Second, "api early"},
		{slog.LevelError, "api", 4 * time.Second, "api error"},
		{slog.LevelInfo, "api", 2 * time.Second, "api middle"},
	} {
		require.NoError(t, sink.Handle(
			record.level,
			base.Add(record.offset),
			record.msg,
			map[string]any{"component": record.component},
		))
	}

	pushes := recv.snapshot()
	require.Len(t, pushes, 1)
	require.Len(t, pushes[0].streams, 3, "one entry per distinct label set")

	grouped := map[string][]string{}
	last := map[string]int64{}
	for _, entry := range pushes[0].entries {
		key := entry.stream["component"] + "/" + entry.stream["level"]
		message, _ := entry.fields["msg"].(string)
		grouped[key] = append(grouped[key], message)

		stamp, err := strconv.ParseInt(entry.stamp, 10, 64)
		require.NoError(t, err)
		require.GreaterOrEqual(t, stamp, last[key])
		last[key] = stamp
	}
	require.Equal(t, map[string][]string{
		"api/info":    {"api early", "api middle", "api late"},
		"worker/info": {"worker"},
		"api/error":   {"api error"},
	}, grouped)
}

func TestLokiSink_StructuredMetadata(t *testing.T) {
	enabled, disabled := true, false

	for name, tc := range map[string]struct {
		msg   string
		attrs map[string]any
		want  map[string]string
	}{
		"event": {
			msg: "failed",
			attrs: map[string]any{
				"trace_id": "abc123",
				"source":   "pkg/file.go:10",
				"error":    "boom",
				"user_id":  "u-1",
			},
			want: map[string]string{
				"trace_id": "abc123",
				"source":   "pkg/file.go:10",
				"error":    "boom",
			},
		},
		"api": {
			msg:   "GET status:200 latency:002ms url:/readyz",
			attrs: map[string]any{"group": "api"},
			want: map[string]string{
				"http_method": "GET",
				"http_status": "200",
				"url_path":    "/readyz",
			},
		},
		"db": {
			msg:   "query",
			attrs: map[string]any{"group": "db", "operation": "SELECT"},
			want:  map[string]string{"db_operation": "SELECT"},
		},
	} {
		for setting, value := range map[string]*bool{"default": nil, "enabled": &enabled} {
			t.Run(name+"/"+setting, func(t *testing.T) {
				_, entry := shipLoki(t, func(cfg *LokiConfig) {
					cfg.StructuredMetadata = value
				}, slog.LevelInfo, tc.msg, tc.attrs)

				require.Equal(t, 3, entry.arity)
				for key, want := range tc.want {
					require.Equal(t, want, entry.metadata[key], key)
					require.NotContains(t, entry.stream, key)
				}
				require.NotContains(t, entry.metadata, "user_id")
			})
		}

		t.Run(name+"/disabled", func(t *testing.T) {
			_, entry := shipLoki(t, func(cfg *LokiConfig) {
				cfg.StructuredMetadata = &disabled
			}, slog.LevelInfo, tc.msg, tc.attrs)

			require.Equal(t, 2, entry.arity)
			for key, want := range tc.want {
				require.Equal(t, want, entry.fields[key], "%s stays readable in the line", key)
				require.NotContains(t, entry.stream, key)
			}
		})
	}
}

func TestLokiSink_OmitsEmptyStructuredMetadata(t *testing.T) {
	_, entry := shipLoki(t, nil, slog.LevelInfo, "plain", map[string]any{"user_id": "u-1"})
	require.Equal(t, 2, entry.arity)
}

func TestLokiSink_StripsANSIAndKeepsTheCallstack(t *testing.T) {
	const stack = "main.run:10\nmain.main:5"
	_, entry := shipLoki(t, nil, slog.LevelError, "\x1b[31mred\x1b[0m alert", map[string]any{
		"note":       "\x1b[36mcyan\x1b[0m",
		"error":      "\x1b[31mboom\x1b[0m",
		callstackKey: stack,
	})

	require.Equal(t, "red alert", entry.fields["msg"])
	require.Equal(t, "cyan", entry.fields["note"])
	require.Equal(t, "boom", entry.metadata["error"])
	require.Equal(t, stack, entry.fields[callstackKey])
	require.NotContains(t, entry.stream, callstackKey)
}

func TestLokiSink_Encoding(t *testing.T) {
	for name, tc := range map[string]struct {
		disable bool
		want    string
	}{
		"gzip by default": {disable: false, want: "gzip"},
		"plain":           {disable: true, want: ""},
	} {
		t.Run(name, func(t *testing.T) {
			push, entry := shipLoki(t, func(cfg *LokiConfig) {
				cfg.DisableGzip = tc.disable
			}, slog.LevelInfo, "encoded", nil)

			require.Equal(t, tc.want, push.header.Get("Content-Encoding"))
			require.Equal(t, "application/json", push.header.Get("Content-Type"))
			require.Equal(t, "encoded", entry.fields["msg"])
		})
	}
}

func TestLokiSink_AuthAndTenant(t *testing.T) {
	for name, tc := range map[string]struct {
		configure func(*LokiConfig)
		auth      string
		tenant    string
	}{
		"bearer wins over basic": {
			configure: func(cfg *LokiConfig) {
				cfg.BearerToken = "tok"
				cfg.Username = "u"
				cfg.Password = "p"
			},
			auth: "Bearer tok",
		},
		"basic": {
			configure: func(cfg *LokiConfig) {
				cfg.Username = "u"
				cfg.Password = "p"
			},
			auth: "Basic dTpw",
		},
		"tenant": {
			configure: func(cfg *LokiConfig) { cfg.TenantID = "team-a" },
			tenant:    "team-a",
		},
		"none": {},
	} {
		t.Run(name, func(t *testing.T) {
			push, _ := shipLoki(t, tc.configure, slog.LevelInfo, "event", nil)
			require.Equal(t, tc.auth, push.header.Get("Authorization"))
			require.Equal(t, tc.tenant, push.header.Get("X-Scope-OrgID"))
			_, sent := push.header[http.CanonicalHeaderKey("X-Scope-OrgID")]
			require.Equal(t, tc.tenant != "", sent)
		})
	}
}

func TestLokiSink_NormalizesTheURL(t *testing.T) {
	for _, suffix := range []string{"", "/"} {
		t.Run("suffix "+strconv.Quote(suffix), func(t *testing.T) {
			push, _ := shipLoki(t, func(cfg *LokiConfig) {
				cfg.URL += suffix
			}, slog.LevelInfo, "event", nil)
			require.Equal(t, http.MethodPost, push.method)
			require.Equal(t, "/loki/api/v1/push", push.path)
		})
	}
}

func TestLokiSink_RejectedBatchIsReportedAndDropped(t *testing.T) {
	for _, status := range []int{http.StatusBadRequest, http.StatusInternalServerError} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			recv := newLokiRecorder(t)
			recv.setStatus(status)
			sink := newLokiSink(testLokiConfig(recv.URL))
			defer func() { _ = sink.Close() }()

			err := sink.Handle(slog.LevelInfo, time.Now(), "rejected", nil)
			require.ErrorContains(t, err, strconv.Itoa(status))
			require.Len(t, recv.snapshot(), 1, "a rejected batch is not retried")

			recv.setStatus(http.StatusNoContent)
			require.NoError(t, sink.Handle(slog.LevelInfo, time.Now(), "next", nil))
			require.NoError(t, sink.Close())
			require.Equal(t, []string{"rejected", "next"}, lokiMessages(recv.snapshot()))
		})
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

type trackedBody struct {
	reader  io.Reader
	drained bool
	closed  bool
}

func (b *trackedBody) Read(p []byte) (int, error) {
	n, err := b.reader.Read(p)
	if errors.Is(err, io.EOF) {
		b.drained = true
	}
	return n, err
}

func (b *trackedBody) Close() error {
	b.closed = true
	return nil
}

func TestLokiSink_NetworkErrorIsReportedAndDropped(t *testing.T) {
	recv := newLokiRecorder(t)
	sink := newLokiSink(testLokiConfig(recv.URL))
	defer func() { _ = sink.Close() }()

	working := sink.client.Transport
	unreachable := errors.New("connection refused")
	sink.client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, unreachable
	})
	require.ErrorIs(t, sink.Handle(slog.LevelInfo, time.Now(), "lost", nil), unreachable)

	sink.client.Transport = working
	require.NoError(t, sink.Handle(slog.LevelInfo, time.Now(), "next", nil))
	require.Equal(t, []string{"next"}, lokiMessages(recv.snapshot()))
}

func TestLokiSink_DrainsTheResponseBody(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusInternalServerError} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			sink := newLokiSink(testLokiConfig("http://loki.invalid"))
			defer func() { _ = sink.Close() }()

			body := &trackedBody{reader: bytes.NewReader([]byte("response detail"))}
			sink.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: status,
					Header:     http.Header{},
					Body:       body,
					Request:    req,
				}, nil
			})

			err := sink.Handle(slog.LevelInfo, time.Now(), "event", nil)
			require.Equal(t, status != http.StatusOK, err != nil)
			require.True(t, body.drained, "an unread body stops the connection being reused")
			require.True(t, body.closed)
		})
	}
}

func TestLokiSink_UsesAHealthCheckedTransport(t *testing.T) {
	sink := newLokiSink(LokiConfig{URL: "http://loki.invalid"})
	defer func() { _ = sink.Close() }()

	transport, ok := sink.client.Transport.(*http.Transport)
	require.True(t, ok, "the sink should carry its own transport")
	require.NotNil(t, transport.HTTP2)
	require.Equal(t, httpclient.DefaultH2HealthCheckInterval, transport.HTTP2.SendPingTimeout)
	require.Equal(t, httpclient.DefaultH2PingTimeout, transport.HTTP2.PingTimeout)
	require.Equal(t, 10*time.Second, sink.client.Timeout)
}

func TestLokiSink_IsWiredThroughNew(t *testing.T) {
	recv := newLokiRecorder(t)
	h, err := New(Config{
		Output:  io.Discard,
		Service: "svc",
		Role:    "worker",
		Env:     "production",
		Loki:    &LokiConfig{URL: recv.URL, FlushInterval: time.Hour},
	})
	require.NoError(t, err)

	slog.New(h).Info("hello", "component", "crawler")
	require.NoError(t, h.Shutdown(context.Background()))

	pushes := recv.snapshot()
	require.Len(t, pushes, 1)
	require.Len(t, pushes[0].entries, 1)
	entry := pushes[0].entries[0]
	require.Equal(t, "hello", entry.fields["msg"])
	require.Equal(t, "svc", entry.stream["app"])
	require.Equal(t, "worker", entry.stream["role"])
	require.Equal(t, "production", entry.stream["env"])
	require.Equal(t, "crawler", entry.stream["component"])
}
