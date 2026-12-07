package grpcapi

import (
	"github.com/spacemonkeygo/monkit/v3"
	"github.com/zeebo/errs/v2"
)

// Error tags every failure this package produces.
var Error = errs.Tag("grpcapi")

// mon registers this package's metrics into monkit.Default, which is the
// registry the debug server exposes on /metrics and /mon/.
var mon = monkit.Package()
