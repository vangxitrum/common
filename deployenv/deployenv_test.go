package deployenv_test

import (
	"strings"
	"testing"

	"gitlab.internal/tuan.quang.tran/aioz-common/deployenv"
)

func TestResolve(t *testing.T) {
	tests := []struct {
		name      string
		deployEnv string
		file      string
		want      string
	}{
		{name: "both blank", want: ""},
		{name: "blank keeps the file", file: "production", want: "production"},
		{
			name:      "variable wins over the file",
			deployEnv: "staging",
			file:      "production",
			want:      "staging",
		},
		{name: "variable alone", deployEnv: "production", want: "production"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(deployenv.Variable, tt.deployEnv)

			got, err := deployenv.Resolve("log.elasticsearch.env", tt.file)
			if err != nil {
				t.Fatalf("Resolve: %v", err)
			}
			if got != tt.want {
				t.Errorf("Resolve = %q, want %q", got, tt.want)
			}
		})
	}
}

// Dashboards select the label by exact match, so a near miss must fail
// startup rather than ship records nothing finds.
func TestResolveRejectsUnknownVariable(t *testing.T) {
	for _, bad := range []string{"prod", "stag", "Production", "production ", "dev"} {
		t.Run(bad, func(t *testing.T) {
			t.Setenv(deployenv.Variable, bad)

			_, err := deployenv.Resolve("log.elasticsearch.env", "production")
			if err == nil {
				t.Fatalf("Resolve accepted DEPLOY_ENV=%q", bad)
			}
			if !strings.Contains(err.Error(), deployenv.Variable) {
				t.Errorf("error does not name %s: %v", deployenv.Variable, err)
			}
		})
	}
}

func TestResolveRejectsUnknownFileValue(t *testing.T) {
	t.Setenv(deployenv.Variable, "")

	_, err := deployenv.Resolve("metrics.env", "prod")
	if err == nil {
		t.Fatal("Resolve accepted metrics.env=prod")
	}
	if !strings.Contains(err.Error(), "metrics.env") {
		t.Errorf("error does not name the setting: %v", err)
	}
}

// The host monitoring agent's variable is not the deployment label: a
// service must not pick it up.
func TestLookupIgnoresAIOZEnv(t *testing.T) {
	t.Setenv(deployenv.Variable, "")
	t.Setenv("AIOZ_ENV", "production")

	got, err := deployenv.Lookup()
	if err != nil {
		t.Fatalf("Lookup: %v", err)
	}
	if got != "" {
		t.Errorf("Lookup = %q, want blank: AIOZ_ENV is the host agent's", got)
	}
}
