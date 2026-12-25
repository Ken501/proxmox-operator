package controller

import (
	"context"
	"errors"
	"testing"

	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

func TestQuietShutdown(t *testing.T) {
	r := quietShutdown(reconcile.Func(func(context.Context, ctrl.Request) (ctrl.Result, error) {
		return ctrl.Result{}, errors.New("interrupted")
	}))
	if _, err := r.Reconcile(context.Background(), ctrl.Request{}); err == nil {
		t.Error("an error while the operator runs was left out")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := r.Reconcile(ctx, ctrl.Request{}); err != nil {
		t.Errorf("an error of the shutdown was reported: %v", err)
	}
}

// shutdownProxmox shuts the operator down while a clone is requested.
type shutdownProxmox struct {
	*fakeProxmox
	shutdown context.CancelFunc
}

func (p shutdownProxmox) CloneVM(ctx context.Context, _ string, _ int, _ proxmox.CloneOptions) (string, error) {
	p.shutdown()
	return "", ctx.Err()
}

// A clone that the shutdown interrupts didn't fail: its VM stays recorded for the replica
// that takes over.
func TestShutdownDuringClone(t *testing.T) {
	pve := newFakeProxmox()
	r := newNodePoolReconciler(pve)
	cic := readyConfig(t, pve, "shutdown-config", nil)
	nodePool := validVMNodePool("shutdown", cic.Name)
	nodePool.Spec.Replicas = ptr(int32(1))
	create(t, nodePool)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r.Proxmox = shutdownProxmox{pve, cancel}
	_, _ = r.Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Name: nodePool.Name}})
	if ctx.Err() == nil {
		t.Fatal("no clone was requested")
	}
	if events := drainEvents(r); events != "" {
		t.Errorf("events = %q, want none", events)
	}
	if vms := getNodePool(t, nodePool.Name).Status.VMs; len(vms) != 1 || vms[0].Phase != v1alpha1.VMPhaseCreating {
		t.Errorf("status.vms = %+v, want the VM still Creating", vms)
	}
}

// goneConfigClient still finds a CloudInitConfig that was deleted, as a cache that is behind does.
type goneConfigClient struct {
	client.Client
	cic *v1alpha1.CloudInitConfig
}

func (c goneConfigClient) Get(_ context.Context, _ client.ObjectKey, obj client.Object, _ ...client.GetOption) error {
	c.cic.DeepCopyInto(obj.(*v1alpha1.CloudInitConfig))
	return nil
}

func TestCloudInitConfigDeletedMeanwhile(t *testing.T) {
	pve := newFakeProxmox()
	cic := readyConfig(t, pve, "gone-config", nil)
	if err := k8sClient.Delete(context.Background(), cic); err != nil {
		t.Fatal(err)
	}
	cic.Status.Conditions = nil // so that there is something to write
	r := &CloudInitConfigReconciler{Client: goneConfigClient{k8sClient, cic}, Proxmox: pve}
	if err := reconcileOnce(t, r, cic.Name); err != nil {
		t.Error(err)
	}
}
