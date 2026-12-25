package logger

import (
	"log/slog"
	"net/http"
	"time"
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

type lokiSink struct {
	cfg    LokiConfig
	client *http.Client
}

func newLokiSink(cfg LokiConfig) *lokiSink {
	return &lokiSink{cfg: cfg, client: &http.Client{}}
}

func (s *lokiSink) Handle(slog.Level, time.Time, string, map[string]any) error {
	return nil
}

func (s *lokiSink) Close() error {
	return nil
}
