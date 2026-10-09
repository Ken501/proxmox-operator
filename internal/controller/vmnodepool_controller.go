package controller

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

// configRefIndex indexes VMNodePools by the CloudInitConfig they use.
const configRefIndex = "spec.cloudInitConfigRef.name"

// minMemory is the smallest memory Proxmox gives a VM.
var minMemory = resource.MustParse("16Mi")

// VMNodePoolReconciler manages the VMs of VMNodePools.
type VMNodePoolReconciler struct {
	client.Client
	Proxmox ProxmoxAPI
	// ResyncPeriod is how often a node pool is checked again when nothing changed in
	// Kubernetes, since Proxmox changes aren't watched.
	ResyncPeriod time.Duration
}

// Reconcile checks one VMNodePool and records the result in its status.
func (r *VMNodePoolReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var nodePool v1alpha1.VMNodePool
	if err := r.Get(ctx, req.NamespacedName, &nodePool); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	base := nodePool.DeepCopy()

	configCond, readyCond, checkErr := r.check(ctx, &nodePool)
	for _, c := range []metav1.Condition{configCond, readyCond} {
		c.ObservedGeneration = nodePool.Generation
		meta.SetStatusCondition(&nodePool.Status.Conditions, c)
	}
	nodePool.Status.ObservedGeneration = nodePool.Generation

	if err := r.Status().Patch(ctx, &nodePool, client.MergeFrom(base)); err != nil {
		return ctrl.Result{}, err
	}
	if checkErr != nil {
		return ctrl.Result{}, checkErr
	}
	return ctrl.Result{RequeueAfter: r.ResyncPeriod}, nil
}

// check returns the node pool's CloudInitConfigReady and Ready conditions. The error is
// set only when the request should be retried.
func (r *VMNodePoolReconciler) check(ctx context.Context, nodePool *v1alpha1.VMNodePool) (metav1.Condition, metav1.Condition, error) {
	configCond := metav1.Condition{Type: v1alpha1.ConditionCloudInitConfigReady}
	ready := func(c metav1.Condition) metav1.Condition {
		c.Type = v1alpha1.ConditionReady
		return c
	}

	var cic v1alpha1.CloudInitConfig
	name := nodePool.Spec.CloudInitConfigRef.Name
	if err := r.Get(ctx, types.NamespacedName{Name: name}, &cic); err != nil {
		if client.IgnoreNotFound(err) != nil {
			return configCond, ready(unknown(v1alpha1.ReasonCloudInitConfigNotFound, "reading CloudInitConfig %q: %v", name, err)), err
		}
		c := notReady(v1alpha1.ReasonCloudInitConfigNotFound, "CloudInitConfig %q doesn't exist", name)
		configCond.Status, configCond.Reason, configCond.Message = c.Status, c.Reason, c.Message
		return configCond, ready(c), nil
	}
	if c := meta.FindStatusCondition(cic.Status.Conditions, v1alpha1.ConditionReady); c == nil || c.Status != metav1.ConditionTrue {
		msg := "it hasn't been checked yet"
		if c != nil {
			msg = c.Message
		}
		nr := notReady(v1alpha1.ReasonCloudInitConfigNotReady, "CloudInitConfig %q isn't ready: %s", name, msg)
		configCond.Status, configCond.Reason, configCond.Message = nr.Status, nr.Reason, nr.Message
		return configCond, ready(nr), nil
	}
	configCond.Status, configCond.Reason, configCond.Message = metav1.ConditionTrue, v1alpha1.ReasonReady, fmt.Sprintf("CloudInitConfig %q is ready", name)

	if msg := validateVMSpec(nodePool.Spec.VM); msg != "" {
		return configCond, ready(notReady(v1alpha1.ReasonInvalidSpec, "%s", msg)), nil
	}

	if len(nodePool.Spec.Placement.Nodes) > 0 {
		nodes, err := r.Proxmox.Resources(ctx, proxmox.ResourceNode)
		if err != nil {
			return configCond, ready(unknown(v1alpha1.ReasonProxmoxError, "listing nodes: %v", err)), err
		}
		var missing []string
		for _, want := range nodePool.Spec.Placement.Nodes {
			if !slices.ContainsFunc(nodes, func(n proxmox.Resource) bool { return n.Node == want }) {
				missing = append(missing, want)
			}
		}
		if len(missing) > 0 {
			return configCond, ready(notReady(v1alpha1.ReasonNodeNotFound, "placement nodes %s don't exist or aren't visible to the operator's API token", strings.Join(missing, ", "))), nil
		}
	}

	return configCond, ready(notReady(v1alpha1.ReasonProvisioning, "the spec is valid; this operator version doesn't create VMs yet")), nil
}

// validateVMSpec returns what is wrong with vm, or "" when it's valid.
func validateVMSpec(vm v1alpha1.VMSpec) string {
	if vm.Memory.Cmp(minMemory) < 0 {
		return fmt.Sprintf("vm.memory %s is less than the 16Mi Proxmox requires", vm.Memory.String())
	}
	if vm.Memory.Value()%(1<<20) != 0 {
		return fmt.Sprintf("vm.memory %s is not a whole number of MiB", vm.Memory.String())
	}
	if vm.DiskSize != nil && vm.DiskSize.Value()%(1<<20) != 0 {
		return fmt.Sprintf("vm.diskSize %s is not a whole number of MiB", vm.DiskSize.String())
	}
	return ""
}

// nodePoolsForConfig maps a CloudInitConfig to the VMNodePools that use it.
func (r *VMNodePoolReconciler) nodePoolsForConfig(ctx context.Context, obj client.Object) []reconcile.Request {
	var nodePools v1alpha1.VMNodePoolList
	if err := r.List(ctx, &nodePools, client.MatchingFields{configRefIndex: obj.GetName()}); err != nil {
		ctrl.LoggerFrom(ctx).Error(err, "listing the VMNodePools of a CloudInitConfig", "cloudInitConfig", obj.GetName())
		return nil
	}
	reqs := make([]reconcile.Request, 0, len(nodePools.Items))
	for _, c := range nodePools.Items {
		reqs = append(reqs, reconcile.Request{NamespacedName: types.NamespacedName{Name: c.Name}})
	}
	return reqs
}

// SetupWithManager registers the reconciler.
func (r *VMNodePoolReconciler) SetupWithManager(mgr ctrl.Manager) error {
	if err := mgr.GetFieldIndexer().IndexField(context.Background(), &v1alpha1.VMNodePool{}, configRefIndex, func(obj client.Object) []string {
		return []string{obj.(*v1alpha1.VMNodePool).Spec.CloudInitConfigRef.Name}
	}); err != nil {
		return err
	}
	return ctrl.NewControllerManagedBy(mgr).
		// Status updates don't change the generation, so they don't trigger a check.
		For(&v1alpha1.VMNodePool{}, builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		// A config's status matters too: node pools wait for it to be Ready.
		Watches(&v1alpha1.CloudInitConfig{}, handler.EnqueueRequestsFromMapFunc(r.nodePoolsForConfig)).
		Named("vmnodepool").
		Complete(r)
}
