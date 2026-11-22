package deployenv_test

import (
	"strings"
	"testing"

	"gitlab.internal/tuan.quang.tran/aioz-common/deployenv"
)

// Dashboards select the label by exact match, so a near miss must fail
// startup rather than ship records nothing finds.
func TestValidateRejectsANearMiss(t *testing.T) {
	for _, bad := range []string{"prod", "stag", "Production", "production ", "dev"} {
		t.Run(bad, func(t *testing.T) {
			err := deployenv.Validate(deployenv.InfoEnvSetting, bad)
			if err == nil {
				t.Fatalf("Validate accepted %q", bad)
			}
			if !strings.Contains(err.Error(), deployenv.InfoEnvSetting) {
				t.Errorf("error does not name the setting: %v", err)
			}
		})
	}
}
