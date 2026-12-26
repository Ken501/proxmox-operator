package controller

import (
	"context"
	"errors"

	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

// quietShutdown leaves out the errors of passes that the operator's shutdown interrupts:
// nothing is wrong, and the replica that takes over does the work.
func quietShutdown(r reconcile.Reconciler) reconcile.Reconciler {
	return reconcile.Func(func(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
		res, err := r.Reconcile(ctx, req)
		if err != nil && shuttingDown(ctx) {
			ctrl.LoggerFrom(ctx).V(debug).Info("interrupted by the operator's shutdown", "cause", err.Error())
			return ctrl.Result{}, nil
		}
		return res, err
	})
}

func shuttingDown(ctx context.Context) bool {
	return errors.Is(ctx.Err(), context.Canceled)
}
