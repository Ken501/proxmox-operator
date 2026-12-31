package controller

import (
	"testing"
	"time"

	ctrl "sigs.k8s.io/controller-runtime"
)

// However often passes fail, the next one comes within maxRetry, and the first ones come at once.
func TestRetrySoon(t *testing.T) {
	limit := options().RateLimiter
	for i := range 100 {
		wait := limit.When(ctrl.Request{})
		if i < 5 && wait > time.Second || wait > maxRetry {
			t.Fatalf("retry %d comes after %s", i+1, wait)
		}
		if i == 99 && wait < maxRetry {
			t.Errorf("retry %d comes after %s already, want %s", i+1, wait, maxRetry)
		}
	}
}
