package logger

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

var DefaultLokiStreamLabels = []string{"component"}

type LokiConfig struct {
	URL         string
	BearerToken string
	Username    string
	Password    string
	TenantID    string

	BatchSize     int
	MaxBatchBytes int
	MaxLineBytes  int
	FlushInterval time.Duration
	Timeout       time.Duration

	StreamLabels       []string
	StructuredMetadata *bool
	DisableGzip        bool

	Service string
	Role    string
	Env     string
	Host    string
}

const (
	lokiMinLineBytes     = 256
	lokiMaxMetadataBytes = 8 << 10
	lokiMaxLabelBytes    = 1 << 10
	truncationMarker     = "...[truncated]"
)

type lokiRecord struct {
	labels   map[string]string
	at       int64
	line     string
	metadata map[string]string
}

type lokiStream struct {
	Stream map[string]string `json:"stream"`
	Values [][]any           `json:"values"`
}

type lokiSink struct {
	cfg     LokiConfig
	client  *http.Client
	pushURL string

	mu      sync.Mutex
	pending []lokiRecord
	size    int

	done chan struct{}
	wg   sync.WaitGroup
	once sync.Once
}

func newLokiSink(cfg LokiConfig) *lokiSink {
	if cfg.BatchSize <= 0 {
		cfg.BatchSize = 500
	}
	if cfg.MaxBatchBytes <= 0 {
		cfg.MaxBatchBytes = 1 << 20
	}
	if cfg.MaxLineBytes <= 0 {
		cfg.MaxLineBytes = 256 << 10
	}
	cfg.MaxLineBytes = max(min(cfg.MaxLineBytes, cfg.MaxBatchBytes), lokiMinLineBytes)
	if cfg.FlushInterval <= 0 {
		cfg.FlushInterval = 5 * time.Second
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 10 * time.Second
	}
	if len(cfg.StreamLabels) == 0 {
		cfg.StreamLabels = DefaultLokiStreamLabels
	}
	s := &lokiSink{
		cfg:     cfg,
		client:  &http.Client{Timeout: cfg.Timeout, Transport: shipTransport()},
		pushURL: strings.TrimRight(cfg.URL, "/") + "/loki/api/v1/push",
		done:    make(chan struct{}),
	}
	s.wg.Add(1)
	go s.flushLoop()
	return s
}

func (s *lokiSink) Handle(level slog.Level, t time.Time, msg string, attrs map[string]any) error {
	entry, err := s.buildEntry(level, t, msg, attrs)
	if err != nil {
		return err
	}
	size := len(entry.line)
	for k, v := range entry.metadata {
		size += len(k) + len(v)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	var flushErr error
	if len(s.pending) > 0 && s.size+size > s.cfg.MaxBatchBytes {
		flushErr = s.flushLocked()
	}
	s.pending = append(s.pending, entry)
	s.size += size
	if len(s.pending) >= s.cfg.BatchSize || s.size >= s.cfg.MaxBatchBytes {
		return errors.Join(flushErr, s.flushLocked())
	}
	return flushErr
}

func (s *lokiSink) Close() error {
	s.once.Do(func() { close(s.done) })
	s.wg.Wait()
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.flushLocked()
}

func (s *lokiSink) flushLoop() {
	defer s.wg.Done()
	ticker := time.NewTicker(s.cfg.FlushInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			s.mu.Lock()
			_ = s.flushLocked()
			s.mu.Unlock()
		case <-s.done:
			return
		}
	}
}

func (s *lokiSink) buildEntry(level slog.Level, t time.Time, msg string, attrs map[string]any) (lokiRecord, error) {
	if loggedAt, ok := attrs["logged_at"].(time.Time); ok && !loggedAt.IsZero() {
		t = loggedAt
	}
	msg = stripANSI(msg)

	fields := make(map[string]any, len(attrs)+3)
	for k, v := range attrs {
		if k == "logged_at" {
			continue
		}
		if str, ok := v.(string); ok {
			v = stripANSI(str)
		}
		fields[k] = v
	}

	metadata := lokiMetadata(msg, fields)
	for k, v := range metadata {
		fields[k] = v
		metadata[k] = truncateString(v, lokiMaxMetadataBytes)
	}
	labels := s.streamLabels(level, fields)
	if s.cfg.StructuredMetadata != nil && !*s.cfg.StructuredMetadata {
		metadata = nil
	}

	head := map[string]any{
		"time":  t.UTC().Format(time.RFC3339Nano),
		"level": fullLevelStr(level),
		"msg":   msg,
	}
	maps.Copy(fields, head)
	line, err := json.Marshal(fields)
	if err == nil && len(line) > s.cfg.MaxLineBytes {
		line, err = truncateLine(head, fields, s.cfg.MaxLineBytes)
	}
	if err != nil {
		return lokiRecord{}, fmt.Errorf("loki: marshal: %w", err)
	}
	return lokiRecord{labels: labels, at: t.UnixNano(), line: string(line), metadata: metadata}, nil
}

func (s *lokiSink) streamLabels(level slog.Level, fields map[string]any) map[string]string {
	labels := map[string]string{
		"app":   s.cfg.Service,
		"role":  s.cfg.Role,
		"env":   s.cfg.Env,
		"host":  s.cfg.Host,
		"level": strings.ToLower(fullLevelStr(level)),
	}
	for _, name := range s.cfg.StreamLabels {
		if v, ok := fields[name]; ok && labels[name] == "" {
			labels[name] = truncateString(fmt.Sprint(v), lokiMaxLabelBytes)
		}
	}
	maps.DeleteFunc(labels, func(_, v string) bool { return v == "" })
	return labels
}

func lokiMetadata(msg string, fields map[string]any) map[string]string {
	metadata := make(map[string]string)
	for _, name := range []string{"trace_id", "source", "error"} {
		if v, ok := fields[name]; ok {
			metadata[name] = fmt.Sprint(v)
		}
	}

	switch fields["group"] {
	case "api":
		doc := make(map[string]any)
		parseRequestLine(doc, msg)
		for name, path := range map[string][]string{
			"http_method": {"http", "request", "method"},
			"http_status": {"http", "response", "status_code"},
			"url_path":    {"url", "path"},
		} {
			if v := lookupPath(doc, path); v != nil {
				metadata[name] = fmt.Sprint(v)
			}
		}
	case "db":
		if v, ok := fields["operation"]; ok {
			metadata["db_operation"] = fmt.Sprint(v)
		}
	}
	return metadata
}

func lookupPath(doc map[string]any, path []string) any {
	var value any = doc
	for _, key := range path {
		object, _ := value.(map[string]any)
		value = object[key]
	}
	return value
}

func jsonStringLen(s string) int {
	encoded, _ := json.Marshal(s)
	return len(encoded)
}

func truncateString(s string, limit int) string {
	if jsonStringLen(s) <= limit {
		return s
	}
	low, high := 0, min(len(s), limit)
	for low < high {
		mid := (low + high + 1) / 2
		if jsonStringLen(s[:mid]+truncationMarker) <= limit {
			low = mid
		} else {
			high = mid - 1
		}
	}
	for low > 0 && low < len(s) && !utf8.RuneStart(s[low]) {
		low--
	}
	return s[:low] + truncationMarker
}

func truncateLine(head, fields map[string]any, limit int) ([]byte, error) {
	msg, _ := head["msg"].(string)
	kept := maps.Clone(head)
	kept["msg"] = truncateString(msg, limit/2)
	kept["truncated"] = true
	encoded, err := json.Marshal(kept)
	if err != nil {
		return nil, err
	}
	size := len(encoded)

	sizes := make(map[string]int, len(fields))
	for k, v := range fields {
		if _, taken := kept[k]; taken {
			continue
		}
		value, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		sizes[k] = len(value)
	}
	smallestFirst := slices.SortedFunc(maps.Keys(sizes), func(a, b string) int {
		return cmp.Or(cmp.Compare(sizes[a], sizes[b]), cmp.Compare(a, b))
	})

	for _, k := range smallestFirst {
		overhead := jsonStringLen(k) + len(":,")
		room := limit - size - overhead
		if sizes[k] <= room {
			kept[k] = fields[k]
			size += overhead + sizes[k]
			continue
		}
		str, ok := fields[k].(string)
		if !ok || room < 2*len(truncationMarker) {
			continue
		}
		str = truncateString(str, room)
		kept[k] = str
		size += overhead + jsonStringLen(str)
	}
	return json.Marshal(kept)
}

func (s *lokiSink) flushLocked() error {
	if len(s.pending) == 0 {
		return nil
	}
	pending := s.pending
	s.pending, s.size = nil, 0

	body, err := s.encode(pending)
	if err != nil {
		return fmt.Errorf("loki: encode: %w", err)
	}
	req, err := http.NewRequest(http.MethodPost, s.pushURL, body)
	if err != nil {
		return fmt.Errorf("loki: build request: %w", err)
	}
	s.setHeaders(req)

	resp, err := s.client.Do(req)
	if err != nil {
		return fmt.Errorf("loki: post: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, resp.Body)

	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("loki: unexpected status %d", resp.StatusCode)
	}
	return nil
}

func (s *lokiSink) encode(records []lokiRecord) (*bytes.Buffer, error) {
	streams, err := groupStreams(records)
	if err != nil {
		return nil, err
	}
	payload, err := json.Marshal(map[string]any{"streams": streams})
	if err != nil {
		return nil, err
	}
	if s.cfg.DisableGzip {
		return bytes.NewBuffer(payload), nil
	}

	compressed := new(bytes.Buffer)
	writer := gzip.NewWriter(compressed)
	if _, err := writer.Write(payload); err != nil {
		return nil, err
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	return compressed, nil
}

func groupStreams(records []lokiRecord) ([]*lokiStream, error) {
	slices.SortStableFunc(records, func(a, b lokiRecord) int {
		return cmp.Compare(a.at, b.at)
	})

	var streams []*lokiStream
	byKey := make(map[string]*lokiStream)
	for _, record := range records {
		key, err := json.Marshal(record.labels)
		if err != nil {
			return nil, err
		}
		stream, ok := byKey[string(key)]
		if !ok {
			stream = &lokiStream{Stream: record.labels}
			byKey[string(key)] = stream
			streams = append(streams, stream)
		}
		value := []any{strconv.FormatInt(record.at, 10), record.line}
		if len(record.metadata) > 0 {
			value = append(value, record.metadata)
		}
		stream.Values = append(stream.Values, value)
	}
	return streams, nil
}

func (s *lokiSink) setHeaders(req *http.Request) {
	req.Header.Set("Content-Type", "application/json")
	if !s.cfg.DisableGzip {
		req.Header.Set("Content-Encoding", "gzip")
	}
	if s.cfg.TenantID != "" {
		req.Header.Set("X-Scope-OrgID", s.cfg.TenantID)
	}
	switch {
	case s.cfg.BearerToken != "":
		req.Header.Set("Authorization", "Bearer "+s.cfg.BearerToken)
	case s.cfg.Username != "" || s.cfg.Password != "":
		req.SetBasicAuth(s.cfg.Username, s.cfg.Password)
	}
}
