package controller

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/cloudinit"
	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

// CloudInitConfigReconciler checks CloudInitConfigs against Proxmox: their template
// must exist and their storages must accept what the operator writes to them.
type CloudInitConfigReconciler struct {
	client.Client
	Proxmox ProxmoxAPI
	// ResyncPeriod is how often a config is checked again when nothing changed in
	// Kubernetes, since Proxmox changes aren't watched.
	ResyncPeriod time.Duration
	// BuildTemplates also checks a config when the VMTemplate it names has built a template.
	BuildTemplates bool
}

// Reconcile checks one CloudInitConfig and records the result in its status.
func (r *CloudInitConfigReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var cic v1alpha1.CloudInitConfig
	if err := r.Get(ctx, req.NamespacedName, &cic); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	base := cic.DeepCopy()

	cond, templates, checkErr := r.check(ctx, &cic)
	paused := isPaused(&cic)
	if paused {
		// Not Ready, so no node pool creates VMs with it.
		cond = pausedCondition(cond)
	}
	cond.Type = v1alpha1.ConditionReady
	cond.ObservedGeneration = cic.Generation
	meta.SetStatusCondition(&cic.Status.Conditions, cond)
	if checkErr == nil {
		// Keep the last known templates while Proxmox can't be reached.
		cic.Status.Templates = templates
	}
	cic.Status.ObservedGeneration = cic.Generation

	if err := r.Status().Patch(ctx, &cic, client.MergeFrom(base)); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err) // deleted meanwhile
	}
	logConditions(ctx, base.Status.Conditions, cic.Status.Conditions)
	if checkErr != nil && !paused {
		return ctrl.Result{}, checkErr
	}
	return ctrl.Result{RequeueAfter: r.ResyncPeriod}, nil
}

// check returns the Ready condition of cic and the templates it resolves to. The
// error is set only when Proxmox couldn't be asked, so the request is retried.
func (r *CloudInitConfigReconciler) check(ctx context.Context, cic *v1alpha1.CloudInitConfig) (metav1.Condition, []v1alpha1.TemplateRef, error) {
	spec := cic.Spec
	// What uploadISO adds to. cloud-init itself only takes lists for the first three.
	lists := []string{"write_files", "bootcmd", "runcmd"}
	if ptrValue(spec.InstallGuestAgent) {
		lists = append(lists, "packages")
	}
	if len(spec.SSHAuthorizedKeys) > 0 {
		lists = append(lists, "ssh_authorized_keys")
	}
	if err := cloudinit.ValidateUserData(spec.UserData, spec.User, lists...); err != nil {
		return notReady(v1alpha1.ReasonInvalidUserData, "%v", err), nil, nil
	}
	if _, _, err := networkRanges(&spec); err != nil {
		return notReady(v1alpha1.ReasonInvalidSpec, "%v", err), nil, nil
	}

	if _, err := firewallRules(spec.Firewall); err != nil {
		return notReady(v1alpha1.ReasonInvalidSpec, "%v", err), nil, nil
	}

	vms, err := r.Proxmox.Resources(ctx, proxmox.ResourceVM)
	if err != nil {
		return unknown(v1alpha1.ReasonProxmoxError, "listing VMs: %v", err), nil, err
	}
	templates := matchTemplates(vms, spec.Template)
	if len(templates) == 0 {
		return notReady(v1alpha1.ReasonTemplateNotFound, "no template %s is visible to the operator's API token", describeTemplate(spec.Template)), nil, nil
	}
	for _, vm := range vms {
		// A clone inherits the tags, and would count as configured already.
		if slices.Contains(tagsOf(vm.Tags), managedTag) && slices.ContainsFunc(templates, func(t v1alpha1.TemplateRef) bool { return int64(t.VMID) == int64(vm.VMID) }) {
			return notReady(v1alpha1.ReasonTemplateNotUsable, "template %d (%s) has the tag %q, which marks the operator's own VMs: VMs cloned from it would start without their settings; remove the tag from the template", vm.VMID, vm.Name, managedTag), templates, nil
		}
	}

	storages, err := r.Proxmox.Storages(ctx)
	if err != nil {
		return unknown(v1alpha1.ReasonProxmoxError, "listing storages: %v", err), nil, err
	}
	for _, want := range []struct{ field, id, content string }{
		{"storage", spec.Storage, "images"},
		{"isoStorage", spec.ISOStorage, "iso"},
	} {
		i := slices.IndexFunc(storages, func(s proxmox.Storage) bool { return s.Storage == want.id })
		if i < 0 || storages[i].Disable == 1 {
			return notReady(v1alpha1.ReasonStorageNotFound, "%s %q doesn't exist, is disabled or isn't visible to the operator's API token", want.field, want.id), templates, nil
		}
		if !storages[i].Allows(want.content) {
			return notReady(v1alpha1.ReasonStorageContentMissing, "%s %q doesn't allow the %q content type (it allows %q)", want.field, want.id, want.content, storages[i].Content), templates, nil
		}
	}

	if spec.CloneMode == v1alpha1.CloneLinked {
		i := slices.IndexFunc(storages, func(s proxmox.Storage) bool { return s.Storage == spec.Storage })
		if typ := storages[i].Type; slices.Contains(noLinkedClones, typ) {
			return notReady(v1alpha1.ReasonTemplateNotUsable, "cloneMode Linked: storage %q of the type %s can't do linked clones", spec.Storage, typ), templates, nil
		}
		if why := r.notOnStorage(ctx, templates, spec.Storage); why != "" {
			return notReady(v1alpha1.ReasonTemplateNotUsable, "cloneMode Linked: %s", why), templates, nil
		}
	}

	off := ""
	if spec.Firewall != nil {
		// The token may only read this with Sys.Audit on /, which it doesn't need otherwise.
		if o, err := r.Proxmox.FirewallOptions(ctx, proxmox.ClusterFirewall); err == nil && (o.Enable == nil || *o.Enable == 0) {
			off = "; the firewall is off for the whole Proxmox cluster, so the rules don't filter anything"
		}
	}

	return metav1.Condition{
		Status:  metav1.ConditionTrue,
		Reason:  v1alpha1.ReasonReady,
		Message: fmt.Sprintf("template %s found on %d node(s); storages are usable%s", describeTemplate(spec.Template), len(templates), off),
	}, templates, nil
}

// matchTemplates returns the templates sel selects, sorted by node.
func matchTemplates(vms []proxmox.Resource, sel v1alpha1.TemplateSelector) []v1alpha1.TemplateRef {
	var refs []v1alpha1.TemplateRef
	for _, vm := range vms {
		if !vm.IsTemplate() {
			continue
		}
		if (sel.VMID != nil && int64(vm.VMID) == int64(*sel.VMID)) || (sel.Name != "" && vm.Name == sel.Name) {
			refs = append(refs, v1alpha1.TemplateRef{Node: vm.Node, VMID: int32(vm.VMID)}) //nolint:gosec // VMIDs are at most 999999999
		}
	}
	slices.SortFunc(refs, func(a, b v1alpha1.TemplateRef) int {
		return strings.Compare(a.Node, b.Node)
	})
	return refs
}

func describeTemplate(sel v1alpha1.TemplateSelector) string {
	if sel.VMID != nil {
		return fmt.Sprintf("with VMID %d", *sel.VMID)
	}
	return fmt.Sprintf("named %q", sel.Name)
}

func notReady(reason, format string, args ...any) metav1.Condition {
	return metav1.Condition{Status: metav1.ConditionFalse, Reason: reason, Message: shorten(fmt.Sprintf(format, args...), maxConditionMessage)}
}

func unknown(reason, format string, args ...any) metav1.Condition {
	return metav1.Condition{Status: metav1.ConditionUnknown, Reason: reason, Message: shorten(fmt.Sprintf(format, args...), maxConditionMessage)}
}

// SetupWithManager registers the reconciler.
func (r *CloudInitConfigReconciler) SetupWithManager(mgr ctrl.Manager) error {
	b := ctrl.NewControllerManagedBy(mgr).
		// Status updates don't change the generation, so they don't trigger a check.
		For(&v1alpha1.CloudInitConfig{}, builder.WithPredicates(predicate.Or[client.Object](
			predicate.GenerationChangedPredicate{},
			predicate.AnnotationChangedPredicate{}, // PausedAnnotation
		))).
		Named("cloudinitconfig")
	if r.BuildTemplates {
		b = b.Watches(&v1alpha1.VMTemplate{}, handler.EnqueueRequestsFromMapFunc(r.configsOfTemplate), builder.WithPredicates(templatesBuilt))
	}
	return b.WithOptions(options()).Complete(quietShutdown(r))
}

// configsOfTemplate returns the CloudInitConfigs that select the templates of a VMTemplate.
func (r *CloudInitConfigReconciler) configsOfTemplate(ctx context.Context, obj client.Object) []reconcile.Request {
	var configs v1alpha1.CloudInitConfigList
	if err := r.List(ctx, &configs); err != nil {
		ctrl.LoggerFrom(ctx).Error(err, "listing the CloudInitConfigs of a VMTemplate", "vmTemplate", obj.GetName())
		return nil
	}
	var reqs []reconcile.Request
	for _, c := range configs.Items {
		if c.Spec.Template.Name == obj.GetName() {
			reqs = append(reqs, reconcile.Request{NamespacedName: types.NamespacedName{Name: c.Name}})
		}
	}
	return reqs
}

// templatesBuilt lets the events of a VMTemplate through after which CloudInitConfigs find other
// templates in Proxmox. When the operator starts, it checks every config anyway.
var templatesBuilt = predicate.Funcs{
	CreateFunc:  func(event.CreateEvent) bool { return false },
	DeleteFunc:  func(event.DeleteEvent) bool { return true },
	GenericFunc: func(event.GenericEvent) bool { return false },
	UpdateFunc: func(e event.UpdateEvent) bool {
		return !slices.Equal(readyTemplates(e.ObjectOld.(*v1alpha1.VMTemplate)), readyTemplates(e.ObjectNew.(*v1alpha1.VMTemplate)))
	},
}

// readyTemplates returns the sorted VMIDs of the templates that VMs can be cloned from.
func readyTemplates(t *v1alpha1.VMTemplate) []int32 {
	var vmids []int32
	for _, b := range t.Status.Templates {
		if b.Phase == v1alpha1.TemplatePhaseReady {
			vmids = append(vmids, b.VMID)
		}
	}
	slices.Sort(vmids)
	return vmids
}

// noLinkedClones are the types of storage on which Proxmox can't make linked clones.
var noLinkedClones = []string{"lvm", "iscsi", "iscsidirect"}

// notOnStorage says which template has a disk on another storage than the one for VMs, or "". The
// disks of linked clones stay on the template's.
func (r *CloudInitConfigReconciler) notOnStorage(ctx context.Context, templates []v1alpha1.TemplateRef, storage string) string {
	for _, t := range templates {
		cfg, err := r.Proxmox.VMConfig(ctx, t.Node, int(t.VMID))
		if err != nil {
			// Its node may be offline. Proxmox checks it too when a VM is cloned.
			ctrl.LoggerFrom(ctx).Info("can't check on which storage a template is", "vmid", t.VMID, "node", t.Node, "error", err.Error())
			continue
		}
		for key, value := range cfg {
			on, _, ok := strings.Cut(volumeOf(value), ":")
			if ok && isDiskKey(key) && !strings.Contains(value, "media=cdrom") && on != storage {
				return fmt.Sprintf("the disk %s of template %d is on the storage %q, not on %q", key, t.VMID, on, storage)
			}
		}
	}
	return ""
}
