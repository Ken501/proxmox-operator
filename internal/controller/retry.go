package controller

import (
	"time"

	"k8s.io/client-go/util/workqueue"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

// maxRetry is how long a pass that failed waits at most before the next one. A pass can fail because
// of one VM or host of many, and the others must not wait for it. After an outage, the operator
// also goes on this soon.
const maxRetry = time.Minute

// options are those of every controller. The wait doubles from a few milliseconds up to maxRetry;
// controller-runtime would go on to 17 minutes.
func options() controller.Options {
	return controller.Options{
		RateLimiter: workqueue.NewTypedItemExponentialFailureRateLimiter[reconcile.Request](5*time.Millisecond, maxRetry),
	}
}
