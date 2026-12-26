package main

import (
	"context"

	"github.com/go-logr/logr"
)

// quietHandover returns log without the manager's error "leader election lost" once ctx is
// done. A replica that shuts down gives the leadership up on purpose, after its work has
// finished, and controller-runtime sometimes reports that as an error. Losing it at any
// other time stays an error, and stops the operator.
func quietHandover(ctx context.Context, log logr.Logger) logr.Logger {
	return log.WithSink(handoverSink{log.GetSink(), ctx})
}

type handoverSink struct {
	logr.LogSink
	ctx context.Context // tells a shutdown from a loss
}

func (s handoverSink) Error(err error, msg string, keysAndValues ...any) {
	if s.ctx.Err() != nil && err != nil && err.Error() == "leader election lost" {
		return
	}
	s.LogSink.Error(err, msg, keysAndValues...)
}

func (s handoverSink) WithName(name string) logr.LogSink {
	return handoverSink{s.LogSink.WithName(name), s.ctx}
}

func (s handoverSink) WithValues(keysAndValues ...any) logr.LogSink {
	return handoverSink{s.LogSink.WithValues(keysAndValues...), s.ctx}
}
