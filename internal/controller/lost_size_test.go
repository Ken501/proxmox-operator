package controller

import (
	"context"
	"errors"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// noSecrets is a client that can't read Secrets for now.
type noSecrets struct{ client.Reader }

func (c noSecrets) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if _, is := obj.(*corev1.Secret); is {
		return errors.New("no answer")
	}
	return c.Reader.Get(ctx, key, obj, opts...)
}

// The status is lost while a VM of another size than the pool's own is set up. The VM keeps the
// size it was created for, and still counts as the one the pods wait for.
func TestLostStatusKeepsSize(t *testing.T) {
	for name, tt := range map[string]struct {
		passes int // before the status is lost
		silent bool
	}{
		"cloned":     {1, false},
		"configured": {2, false},
		"no-answer":  {1, true},
	} {
		t.Run(name, func(t *testing.T) {
			pool := "lost-size-" + name
			pve, r := demandSetup(t, pool, severalSizes)
			pods := pending(t, pool, 8, "700m", time.Minute)
			defer removeNow(t, pods...)
			for range tt.passes {
				mustReconcile(t, r, pool)
			}
			vms := getNodePool(t, pool).Status.VMs
			if len(vms) != 1 || vms[0].Cores != 8 || managed(pve.vms[int(vms[0].VMID)].cfg) != (tt.passes > 1) {
				t.Fatalf("VMs = %+v", vms)
			}
			loseWholeStatus(t, pool)
			if tt.silent {
				ok := r.Reader
				r.Reader = noSecrets{ok}
				if err := reconcileOnce(t, r, pool); err == nil {
					t.Error("no error although the key can't be read")
				}
				r.Reader = ok
			}
			for range 5 {
				mustReconcile(t, r, pool)
			}
			if got := coresOf(t, pve, pool); got != "8" {
				t.Errorf("cores = %q, want one VM with 8", got)
			}
		})
	}
}
