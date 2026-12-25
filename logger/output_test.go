package logger

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func writeOutputs(t *testing.T, format Format, record slog.Record) map[string]string {
	t.Helper()

	var console bytes.Buffer
	path := filepath.Join(t.TempDir(), "service.log")
	h, err := New(Config{
		Level:  slog.LevelDebug,
		Format: format,
		Output: &console,
		File:   &FileConfig{Path: path, Format: format},
	})
	require.NoError(t, err)
	require.NoError(t, h.Handle(context.Background(), record))
	require.NoError(t, h.Shutdown(context.Background()))

	file, err := os.ReadFile(path)
	require.NoError(t, err)
	return map[string]string{"console": console.String(), "file": string(file)}
}

func decodeLine(t *testing.T, line string) map[string]any {
	t.Helper()

	var decoded map[string]any
	require.NoError(t, json.Unmarshal([]byte(line), &decoded), line)
	return decoded
}

func TestOutputTimestampsAreUTC(t *testing.T) {
	t.Parallel()

	saigon, err := time.LoadLocation("Asia/Ho_Chi_Minh")
	require.NoError(t, err)
	instant := time.Date(2026, time.March, 1, 20, 30, 45, 123456789, time.UTC)

	for name, zone := range map[string]*time.Location{
		"fixed zone":       time.FixedZone("UTC+7", 7*3600),
		"Asia/Ho_Chi_Minh": saigon,
		"process local":    time.Local,
	} {
		record := slog.NewRecord(instant.In(zone), slog.LevelInfo, "event", 0)

		for output, line := range writeOutputs(t, FormatJSON, record) {
			t.Run(name+"/json "+output, func(t *testing.T) {
				t.Parallel()

				stamp, ok := decodeLine(t, line)["time"].(string)
				require.True(t, ok, line)
				parsed, err := time.Parse(time.RFC3339Nano, stamp)
				require.NoError(t, err)
				require.True(t, parsed.Equal(instant), stamp)
				require.True(t, strings.HasSuffix(stamp, "Z"), "want a UTC timestamp, got %q", stamp)
			})
		}

		for output, line := range writeOutputs(t, FormatText, record) {
			t.Run(name+"/text "+output, func(t *testing.T) {
				t.Parallel()

				require.Contains(t, line, "[2026-03-01 20:30:45.123]")
			})
		}
	}
}

func TestOutputLevelNames(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		level slog.Level
		full  string
		short string
	}{
		{slog.LevelDebug, "DEBUG", "DBG"},
		{slog.LevelInfo, "INFO", "INF"},
		{slog.LevelWarn, "WARN", "WRN"},
		{slog.LevelError, "ERROR", "ERR"},
		{LevelCritical, "CRITICAL", "CRT"},
	} {
		record := slog.NewRecord(time.Now(), tc.level, "event", 0)

		for output, line := range writeOutputs(t, FormatJSON, record) {
			t.Run(tc.full+"/json "+output, func(t *testing.T) {
				t.Parallel()

				require.Equal(t, tc.full, decodeLine(t, line)["level"])
			})
		}

		t.Run(tc.full+"/text console", func(t *testing.T) {
			t.Parallel()

			line := writeOutputs(t, FormatText, record)["console"]
			require.Contains(t, line, tc.short)
			require.NotContains(t, line, tc.full)
		})
	}
}
