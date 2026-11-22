// Package deployenv holds the deployment label a process runs under, staging
// or production, and Info, the record its logs and metrics are labeled from.
//
// The label is configured as debug.info.env and nowhere else: no environment
// variable overrides it. Dashboards and saved searches select it by exact
// match, so logging and the debug server both take it from Info: a deployment
// cannot label its log documents one thing and its series another.
package deployenv

import (
	"strings"

	"github.com/zeebo/errs/v2"
)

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
// means no label. setting names the key value came from, so the error points
// at what to fix. Any other value is an error, so a typo fails startup instead
// of shipping records under a label nothing selects.
func Validate(setting, value string) error {
	switch value {
	case "", Staging, Production:
		return nil
	}
	return Error.Errorf("%s must be %s, or blank; got %q",
		setting, strings.Join(Values(), " or "), value)
}
