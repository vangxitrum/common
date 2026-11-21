package deployenv

import (
	"os"
	"strings"
)

// InfoEnvSetting is the config key Info.Env is read from, named in errors.
const InfoEnvSetting = "debug.info.env"

// Info is what a process is: the one record its logs and its metrics are both
// labelled from, so a process cannot be one thing in Kibana and another in
// Grafana. It is configured under debug.info (stats/debug.Config embeds it)
// and handed to logging.New with logging.WithInfo.
//
// It lives here rather than in stats/debug because logging uses it too, and
// importing stats/debug from logging would pull pprof and monkit into every
// logging user and reset http.DefaultServeMux.
type Info struct {
	// Service names the service: the "app" label on every series and
	// service.name on every log document.
	Service string `json:"service" help:"service name: the app label on every series and service.name on every log document" default:""`
	// Env is the deployment: staging, production or blank. DEPLOY_ENV, when
	// set, wins (see Resolve).
	Env string `json:"env" help:"deployment: staging or production; blank writes no label; DEPLOY_ENV, when set, wins" default:""`
	// Role is what this process does within the service, such as api, core
	// or worker: the "role" label and service.role.
	Role string `json:"role" help:"what this process does, such as api or worker: the role label and service.role" default:""`
	// Instance tells replicas apart: the "instance" label. Blank resolves to
	// the hostname, which in a container is its short id.
	Instance string `json:"instance" help:"instance label; blank resolves to the hostname (a container's id) at startup" default:""`
}

// Resolve returns the record a process runs under: DEPLOY_ENV applied over
// Env (see Resolve's package function), the result validated, and a blank
// Instance filled from the hostname or the container id. Call it once at
// startup and pass the result on.
func (info Info) Resolve() (Info, error) {
	env, err := Resolve(InfoEnvSetting, info.Env)
	if err != nil {
		return Info{}, err
	}
	info.Env = env
	if info.Instance == "" {
		info.Instance = instanceID()
	}
	return info, nil
}

// instanceID is the hostname, or a container id read from /proc/self/cgroup,
// or "unknown". In containers the hostname is normally already the
// container's short id (Docker and Kubernetes both default to that), so the
// cgroup fallback only matters when the hostname has been overridden.
func instanceID() string {
	if host, err := os.Hostname(); err == nil && host != "" {
		return host
	}
	if data, err := os.ReadFile("/proc/self/cgroup"); err == nil {
		if id := parseContainerID(string(data)); id != "" {
			return id
		}
	}
	return "unknown"
}

// parseContainerID extracts a short (12-char) container id from cgroup file
// contents, if one of its path segments ends in a 64-char hex container id.
// Handles both a bare id (cgroup v1, ".../docker/<64hex>") and a
// systemd-scope-wrapped one (cgroup v2, ".../docker-<64hex>.scope" or
// "cri-containerd-<64hex>.scope").
func parseContainerID(cgroupData string) string {
	for _, line := range strings.Split(strings.TrimSpace(cgroupData), "\n") {
		idx := strings.LastIndex(line, "/")
		if idx < 0 || idx+1 >= len(line) {
			continue
		}
		segment := strings.TrimSuffix(line[idx+1:], ".scope")
		if len(segment) < 64 {
			continue
		}
		id := segment[len(segment)-64:]
		if isHex(id) {
			return id[:12]
		}
	}
	return ""
}

func isHex(s string) bool {
	for _, r := range s {
		digit := '0' <= r && r <= '9'
		hexLetter := 'a' <= r && r <= 'f'
		if !digit && !hexLetter {
			return false
		}
	}
	return true
}
