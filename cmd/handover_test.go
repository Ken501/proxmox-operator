package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/go-logr/logr/funcr"
)

func TestQuietHandover(t *testing.T) {
	var out strings.Builder
	ctx, cancel := context.WithCancel(context.Background())
	log := quietHandover(ctx, funcr.New(func(_, args string) { out.WriteString(args) }, funcr.Options{})).WithName("manager").WithValues("a", 1)
	lost := errors.New("leader election lost")

	log.Error(lost, "lost while running")
	cancel()
	log.Error(lost, "error received after stop sequence was engaged")
	log.Error(errors.New("other"), "another error")
	log.Info("a message")
	for want, shown := range map[string]bool{"lost while running": true, "stop sequence": false, "another error": true, "a message": true} {
		if strings.Contains(out.String(), want) != shown {
			t.Errorf("%q shown = %v, want %v:\n%s", want, !shown, shown, out.String())
		}
	}
}
