package collector

import (
	"testing"

	"go.uber.org/goleak"
)

// collectAll fans work out to a bounded pool; every worker must return.
func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m)
}
