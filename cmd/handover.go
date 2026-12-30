package main

import (
	"context"

	"github.com/go-logr/logr"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
)

// quietHandover returns log without the manager's error "leader election lost" once ctx is
// done. A replica that shuts down gives the leadership up on purpose, after its work has
// finished, and controller-runtime sometimes reports that as an error. Losing it at any
// other time stays an error, and stops the operator.
//
// When the leadership is free, all waiting replicas try to get it at the same moment, and the
// API server refuses all but the first. client-go reports that as an error, but it is how the
// election is meant to work.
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
	if msg == "Failed to update lease" && apierrors.IsConflict(err) {
		s.Info(0, "another replica changed the lease first; trying again", append(keysAndValues, "cause", err.Error())...)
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
