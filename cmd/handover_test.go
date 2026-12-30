package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/go-logr/logr/funcr"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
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
	conflict := apierrors.NewConflict(schema.GroupResource{Resource: "leases"}, "operator", errors.New("the object has been modified"))
	log.Error(conflict, "Failed to update lease")
	log.Error(errors.New("no route to host"), "Failed to update lease", "lock", "unreachable")
	log.Error(conflict, "another conflict")
	for want, shown := range map[string]bool{"lost while running": true, "stop sequence": false, "another error": true, "a message": true,
		"another replica changed the lease first": true, `"lock"="unreachable"`: true, "another conflict": true} {
		if strings.Contains(out.String(), want) != shown {
			t.Errorf("%q shown = %v, want %v:\n%s", want, !shown, shown, out.String())
		}
	}
	if n := strings.Count(out.String(), "Failed to update lease"); n != 1 {
		t.Errorf("%d errors about the lease, want only the one that isn't a race:\n%s", n, out.String())
	}
}
