// Package deployenv reads the deployment label a process runs under:
// staging or production, from the DEPLOY_ENV environment variable.
//
// The label is the one telemetry setting the deploy owns rather than the
// service's config file. It is the same for every service on a host, and
// dashboards and saved searches select it by exact match, so logging and
// telemetry both take it from here: a deployment cannot label its log
// documents one thing and its series another.
//
// It deliberately does not read the host monitoring agent's AIOZ_ENV. That
// value belongs to the agent and is outside the service's control; a host
// exporting "prod" would otherwise label records no filter finds, or fail
// every container at boot.
package deployenv

import (
	"os"
	"strings"

	"github.com/zeebo/errs/v2"
)

// Variable is the environment variable the label is read from.
const Variable = "DEPLOY_ENV"

const (
	// Staging labels a staging deployment.
	Staging = "staging"
	// Production labels a production deployment.
	Production = "production"
)

// Error is the error class for the deployenv package.
var Error = errs.Tag("deployenv")

// Values returns the accepted labels besides blank.
func Values() []string {
	return []string{Staging, Production}
}

// Validate reports whether value is an accepted label. Blank is accepted and
// means no label. setting names the key or variable value came from, so the
// error points at what to fix.
func Validate(setting, value string) error {
	switch value {
	case "", Staging, Production:
		return nil
	}
	return Error.Errorf("%s must be %s, or blank; got %q",
		setting, strings.Join(Values(), " or "), value)
}

// Lookup returns DEPLOY_ENV, blank when it is unset. Any value other than
// blank, staging or production is an error, so a typo fails startup instead
// of shipping records under a label nothing selects.
func Lookup() (string, error) {
	value := os.Getenv(Variable)
	if err := Validate(Variable, value); err != nil {
		return "", err
	}
	return value, nil
}

// Resolve returns the label a process runs under, given the value its config
// file set at setting: DEPLOY_ENV when it is set, the file's value when it is
// blank. Both are validated, so the result is always blank, staging or
// production.
func Resolve(setting, fileValue string) (string, error) {
	value, err := Lookup()
	if err != nil {
		return "", err
	}
	if value != "" {
		return value, nil
	}
	if err := Validate(setting, fileValue); err != nil {
		return "", err
	}
	return fileValue, nil
}
