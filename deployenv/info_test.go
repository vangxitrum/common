package deployenv

import (
	"os"
	"testing"
)

// The deploy owns env: DEPLOY_ENV wins over debug.info.env, a blank instance
// becomes the hostname, and the rest passes through.
func TestInfoResolve(t *testing.T) {
	t.Setenv(Variable, "staging")

	got, err := Info{Service: "svc", Env: "production", Role: "api"}.Resolve()
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	host, _ := os.Hostname()
	want := Info{Service: "svc", Env: "staging", Role: "api", Instance: host}
	if got != want {
		t.Errorf("Resolve = %+v, want %+v", got, want)
	}

	got, err = Info{Instance: "replica-2"}.Resolve()
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if got.Instance != "replica-2" {
		t.Errorf("a set instance must be kept, got %q", got.Instance)
	}
}

func TestInfoResolveRejectsAnUnknownEnv(t *testing.T) {
	t.Setenv(Variable, "")

	if _, err := (Info{Env: "prod"}).Resolve(); err == nil {
		t.Fatal("Resolve accepted env \"prod\"")
	}
}

func TestParseContainerID(t *testing.T) {
	const id = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

	for name, tc := range map[string]struct {
		in   string
		want string
	}{
		"cgroup v1":       {"12:cpu:/docker/" + id, "0123456789ab"},
		"cgroup v2 scope": {"0::/system.slice/docker-" + id + ".scope", "0123456789ab"},
		"cri-containerd":  {"0::/kubepods/cri-containerd-" + id + ".scope", "0123456789ab"},
		"not a container": {"0::/user.slice/user-1000.slice", ""},
		"too short":       {"0::/docker/abc", ""},
		"not hex":         {"0::/docker/" + "z" + id[1:], ""},
		"empty":           {"", ""},
	} {
		t.Run(name, func(t *testing.T) {
			if got := parseContainerID(tc.in); got != tc.want {
				t.Errorf("parseContainerID = %q, want %q", got, tc.want)
			}
		})
	}
}
