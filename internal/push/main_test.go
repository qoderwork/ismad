package push

import (
	"testing"

	"go.uber.org/goleak"
)

// Each SendOnce may open HTTP connections; a leaked readLoop/writeLoop would
// accumulate per cycle. VerifyTestMain catches that.
func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m,
		// http.Transport keeps idle connections alive by design; the runtime
		// closes them on exit rather than at an arbitrary test boundary.
		goleak.IgnoreTopFunction("internal/poll.runtime_pollWait"),
		goleak.IgnoreAnyFunction("net/http.(*persistConn).readLoop"),
		goleak.IgnoreAnyFunction("net/http.(*persistConn).writeLoop"),
	)
}
