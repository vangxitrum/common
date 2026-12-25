// Package logging builds the process logger from its own configuration.
//
// The Config lives here, next to the code that consumes it, rather than in a
// central config package: a package owns its settings, and the root Config
// composes them.
package logging

import (
	"io"
	"log/slog"
	"net/url"
	"os"
	"strings"
	"time"

	"gitlab.internal/tuan.quang.tran/aioz-common/deployenv"
	logger "gitlab.internal/tuan.quang.tran/aioz-common/logger"
)

// Config configures the process logger. It mirrors logger.Config, flattened,
// because aioz-config cannot bind pointer fields: each optional sink is gated
// by its own Enabled flag instead.
type Config struct {
	Level           string `help:"minimum level: debug, info, warn, error" default:"info"  devDefault:"debug" user:"true"`
	Format          string `help:"encoding: text or json"                  default:"text"                     user:"true" releaseDefault:"json"`
	AddSource       bool   `help:"annotate records with source file:line"  default:"false" devDefault:"true"`
	AsyncBufferSize int    `help:"records buffered before dropping starts" default:"4096"`

	Redact []string `help:"attribute keys whose values are logged as [redacted], beyond the built-in password, token, authorization, cookie and api_key family" default:""`

	Output      string `help:"where the console format is written: stdout, stderr, or a file path"                                                            default:""`
	CustomLevel string `help:"per-component minimum levels as COMPONENT=LEVEL pairs, e.g. audit=warn,relay=error; a component is the \"component\" attribute" default:""`

	StacktraceLevel string `help:"attach the call stack of the log statement, as \"callstack\", to every record at or above this level (debug, info, warn, error, critical); blank disables it" default:""`

	File          FileConfig
	Graylog       GraylogConfig
	Elasticsearch ElasticsearchConfig
	Loki          LokiConfig
	Sampling      SamplingConfig
}

// FileConfig configures the rotating file sink.
type FileConfig struct {
	Enabled       bool          `help:"write logs to a file as well as stdout"          default:"false"`
	Path          string        `help:"log file path"                                   default:"$CONFDIR/logs/service.log" path:"true"`
	Format        string        `help:"file encoding: text or json"                     default:"json"`
	BufferSize    int           `help:"write buffer size in bytes"                      default:"65536"`
	FlushInterval time.Duration `help:"how often the buffer is flushed"                 default:"5s"`
	MaxSize       int64         `help:"rotate once the file exceeds this size in bytes" default:"104857600"`
	MaxBackups    int           `help:"rotated files to keep; 0 keeps all"              default:"7"`
}

// GraylogConfig configures the GELF HTTP sink.
type GraylogConfig struct {
	Enabled     bool          `help:"ship logs to Graylog"                     default:"false"`
	URL         string        `help:"GELF HTTP input endpoint"                 default:""`
	Facility    string        `help:"syslog facility name"                     default:"aioz"`
	Service     string        `help:"GELF host field; blank uses the hostname" default:""`
	Timeout     time.Duration `help:"HTTP request timeout"                     default:"5s"`
	IndexFields []string      `help:"attributes to index; blank sends all"     default:""`
}

// ElasticsearchConfig configures the Elasticsearch bulk sink.
type ElasticsearchConfig struct {
	Enabled       bool          `help:"ship logs to Elasticsearch"                                                                                                   default:"false"`
	URL           string        `help:"Elasticsearch base URL, no path"                                                                                              default:""                  noflag:"true"`
	DataStream    string        `help:"target data stream; should match the logs-aioz-* index template"                                                              default:"logs-aioz-default"`
	BearerToken   string        `help:"bearer token, for a proxy that swaps in the real credentials"                                                                 default:""                  noflag:"true" user:"true"`
	APIKey        string        `help:"Elasticsearch API key, when talking to it directly"                                                                           default:""                                user:"true"`
	Username      string        `help:"basic auth username"                                                                                                          default:""                                user:"true"`
	Password      string        `help:"basic auth password"                                                                                                          default:""                                user:"true"`
	BatchSize     int           `help:"records buffered before a bulk flush"                                                                                         default:"500"`
	FlushInterval time.Duration `help:"how often a partial batch is flushed anyway"                                                                                  default:"5s"`
	Timeout       time.Duration `help:"HTTP request timeout"                                                                                                         default:"10s"`
	IndexFields   []string      `help:"attributes to index for search; every other attribute still ships, under log.extra, unmapped; blank indexes service and role" default:""`
	// service.name, service.role and service.environment are not set here:
	// they come from the process's deployenv.Info (debug.info), passed with
	// WithInfo, so its logs and its metrics carry the same values.
}

type LokiConfig struct {
	Enabled            bool          `help:"ship logs to Loki"                                                                        default:"false"`
	URL                string        `help:"Loki base URL; the sink appends /loki/api/v1/push"                                        default:""        noflag:"true"`
	BearerToken        string        `help:"bearer token, for a proxy that checks it in front of Loki"                                default:""        noflag:"true" user:"true"`
	Username           string        `help:"basic auth username"                                                                      default:""        user:"true"`
	Password           string        `help:"basic auth password"                                                                      default:""        user:"true"`
	TenantID           string        `help:"tenant sent as X-Scope-OrgID; blank sends no header"                                      default:""`
	BatchSize          int           `help:"records buffered before a push"                                                           default:"500"`
	MaxBatchBytes      int           `help:"bytes buffered before a push"                                                             default:"1048576"`
	MaxLineBytes       int           `help:"longest log line in bytes; a longer one is truncated"                                     default:"262144"`
	FlushInterval      time.Duration `help:"how often a partial batch is pushed anyway"                                               default:"5s"`
	Timeout            time.Duration `help:"HTTP request timeout"                                                                     default:"10s"`
	StreamLabels       []string      `help:"attributes promoted to stream labels, low-cardinality only; blank promotes component"     default:""`
	StructuredMetadata bool          `help:"attach trace_id, source, error and request fields as structured metadata; needs Loki 3.x" default:"true"`
	DisableGzip        bool          `help:"send push bodies uncompressed"                                                            default:"false"`
}

// SamplingConfig configures per-level count sampling.
type SamplingConfig struct {
	Enabled    bool          `help:"rate limit repetitive records"            default:"false"`
	Tick       time.Duration `help:"sampling window"                          default:"1s"`
	Initial    int           `help:"records that always pass per window"      default:"100"`
	Thereafter int           `help:"after the burst, every Nth record passes" default:"100"`
}

// levels maps every accepted level name to its slog.Level. It is the one
// source of truth for parsing and for shell completion, so the two cannot
// drift apart.
var levels = map[string]slog.Level{
	"debug":    slog.LevelDebug,
	"info":     slog.LevelInfo,
	"warn":     slog.LevelWarn,
	"warning":  slog.LevelWarn,
	"error":    slog.LevelError,
	"critical": logger.LevelCritical,
}

// formats maps every accepted encoding name to its logger.Format.
var formats = map[string]logger.Format{
	"text": logger.FormatText,
	"json": logger.FormatJSON,
}

// Environments returns the values service.environment can take besides
// blank, which writes no field. The value comes from deployenv.Info.
func Environments() []string {
	return deployenv.Values()
}

// Levels returns the level names to suggest, in increasing severity. The
// aliases ParseLevel also accepts are left out: one spelling per level is what
// should be offered.
func Levels() []string {
	return []string{"debug", "info", "warn", "error", "critical"}
}

// Formats returns the encoding names to suggest.
func Formats() []string {
	return []string{"text", "json"}
}

// ParseLevel converts a configured level name into a slog.Level.
//
// The level is a string in the config rather than a slog.Level because
// aioz-config binds only int, int64, uint, uint64, float64, string, bool,
// time.Duration and []string; any other field type panics at bind time.
func ParseLevel(name string) (slog.Level, error) {
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" {
		return slog.LevelInfo, nil
	}
	if level, ok := levels[name]; ok {
		return level, nil
	}
	return 0, Error.Errorf("unknown log level %q: want one of %s",
		name, strings.Join(Levels(), ", "))
}

// ParseFormat converts a configured encoding name into a logger.Format.
func ParseFormat(name string) (logger.Format, error) {
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" {
		return logger.FormatText, nil
	}
	if format, ok := formats[name]; ok {
		return format, nil
	}
	return 0, Error.Errorf("unknown log format %q: want one of %s",
		name, strings.Join(Formats(), ", "))
}

// ParseStacktraceLevel parses Config.StacktraceLevel: a level name, or blank
// for no automatic call stack at all. It returns nil when disabled, which is
// what logger.Config.StacktraceLevel takes.
func ParseStacktraceLevel(name string) (slog.Leveler, error) {
	if strings.TrimSpace(name) == "" {
		return nil, nil
	}
	level, err := ParseLevel(name)
	if err != nil {
		return nil, Error.Errorf("stacktrace level: %v", err)
	}
	return level, nil
}

// ParseCustomLevel parses COMPONENT=LEVEL pairs separated by commas.
func ParseCustomLevel(spec string) (map[string]slog.Level, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return nil, nil
	}
	levels := make(map[string]slog.Level)
	for _, pair := range strings.Split(spec, ",") {
		pair = strings.TrimSpace(pair)
		if pair == "" {
			continue
		}
		name, value, ok := strings.Cut(pair, "=")
		name, value = strings.TrimSpace(name), strings.TrimSpace(value)
		if !ok || name == "" {
			return nil, Error.Errorf(
				"custom level %q: want COMPONENT=LEVEL",
				pair,
			)
		}
		level, err := ParseLevel(value)
		if err != nil {
			return nil, Error.Errorf("custom level %q: %v", pair, err)
		}
		levels[name] = level
	}
	return levels, nil
}

// openOutput resolves Output to a writer: empty or stdout is the handler's
// default, stderr is os.Stderr, anything else is a file appended to. The file
// is the process's console and stays open for the life of the process.
func openOutput(output string) (io.Writer, error) {
	switch strings.TrimSpace(output) {
	case "", "stdout":
		return nil, nil
	case "stderr":
		return os.Stderr, nil
	default:
		f, err := os.OpenFile(
			output,
			os.O_CREATE|os.O_WRONLY|os.O_APPEND,
			0o644,
		)
		if err != nil {
			return nil, Error.Wrap(err)
		}
		return f, nil
	}
}

// Validate reports settings that bind and parse but cannot work.
func (c Config) Validate() error {
	if _, err := ParseLevel(c.Level); err != nil {
		return err
	}
	if _, err := ParseFormat(c.Format); err != nil {
		return err
	}
	if _, err := ParseCustomLevel(c.CustomLevel); err != nil {
		return err
	}
	if _, err := ParseStacktraceLevel(c.StacktraceLevel); err != nil {
		return err
	}
	if c.Elasticsearch.Enabled {
		if c.Elasticsearch.URL == "" {
			return Error.Errorf(
				"log.elasticsearch.url is required when log.elasticsearch.enabled is true",
			)
		}
		if !strings.HasPrefix(c.Elasticsearch.URL, "http://") &&
			!strings.HasPrefix(c.Elasticsearch.URL, "https://") {
			// Without a scheme the sink builds a request that cannot be sent,
			// and the failure arrives once per flush, at the transport, with
			// nothing in the configuration to point at.
			return Error.Errorf(
				"log.elasticsearch.url must start with http:// or https://",
			)
		}
		if strings.HasSuffix(
			strings.TrimSuffix(c.Elasticsearch.URL, "/"),
			"/_bulk",
		) {
			return Error.Errorf(
				"log.elasticsearch.url is the base URL; the sink appends /_bulk itself",
			)
		}
	}
	if c.Loki.Enabled {
		if err := c.Loki.validate(); err != nil {
			return err
		}
	}
	if c.File.Enabled {
		if c.File.Path == "" {
			return Error.Errorf(
				"log.file.path is required when log.file.enabled is true",
			)
		}
		if _, err := ParseFormat(c.File.Format); err != nil {
			return Error.Wrap(err)
		}
	}
	if c.Graylog.Enabled && c.Graylog.URL == "" {
		return Error.Errorf(
			"log.graylog.url is required when log.graylog.enabled is true",
		)
	}
	return nil
}

// Bootstrap returns the logger used before the configuration is loaded. It
// writes plain text to stderr and is handed to config.Load with WithLogger, so
// that problems reading the config file are reported by something other than
// the logger that config file is supposed to configure.
func Bootstrap() *slog.Logger {
	return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{
		Level:       slog.LevelInfo,
		ReplaceAttr: RedactAttr(),
	}))
}

// Option adjusts what New builds, for the parts of a handler that are not
// this section's configuration: a writer the process holds, or the process
// identity it shares with its metrics.
type Option func(*options)

type options struct {
	output io.Writer
	info   deployenv.Info
}

// WithOutput sends the console format to w instead of os.Stdout.
//
// Config.Output covers stdout, stderr and a file path; this is for a writer
// the process already holds - a test's buffer, or io.Discard for a process
// that wants the handler for its sinks alone.
func WithOutput(w io.Writer) Option {
	return func(o *options) { o.output = w }
}

// WithInfo labels shipped documents with what this process is - usually
// debug.Config.Info, the record its /metrics series carry too:
// service.name (and Graylog's service when log.graylog.service is blank)
// from Service, service.role from Role, service.environment from Env.
// New resolves it, so a bad Env fails New as it fails the debug server's Run.
//
// Without it a document's service.name is the hostname, and it has no role
// and no environment.
func WithInfo(info deployenv.Info) Option {
	return func(o *options) { o.info = info }
}

// New builds the real logger. The returned LevelVar is what the debug server's
// /logging endpoint mutates, so the level can be retuned at runtime without a
// restart; the returned Handler must be Shutdown before exit or buffered
// records are lost.
func New(cfg Config, opts ...Option) (*logger.Handler, *slog.LevelVar, error) {
	var o options
	for _, opt := range opts {
		opt(&o)
	}
	info, err := o.info.Resolve()
	if err != nil {
		return nil, nil, Error.Wrap(err)
	}
	hostname, _ := os.Hostname()
	service := info.Service
	if service == "" {
		service = hostname
	}

	level, err := ParseLevel(cfg.Level)
	if err != nil {
		return nil, nil, Error.Wrap(err)
	}
	levelVar := new(slog.LevelVar)
	levelVar.Set(level)

	format, err := ParseFormat(cfg.Format)
	if err != nil {
		return nil, nil, Error.Wrap(err)
	}
	componentLevels, err := ParseCustomLevel(cfg.CustomLevel)
	if err != nil {
		return nil, nil, err
	}
	output, err := openOutput(cfg.Output)
	if err != nil {
		return nil, nil, err
	}
	stacktraceLevel, err := ParseStacktraceLevel(cfg.StacktraceLevel)
	if err != nil {
		return nil, nil, err
	}

	// Level is the LevelVar itself, not its current value, so /logging takes
	// effect on the running handler.
	lc := logger.Config{
		Level:           levelVar,
		Format:          format,
		AddSource:       cfg.AddSource,
		AsyncBufferSize: cfg.AsyncBufferSize,
		ReplaceAttr:     RedactAttr(cfg.Redact...),
		Output:          output,
		ComponentLevels: componentLevels,
		StacktraceLevel: stacktraceLevel,
		Service:         info.Service,
		Role:            info.Role,
		Env:             info.Env,
	}

	if cfg.File.Enabled {
		fileFormat, err := ParseFormat(cfg.File.Format)
		if err != nil {
			return nil, nil, Error.Wrap(err)
		}
		lc.File = &logger.FileConfig{
			Path:          cfg.File.Path,
			Format:        fileFormat,
			BufferSize:    cfg.File.BufferSize,
			FlushInterval: cfg.File.FlushInterval,
			MaxSize:       cfg.File.MaxSize,
			MaxBackups:    cfg.File.MaxBackups,
		}
	}

	if o.output != nil {
		lc.Output = o.output
	}

	if cfg.Graylog.Enabled {
		graylogService := cfg.Graylog.Service
		if graylogService == "" {
			graylogService = service
		}
		lc.Graylog = &logger.GraylogConfig{
			URL:         cfg.Graylog.URL,
			Facility:    cfg.Graylog.Facility,
			Service:     graylogService,
			Timeout:     cfg.Graylog.Timeout,
			IndexFields: cfg.Graylog.IndexFields,
		}
	}

	if cfg.Elasticsearch.Enabled {
		lc.Elasticsearch = &logger.ElasticsearchConfig{
			URL:           cfg.Elasticsearch.URL,
			DataStream:    cfg.Elasticsearch.DataStream,
			BearerToken:   cfg.Elasticsearch.BearerToken,
			APIKey:        cfg.Elasticsearch.APIKey,
			Username:      cfg.Elasticsearch.Username,
			Password:      cfg.Elasticsearch.Password,
			BatchSize:     cfg.Elasticsearch.BatchSize,
			FlushInterval: cfg.Elasticsearch.FlushInterval,
			Timeout:       cfg.Elasticsearch.Timeout,
			IndexFields:   cfg.Elasticsearch.IndexFields,
			Service:       service,
			Role:          info.Role,
			Env:           info.Env,
			Host:          hostname,
		}
	}

	if cfg.Loki.Enabled {
		structuredMetadata := cfg.Loki.StructuredMetadata
		lc.Loki = &logger.LokiConfig{
			URL:                cfg.Loki.URL,
			BearerToken:        cfg.Loki.BearerToken,
			Username:           cfg.Loki.Username,
			Password:           cfg.Loki.Password,
			TenantID:           cfg.Loki.TenantID,
			BatchSize:          cfg.Loki.BatchSize,
			MaxBatchBytes:      cfg.Loki.MaxBatchBytes,
			MaxLineBytes:       cfg.Loki.MaxLineBytes,
			FlushInterval:      cfg.Loki.FlushInterval,
			Timeout:            cfg.Loki.Timeout,
			StreamLabels:       cfg.Loki.StreamLabels,
			StructuredMetadata: &structuredMetadata,
			DisableGzip:        cfg.Loki.DisableGzip,
			Service:            service,
			Role:               info.Role,
			Env:                info.Env,
			Host:               hostname,
		}
	}

	if cfg.Sampling.Enabled {
		lc.Sampling = &logger.SamplingConfig{
			Tick:       cfg.Sampling.Tick,
			Initial:    cfg.Sampling.Initial,
			Thereafter: cfg.Sampling.Thereafter,
		}
	}

	handler, err := logger.New(lc)
	if err != nil {
		return nil, nil, Error.Wrap(err)
	}
	return handler, levelVar, nil
}

func (c LokiConfig) validate() error {
	if c.URL == "" {
		return Error.Errorf(
			"log.loki.url is required when log.loki.enabled is true",
		)
	}
	base, err := url.Parse(c.URL)
	if err != nil || base.Hostname() == "" ||
		(base.Scheme != "http" && base.Scheme != "https") {
		return Error.Errorf(
			"log.loki.url must start with http:// or https:// and name a host",
		)
	}
	if strings.HasSuffix(strings.TrimRight(base.Path, "/"), "/loki/api/v1/push") {
		return Error.Errorf(
			"log.loki.url is the base URL; the sink appends /loki/api/v1/push itself",
		)
	}
	return nil
}
