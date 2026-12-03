package logx

import "go.uber.org/zap"

// NewNop returns a Logger that discards everything. It is used by tests that
// exercise the daemon loop but provoke deliberate panics: a real logger dumps
// a full stack trace per collector, burying the test verdict in CI logs.
func NewNop() *Logger {
	lg := &Logger{}
	lg.current.Store(zap.NewNop())
	return lg
}
