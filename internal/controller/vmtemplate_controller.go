package controller

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/cloudinit"
	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

const (
	// templateTag is the Proxmox tag on every template the operator builds. They don't have
	// managedTag: a clone inherits the tags, and would count as configured already.
	templateTag = "pvekit-template"
	// Description keys that record which VMTemplate a template belongs to, and its image.
	descVMTemplate = "pvekit.dev/vmtemplate"
	descImage      = "pvekit.dev/image"

	// buildRetry is how long a failed build waits for the next try.
	buildRetry = 15 * time.Minute
	// lockRetry is the same after a lock timeout, which other tasks cause and which soon passes.
	lockRetry = time.Minute
	// supersededFor is how long a template stays after a newer one took its place: a clone of
	// it may still run, or be about to start.
	supersededFor = time.Hour
	// oldSuffix is added to the name of a template that a newer one replaced, so that no
	// CloudInitConfig selects it.
	oldSuffix = "-replaced"
)

// VMTemplateReconciler builds Proxmox VM templates from cloud images. It builds one at a time
// for each VMTemplate, and records each step before it takes it.
type VMTemplateReconciler struct {
	client.Client
	// Reader reads past the cache: a step that the cache doesn't show yet would be taken twice.
	Reader       client.Reader
	Proxmox      ProxmoxAPI
	Recorder     events.EventRecorder
	ResyncPeriod time.Duration
	// Pool is the Proxmox resource pool of everything the operator creates.
	Pool string
	// VMIDs limits the VMIDs of templates; nil uses Proxmox's next free VMID.
	VMIDs     *VMIDRange
	ClusterID string
	// Enabled allows building. Without it, templates that were built are still deleted.
	Enabled bool
	Now     func() time.Time
}

// templatePass is one look at a VMTemplate.
type templatePass struct {
	*VMTemplateReconciler
	vmt      *v1alpha1.VMTemplate
	nodes    []proxmox.Resource
	storages []proxmox.Storage
	// owned are the VMs and templates in Proxmox that belong to vmt.
	owned map[int32]ownedTemplate
	guest map[int32]bool     // every VMID the token sees
	vms   []proxmox.Resource // the VMs in the operator's pool that aren't templates
	// taken is a template with the VMTemplate's name that isn't its own, or 0.
	taken int32
	busy  bool
}

type ownedTemplate struct {
	res proxmox.Resource
	cfg proxmox.VMConfig
}

func (r *VMTemplateReconciler) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// Reconcile takes the next step for one VMTemplate.
func (r *VMTemplateReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var vmt v1alpha1.VMTemplate
	if err := r.Reader.Get(ctx, req.NamespacedName, &vmt); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	deleting := !vmt.DeletionTimestamp.IsZero()
	if deleting && !controllerutil.ContainsFinalizer(&vmt, v1alpha1.TemplateFinalizer) {
		return ctrl.Result{}, nil
	}
	if !deleting && r.Enabled && !isPaused(&vmt) && controllerutil.AddFinalizer(&vmt, v1alpha1.TemplateFinalizer) {
		if err := r.Update(ctx, &vmt); err != nil {
			return again(err)
		}
	}
	p := &templatePass{VMTemplateReconciler: r, vmt: &vmt}
	before := vmt.DeepCopy()

	cond, err := p.run(ctx, deleting)
	if err != nil {
		cond = unknown(v1alpha1.ReasonProxmoxError, "%v", err)
	}
	if isPaused(&vmt) {
		cond = pausedCondition(cond)
	}
	if deleting && err == nil && !isPaused(&vmt) && len(vmt.Status.Templates) == 0 && cond.Reason == v1alpha1.ReasonDeleting {
		controllerutil.RemoveFinalizer(&vmt, v1alpha1.TemplateFinalizer)
		if err := r.Update(ctx, &vmt); err != nil {
			return again(client.IgnoreNotFound(err))
		}
		return ctrl.Result{}, nil
	}
	cond.Type, cond.ObservedGeneration = v1alpha1.ConditionReady, vmt.Generation
	meta.SetStatusCondition(&vmt.Status.Conditions, cond)
	vmt.Status.ObservedGeneration = vmt.Generation
	if !equality.Semantic.DeepEqual(before.Status, vmt.Status) {
		if err := p.save(ctx); err != nil {
			return again(client.IgnoreNotFound(err))
		}
	}
	logConditions(ctx, before.Status.Conditions, vmt.Status.Conditions)
	switch {
	case err != nil && !isPaused(&vmt):
		return ctrl.Result{}, err
	case p.busy:
		return ctrl.Result{RequeueAfter: busyRequeue}, nil
	case cond.Status != metav1.ConditionTrue || len(vmt.Status.Templates) > len(p.targets()):
		return ctrl.Result{RequeueAfter: min(time.Minute, r.ResyncPeriod)}, nil
	}
	return ctrl.Result{RequeueAfter: r.ResyncPeriod}, nil
}

// again retries soon after a conflict, and with a backoff after other errors.
func again(err error) (ctrl.Result, error) {
	if apierrors.IsConflict(err) {
		return ctrl.Result{RequeueAfter: conflictRequeue}, nil
	}
	return ctrl.Result{}, err
}

// save writes the status, also before a step that must not be forgotten. It fails with a conflict
// when someone else, such as a former leader, changed the object since it was read.
func (p *templatePass) save(ctx context.Context) error {
	written := p.vmt.DeepCopy() // the answer must not replace what this pass works on
	if err := p.Status().Update(ctx, written); err != nil {
		return err
	}
	p.vmt.ResourceVersion = written.ResourceVersion
	return nil
}

func (p *templatePass) run(ctx context.Context, deleting bool) (metav1.Condition, error) {
	if err := p.observe(ctx); err != nil {
		return metav1.Condition{}, err
	}
	if isPaused(p.vmt) {
		return p.summary(), nil
	}
	if deleting {
		return p.remove(ctx)
	}
	if !p.Enabled {
		return notReady(v1alpha1.ReasonNotAllowed, "the operator may not build templates: set the Helm value buildTemplates to true"), nil
	}
	if problem := p.check(); problem != nil {
		return *problem, nil
	}
	if err := p.retire(ctx); err != nil {
		return metav1.Condition{}, err
	}
	if err := p.build(ctx); err != nil {
		return metav1.Condition{}, err
	}
	return p.summary(), nil
}

// observe reads what Proxmox has, and matches the status with it.
func (p *templatePass) observe(ctx context.Context) error {
	guests, err := p.Proxmox.Resources(ctx, proxmox.ResourceVM)
	if err != nil {
		return fmt.Errorf("listing VMs: %w", err)
	}
	if p.nodes, err = p.Proxmox.Resources(ctx, proxmox.ResourceNode); err != nil {
		return fmt.Errorf("listing nodes: %w", err)
	}
	if p.storages, err = p.Proxmox.Storages(ctx); err != nil {
		return fmt.Errorf("listing storages: %w", err)
	}
	p.owned, p.guest, p.vms = map[int32]ownedTemplate{}, map[int32]bool{}, nil
	for _, res := range guests {
		vmid := int32(res.VMID) //nolint:gosec // VMIDs fit
		p.guest[vmid] = true
		if res.Type == "qemu" && res.Pool == p.Pool && !res.IsTemplate() {
			p.vms = append(p.vms, res)
		}
		// It only has the tag a moment after it was made, and Proxmox lists a new VM without its
		// name for some seconds. The description tells whose it is.
		named, tagged := res.Name == p.vmt.Name, slices.Contains(tagsOf(res.Tags), templateTag)
		recorded := slices.ContainsFunc(p.vmt.Status.Templates, func(t v1alpha1.BuiltTemplate) bool { return t.VMID == vmid && t.Node == res.Node })
		if res.Type != "qemu" || res.Pool != p.Pool || !named && !tagged && !recorded && res.Name != "" {
			if res.IsTemplate() && named {
				p.taken = vmid
			}
			continue
		}
		if !online(p.nodes, res.Node) {
			continue // the status keeps it
		}
		cfg, err := p.Proxmox.VMConfig(ctx, res.Node, int(res.VMID))
		if proxmox.IsNotFound(err) || proxmox.IsForbidden(err) {
			continue // deleted since the listing
		}
		if err != nil {
			return fmt.Errorf("reading VM %d: %w", vmid, err)
		}
		values := descriptionValues(cfg["description"])
		if values[descCluster] != p.ClusterID || values[descVMTemplate] != p.vmt.Name {
			if res.IsTemplate() && named { // also one of another Kubernetes cluster that shares the pool
				p.taken = vmid
			}
			continue
		}
		if res.Status != "running" && !res.IsTemplate() {
			// The listing may be some seconds old, and Proxmox refuses to start a VM that runs.
			s, err := p.Proxmox.VMStatus(ctx, res.Node, int(res.VMID))
			if proxmox.IsNotFound(err) || proxmox.IsForbidden(err) {
				continue
			}
			if err != nil {
				return fmt.Errorf("reading the status of VM %d: %w", vmid, err)
			}
			res.Status = s.Status
		}
		p.owned[vmid] = ownedTemplate{res: res, cfg: cfg}
		if recorded {
			continue
		}
		// The status was lost, for example with a restored object.
		t := v1alpha1.BuiltTemplate{Node: res.Node, VMID: vmid, Checksum: values[descImage], Preparation: values[descPreparation]}
		p.enter(&t, v1alpha1.TemplatePhaseImporting, "")
		if res.IsTemplate() {
			p.enter(&t, v1alpha1.TemplatePhaseReady, "")
		}
		p.vmt.Status.Templates = append(p.vmt.Status.Templates, t)
	}
	// Ready templates that someone deleted are built again.
	p.vmt.Status.Templates = slices.DeleteFunc(p.vmt.Status.Templates, func(t v1alpha1.BuiltTemplate) bool {
		_, there := p.vmOf(&t)
		return t.Phase == v1alpha1.TemplatePhaseReady && !there && online(p.nodes, t.Node)
	})
	return nil
}

// vmOf returns a template's VM. After a build that failed, another node's template can have the VMID.
func (p *templatePass) vmOf(t *v1alpha1.BuiltTemplate) (vm ownedTemplate, there bool) {
	vm, there = p.owned[t.VMID]
	if !there || vm.res.Node != t.Node {
		return ownedTemplate{}, false
	}
	return vm, true
}

func (p *templatePass) enter(t *v1alpha1.BuiltTemplate, phase v1alpha1.TemplatePhase, message string) {
	t.Phase, t.Message, t.Task, t.Since = phase, shorten(message, maxConditionMessage), "", &metav1.Time{Time: p.now()}
}

func (p *templatePass) storage(id string) *proxmox.Storage {
	if i := slices.IndexFunc(p.storages, func(s proxmox.Storage) bool { return s.Storage == id && s.Disable != 1 }); i >= 0 {
		return &p.storages[i]
	}
	return nil
}

// targets returns the Proxmox nodes that shall have a template.
func (p *templatePass) targets() []string {
	if len(p.vmt.Spec.Nodes) > 0 {
		return p.vmt.Spec.Nodes
	}
	disk, image := p.storage(p.vmt.Spec.Storage), p.storage(p.vmt.Spec.ImageStorage)
	if disk == nil || image == nil {
		return nil
	}
	var names []string
	for _, n := range p.nodes {
		if disk.AvailableOn(n.Node) && image.AvailableOn(n.Node) {
			names = append(names, n.Node)
		}
	}
	slices.Sort(names)
	if disk.Shared != 1 || len(names) == 0 {
		return names
	}
	// One is enough. Stay with the node that has it, or builds it.
	for _, t := range p.vmt.Status.Templates {
		if t.Checksum == p.vmt.Spec.Image.Checksum && t.Preparation == preparation(p.vmt) && slices.Contains(names, t.Node) && (online(p.nodes, t.Node) || t.Phase == v1alpha1.TemplatePhaseReady) {
			return []string{t.Node}
		}
	}
	for _, n := range names {
		if online(p.nodes, n) {
			return []string{n}
		}
	}
	return names[:1]
}

// check returns why no template can be built, or nil.
func (p *templatePass) check() *metav1.Condition {
	problem := func(c metav1.Condition) *metav1.Condition { return &c }
	spec := p.vmt.Spec
	if p.taken != 0 {
		return problem(notReady(v1alpha1.ReasonNameTaken, "the template with VMID %d has this name too, so a CloudInitConfig couldn't tell them apart: rename it, or create a VMTemplate with another name", p.taken))
	}
	type need struct{ field, id, content string }
	needs := []need{{"storage", spec.Storage, "images"}, {"imageStorage", spec.ImageStorage, "import"}}
	if pr := spec.Prepare; pr != nil {
		if msg := checkPreparation(pr); msg != "" {
			return problem(notReady(v1alpha1.ReasonInvalidSpec, "%s", msg))
		}
		if _, err := cloudinit.PrepareUserData(p.vmt.Name, pr.UserData); err != nil {
			return problem(notReady(v1alpha1.ReasonInvalidUserData, "prepare: %v", err))
		}
		needs = append(needs, need{"prepare.isoStorage", pr.ISOStorage, "iso"})
	}
	for _, want := range needs {
		s := p.storage(want.id)
		if s == nil {
			return problem(notReady(v1alpha1.ReasonStorageNotFound, "%s %q doesn't exist, is disabled or isn't visible to the operator's API token", want.field, want.id))
		}
		if !s.Allows(want.content) {
			return problem(notReady(v1alpha1.ReasonStorageContentMissing, "%s %q doesn't allow the %q content type (it allows %q)", want.field, want.id, want.content, s.Content))
		}
		for _, n := range spec.Nodes {
			if !s.AvailableOn(n) {
				return problem(notReady(v1alpha1.ReasonStorageNotFound, "%s %q isn't available on node %s", want.field, want.id, n))
			}
		}
	}
	for _, n := range spec.Nodes {
		if !slices.ContainsFunc(p.nodes, func(r proxmox.Resource) bool { return r.Node == n }) {
			return problem(notReady(v1alpha1.ReasonNodeNotFound, "Proxmox node %q doesn't exist or isn't visible to the operator's API token", n))
		}
	}
	if len(p.targets()) == 0 {
		return problem(notReady(v1alpha1.ReasonStorageNotFound, "no Proxmox node has both the storage %q and %q", spec.Storage, spec.ImageStorage))
	}
	return nil
}

// wanted reports whether t is one of the templates that shall exist.
func (p *templatePass) wanted(t v1alpha1.BuiltTemplate) bool {
	return t.Checksum == p.vmt.Spec.Image.Checksum && t.Preparation == preparation(p.vmt) && slices.Contains(p.targets(), t.Node) && t.Phase != v1alpha1.TemplatePhaseDeleting && !p.surplus(t)
}

// surplus reports whether t's node has another template that is ready and the same.
func (p *templatePass) surplus(t v1alpha1.BuiltTemplate) bool {
	return slices.ContainsFunc(p.vmt.Status.Templates, func(o v1alpha1.BuiltTemplate) bool {
		return o.VMID != t.VMID && o.Node == t.Node && o.Checksum == t.Checksum && o.Preparation == t.Preparation &&
			o.Phase == v1alpha1.TemplatePhaseReady && (t.Phase != v1alpha1.TemplatePhaseReady || o.VMID < t.VMID)
	})
}

// build takes the next step of the first template that isn't done.
func (p *templatePass) build(ctx context.Context) error {
	for _, node := range p.targets() {
		i := slices.IndexFunc(p.vmt.Status.Templates, func(t v1alpha1.BuiltTemplate) bool { return t.Node == node && p.wanted(t) })
		if i < 0 {
			if !online(p.nodes, node) {
				continue
			}
			t := v1alpha1.BuiltTemplate{Node: node, Checksum: p.vmt.Spec.Image.Checksum, Preparation: preparation(p.vmt)}
			p.enter(&t, v1alpha1.TemplatePhaseDownloading, "")
			p.vmt.Status.Templates = append(p.vmt.Status.Templates, t)
			i = len(p.vmt.Status.Templates) - 1
		}
		t := &p.vmt.Status.Templates[i]
		switch {
		case t.Phase == v1alpha1.TemplatePhaseReady:
			continue
		case !online(p.nodes, node):
			t.Message = fmt.Sprintf("Proxmox node %s is offline", node)
			continue
		case t.Phase == v1alpha1.TemplatePhaseFailed:
			if p.now().Sub(t.Since.Time) < retryAfter(t) && p.vmt.Status.ObservedGeneration == p.vmt.Generation {
				continue
			}
			if gone, err := p.discard(ctx, t); err != nil || !gone {
				p.busy = true
				return err
			}
			p.enter(t, v1alpha1.TemplatePhaseDownloading, "")
		}
		p.busy = true
		return p.step(ctx, t)
	}
	return nil
}

// step goes on with a template that is being built.
func (p *templatePass) step(ctx context.Context, t *v1alpha1.BuiltTemplate) error {
	if t.Task != "" {
		running, err := p.taskOf(ctx, t)
		if running || err != nil {
			return err
		}
		if t.Phase == v1alpha1.TemplatePhaseFailed {
			return nil
		}
		if t.Phase == v1alpha1.TemplatePhaseDownloading {
			return p.importImage(ctx, t)
		}
	}
	vm, there := p.vmOf(t)
	if there && vm.cfg["template"] == "1" && !vm.res.IsTemplate() {
		// Proxmox lists it as a template some seconds later. CloudInitConfigs look at that list.
		t.Message = "waiting for Proxmox to list the template"
		return nil
	}
	switch t.Phase {
	case v1alpha1.TemplatePhaseDownloading:
		algorithm, sum, _ := strings.Cut(t.Checksum, ":")
		upid, err := p.Proxmox.DownloadImage(ctx, t.Node, p.vmt.Spec.ImageStorage, proxmox.Download{
			URL: p.vmt.Spec.Image.URL, Filename: p.imageFile(t), Algorithm: algorithm, Checksum: sum,
		})
		if proxmox.IsForbidden(err) {
			err = fmt.Errorf("%w: grant Sys.AccessNetwork on /nodes, and Datastore.AllocateTemplate on the storage", err)
		}
		return p.started(ctx, t, "starting the download", upid, err)
	case v1alpha1.TemplatePhaseImporting:
		switch {
		case there && vm.res.IsTemplate():
			return p.finish(ctx, t)
		case there && vm.cfg["lock"] != "":
			t.Message = fmt.Sprintf("waiting for Proxmox lock %q", vm.cfg["lock"])
			return nil
		case there && vm.cfg["scsi0"] == "":
			p.fail(ctx, t, "the VM has no disk: the import didn't finish")
			return nil
		case there && !slices.Contains(tagsOf(vm.cfg["tags"]), templateTag):
			// Not earlier: while it creates a VM, Proxmox VE 9 looks for the right to set tags
			// on the VM, not on the pool that the VM will be in.
			since := t.Since
			upid, err := p.Proxmox.UpdateVMConfig(ctx, t.Node, int(t.VMID), url.Values{"tags": {templateTag}})
			err = p.started(ctx, t, "tagging the VM", upid, err)
			t.Since = since
			return err
		case there && t.Preparation != "":
			p.enter(t, v1alpha1.TemplatePhasePreparing, "")
			return p.prepare(ctx, t, vm, there)
		case there:
			// The disk is there, so the import was done.
			p.enter(t, v1alpha1.TemplatePhaseConverting, "")
			upid, err := p.Proxmox.ConvertToTemplate(ctx, t.Node, int(t.VMID))
			return p.started(ctx, t, "converting it to a template", upid, err)
		case p.now().Sub(t.Since.Time) > cloneGrace:
			// The operator stopped between recording the VMID and creating the VM, or can't see
			// the VM. The VMID tells which.
			free, err := p.Proxmox.VMIDFree(ctx, int(t.VMID))
			if err != nil {
				return err
			}
			if free || p.guest[t.VMID] {
				t.VMID = 0
				p.enter(t, v1alpha1.TemplatePhaseDownloading, "")
			} else if p.now().Sub(t.Since.Time) > createTimeout {
				p.fail(ctx, t, fmt.Sprintf("VM %d never appeared in pool %q", t.VMID, p.Pool))
			}
		}
	case v1alpha1.TemplatePhasePreparing:
		return p.prepare(ctx, t, vm, there)
	case v1alpha1.TemplatePhaseConverting:
		switch {
		case there && vm.res.IsTemplate():
			return p.finish(ctx, t)
		case p.now().Sub(t.Since.Time) > createTimeout:
			p.fail(ctx, t, "Proxmox didn't turn the VM into a template")
		case there && vm.cfg["lock"] == "" && vm.res.Status == "running":
			// It was prepared, and Proxmox couldn't shut it down in time.
			since := t.Since
			upid, err := p.Proxmox.StopVM(ctx, t.Node, int(t.VMID))
			err = p.started(ctx, t, "stopping the VM", upid, err)
			t.Since = since
			return err
		case there && vm.cfg["lock"] == "" && (t.Preparation != "" || p.now().Sub(t.Since.Time) > cloneGrace):
			since := t.Since
			if err := p.deleteISO(ctx, t, vm.cfg); err != nil {
				if p.now().Sub(since.Time) < isoPatience {
					return err
				}
				ctrl.LoggerFrom(ctx).Info("couldn't delete a cloud-init ISO; delete it by hand", "volume", volumeOf(vm.cfg["ide2"]), "error", err.Error())
			}
			if err := p.strip(ctx, t, vm.cfg); err != nil {
				return p.started(ctx, t, "removing the ISO", "", err)
			}
			upid, err := p.Proxmox.ConvertToTemplate(ctx, t.Node, int(t.VMID))
			err = p.started(ctx, t, "converting it to a template", upid, err)
			t.Since = since
			return err
		}
	}
	return nil
}

// taskOf reports whether the step's task still runs. A task that failed fails the build.
func (p *templatePass) taskOf(ctx context.Context, t *v1alpha1.BuiltTemplate) (running bool, err error) {
	ts, err := p.Proxmox.TaskStatus(ctx, t.Task)
	switch {
	case proxmox.IsNotFound(err):
		// Proxmox forgot it. What the step left behind says how it went.
	case err != nil:
		return true, fmt.Errorf("reading the task of the template on %s: %w", t.Node, err)
	case !ts.Done():
		t.Message = "since " + t.Since.UTC().Format(time.RFC3339)
		return true, nil
	case ts.Err() != nil:
		p.fail(ctx, t, ts.Err().Error())
	}
	t.Task = ""
	return false, nil
}

// started records the task of a step, or why it didn't start.
func (p *templatePass) started(ctx context.Context, t *v1alpha1.BuiltTemplate, what, upid string, err error) error {
	switch {
	case err == nil:
		t.Task, t.Message = upid, ""
		return p.save(ctx)
	case proxmox.IsTransient(err):
		t.Message = shorten(fmt.Sprintf("%s: %v; trying again", what, err), maxConditionMessage)
	default:
		p.fail(ctx, t, fmt.Sprintf("%s: %v", what, err))
	}
	return nil
}

// importImage makes a VM of the downloaded image. Its VMID is recorded first, so that the VM is
// never forgotten.
func (p *templatePass) importImage(ctx context.Context, t *v1alpha1.BuiltTemplate) error {
	taken := map[int]bool{}
	for vmid := range p.guest {
		taken[int(vmid)] = true
	}
	for _, other := range p.vmt.Status.Templates {
		taken[int(other.VMID)] = true // also when its VM isn't there yet, or not any more
	}
	if err := takenByPools(ctx, p.Reader, taken); err != nil {
		return err
	}
	vmid, err := allocateVMID(ctx, p.Proxmox, p.VMIDs, taken, nil)
	if err != nil {
		return err
	}
	t.VMID = int32(vmid) //nolint:gosec // VMIDs fit
	p.enter(t, v1alpha1.TemplatePhaseImporting, "")
	if err := p.save(ctx); err != nil {
		return err
	}
	prepared := ""
	if t.Preparation != "" {
		prepared = descPreparation + ": " + t.Preparation + "\n"
		if pr := p.vmt.Spec.Prepare; pr != nil {
			prepared += descISOStorage + ": " + pr.ISOStorage + "\n"
		}
	}
	upid, err := p.Proxmox.CreateVMFromImage(ctx, t.Node, proxmox.ImageOptions{
		VMID: vmid, Name: p.vmt.Name, Pool: p.Pool,
		Description: fmt.Sprintf("Managed by proxmox-operator. Don't edit or delete this template by hand: change or delete the VMTemplate.\n\n%s: %s\n%s: %s\n%s: %s\n%s",
			descCluster, p.ClusterID, descVMTemplate, p.vmt.Name, descImage, t.Checksum, prepared),
		Storage: p.vmt.Spec.Storage, Image: p.vmt.Spec.ImageStorage + ":import/" + p.imageFile(t), CPUType: p.vmt.Spec.CPUType,
	})
	return p.started(ctx, t, "importing the image", upid, err)
}

// finish records a template that is done, deletes its image, and takes the name away from the
// templates it replaces.
func (p *templatePass) finish(ctx context.Context, t *v1alpha1.BuiltTemplate) error {
	if !p.imageNeeded(t.Node) {
		if err := p.deleteImage(ctx, t); err != nil {
			return err
		}
	}
	p.enter(t, v1alpha1.TemplatePhaseReady, "")
	text := fmt.Sprintf("built template %s (VMID %d) on %s", p.vmt.Name, t.VMID, t.Node)
	ctrl.LoggerFrom(ctx).Info(text, "vmid", t.VMID, "node", t.Node)
	record(p.Recorder, p.vmt, normal, "TemplateBuilt", text)
	return nil
}

func (p *templatePass) fail(ctx context.Context, t *v1alpha1.BuiltTemplate, why string) {
	step := strings.ToLower(string(t.Phase))
	p.enter(t, v1alpha1.TemplatePhaseFailed, fmt.Sprintf("%s failed: %s", step, why))
	text := fmt.Sprintf("building the template on %s: %s", t.Node, t.Message)
	ctrl.LoggerFrom(ctx).Info(text, "node", t.Node)
	record(p.Recorder, p.vmt, warning, "TemplateFailed", text)
}

// retryAfter returns how long a failed build waits for the next try. The message is all that is
// left of the error, also after a restart of the operator.
func retryAfter(t *v1alpha1.BuiltTemplate) time.Duration {
	if proxmox.IsLocked(errors.New(t.Message)) {
		return lockRetry
	}
	return buildRetry
}

// imageNeeded reports whether another node will build from the same download. Proxmox doesn't
// download a file again that is there with the right checksum.
func (p *templatePass) imageNeeded(node string) bool {
	if s := p.storage(p.vmt.Spec.ImageStorage); s == nil || s.Shared != 1 {
		return false
	}
	return slices.ContainsFunc(p.targets(), func(other string) bool {
		return other != node && !slices.ContainsFunc(p.vmt.Status.Templates, func(t v1alpha1.BuiltTemplate) bool {
			return t.Node == other && p.wanted(t) && t.Phase == v1alpha1.TemplatePhaseReady
		})
	})
}

// imageInUse reports whether another build is at work with the file that t was made from, for
// example after `prepare` was changed. That one deletes it when it's done.
func (p *templatePass) imageInUse(t *v1alpha1.BuiltTemplate) bool {
	s := p.storage(p.vmt.Spec.ImageStorage)
	return slices.ContainsFunc(p.vmt.Status.Templates, func(o v1alpha1.BuiltTemplate) bool {
		self := o.Node == t.Node && o.VMID == t.VMID && o.Preparation == t.Preparation
		return !self && o.Checksum == t.Checksum && (o.Node == t.Node || s != nil && s.Shared == 1) &&
			(o.Phase == v1alpha1.TemplatePhaseDownloading || o.Phase == v1alpha1.TemplatePhaseImporting)
	})
}

// imageFile is the name of the downloaded image.
func (p *templatePass) imageFile(t *v1alpha1.BuiltTemplate) string {
	_, sum, _ := strings.Cut(t.Checksum, ":")
	format := p.vmt.Spec.Image.Format
	if format == "" {
		format = "qcow2"
	}
	return fmt.Sprintf("%s%s-%.12s.%s", isoPrefix, p.vmt.Name, sum, format)
}

func (p *templatePass) deleteImage(ctx context.Context, t *v1alpha1.BuiltTemplate) error {
	storage := p.vmt.Spec.ImageStorage
	_, err := p.Proxmox.DeleteVolume(ctx, t.Node, storage, storage+":import/"+p.imageFile(t))
	if err == nil || proxmox.IsNotFound(err) {
		return nil
	}
	if proxmox.IsForbidden(err) {
		// Proxmox has no right to delete only images: it would cover the disks of all VMs on the
		// storage. So it's fine not to grant it.
		ctrl.LoggerFrom(ctx).V(debug).Info("the downloaded image stays: the token may not delete on the storage", "storage", storage)
		return nil
	}
	return fmt.Errorf("deleting the downloaded image: %w", err)
}

// taskOver reports whether nothing goes on in Proxmox that keeps a template from being deleted: its
// last task has ended, and wasn't refused because of a linked clone.
func (p *templatePass) taskOver(ctx context.Context, t *v1alpha1.BuiltTemplate) (bool, error) {
	if t.Task == "" {
		return true, nil
	}
	if ts, err := p.Proxmox.TaskStatus(ctx, t.Task); err != nil && !proxmox.IsNotFound(err) {
		return false, err
	} else if err == nil && !ts.Done() {
		return false, nil
	} else if err == nil && strings.Contains(ts.ExitStatus, "still in use by linked clone") {
		p.enter(t, v1alpha1.TemplatePhaseDeleting, linkedElsewhere)
		return false, nil
	}
	t.Task = ""
	return true, nil
}

// discard removes what a build or a template left in Proxmox, and reports whether it's all gone.
func (p *templatePass) discard(ctx context.Context, t *v1alpha1.BuiltTemplate) (bool, error) {
	if over, err := p.taskOver(ctx, t); !over {
		return false, err
	}
	// Only VMs whose description says that they are this VMTemplate's.
	if vm, ok := p.vmOf(t); ok {
		if lock := vm.cfg["lock"]; lock != "" {
			t.Message = fmt.Sprintf("waiting for Proxmox lock %q", lock)
			return false, nil
		}
		if vm.res.Status == "running" { // it was being prepared
			upid, err := p.Proxmox.StopVM(ctx, vm.res.Node, int(t.VMID))
			if err != nil {
				return false, fmt.Errorf("stopping VM %d: %w", t.VMID, err)
			}
			t.Task = upid
			return false, nil
		}
		if err := p.deleteISO(ctx, t, vm.cfg); err != nil {
			return false, err
		}
		upid, err := p.Proxmox.DeleteVM(ctx, vm.res.Node, int(t.VMID))
		if err != nil {
			return false, fmt.Errorf("deleting VM %d: %w", t.VMID, err)
		}
		t.Task = upid
		return false, nil
	}
	if !p.imageInUse(t) {
		if err := p.deleteImage(ctx, t); err != nil {
			return false, err
		}
	}
	t.VMID = 0
	return true, nil
}

// retire renames templates that a newer one replaced, and deletes them later.
func (p *templatePass) retire(ctx context.Context) error {
	done := true // every node has its new template
	for _, node := range p.targets() {
		done = done && slices.ContainsFunc(p.vmt.Status.Templates, func(t v1alpha1.BuiltTemplate) bool {
			return t.Node == node && p.wanted(t) && t.Phase == v1alpha1.TemplatePhaseReady
		})
	}
	var kept []v1alpha1.BuiltTemplate
	var errs []error
	for _, t := range p.vmt.Status.Templates {
		if p.wanted(t) || !online(p.nodes, t.Node) {
			kept = append(kept, t)
			continue
		}
		if t.Phase == v1alpha1.TemplatePhaseReady {
			if !done {
				kept = append(kept, t) // still in use until the new ones are there
				continue
			}
			if err := p.supersede(ctx, &t); err != nil {
				errs = append(errs, err)
				kept = append(kept, t)
				continue
			}
		}
		if t.Phase == v1alpha1.TemplatePhaseDeleting && p.now().Sub(t.Since.Time) < supersededFor {
			kept = append(kept, t)
			continue
		}
		gone, err := p.drop(ctx, &t)
		if err != nil {
			errs = append(errs, err)
		}
		if !gone {
			kept = append(kept, t)
		}
	}
	p.vmt.Status.Templates = kept
	return errors.Join(errs...)
}

// supersede gives a template another name than the one by which CloudInitConfigs find it, so that no
// VM is cloned from it any more and those that were are outdated. It is deleted later.
func (p *templatePass) supersede(ctx context.Context, t *v1alpha1.BuiltTemplate) error {
	if vm, ok := p.vmOf(t); ok && !strings.HasSuffix(vm.cfg["name"], oldSuffix) {
		if _, err := p.Proxmox.UpdateVMConfig(ctx, vm.res.Node, int(t.VMID), url.Values{"name": {p.vmt.Name + oldSuffix}}); err != nil {
			return fmt.Errorf("renaming template %d: %w", t.VMID, err)
		}
	}
	p.enter(t, v1alpha1.TemplatePhaseDeleting, "replaced; it stays for an hour, since a VM may still be cloned from it")
	return nil
}

// drop deletes a template that nothing uses any more.
func (p *templatePass) drop(ctx context.Context, t *v1alpha1.BuiltTemplate) (bool, error) {
	if over, err := p.taskOver(ctx, t); !over {
		p.busy = true
		return false, err
	}
	if vm, there := p.vmOf(t); there {
		if t.Phase != v1alpha1.TemplatePhaseDeleting && vm.cfg["template"] == "1" {
			// Replaced before it was Ready, but VMs can be cloned from it already.
			return false, p.supersede(ctx, t)
		}
		creating, err := p.creating(ctx, t.VMID)
		if err != nil {
			return false, err
		}
		if creating != "" {
			t.Message = "waiting until VMNodePool " + creating + " has created its VMs"
			return false, nil
		}
		if strings.HasPrefix(t.Message, linkedElsewhere) && p.now().Sub(t.Since.Time) < supersededFor {
			return false, nil
		}
		clone, err := p.linkedClone(ctx, t.VMID)
		if err != nil {
			return false, err
		}
		if clone != "" {
			t.Message = "waiting until no VM is a linked clone of it: " + clone
			return false, nil
		}
	}
	gone, err := p.discard(ctx, t)
	if gone {
		text := fmt.Sprintf("deleted what was left of the template on %s with the image %.19s", t.Node, t.Checksum)
		ctrl.LoggerFrom(ctx).Info(text, "node", t.Node)
		record(p.Recorder, p.vmt, normal, "TemplateDeleted", text)
	} else {
		p.busy = true
	}
	return gone, err
}

// linkedElsewhere is the message of a template that Proxmox didn't delete because of a VM that the
// operator can't see. It tries again an hour later.
const linkedElsewhere = "waiting: a VM outside the operator's pool is a linked clone of it"

// linkedClone returns a VM in the operator's pool that is a linked clone of the template, or "".
// It skips VMs on offline nodes: Proxmox itself refuses to delete a template that is in use.
func (p *templatePass) linkedClone(ctx context.Context, vmid int32) (string, error) {
	base := fmt.Sprintf("base-%d-", vmid)
	var mu sync.Mutex
	var clones []string
	var errs []error
	inParallel(len(p.vms), func(i int) {
		vm := p.vms[i]
		if !online(p.nodes, vm.Node) {
			return
		}
		cfg, err := p.Proxmox.VMConfig(ctx, vm.Node, int(vm.VMID))
		if proxmox.IsNotFound(err) || proxmox.IsForbidden(err) {
			return // deleted since the listing
		}
		mu.Lock()
		defer mu.Unlock()
		if err != nil {
			errs = append(errs, fmt.Errorf("reading VM %d, for linked clones: %w", vm.VMID, err))
			return
		}
		for key, value := range cfg {
			// storage:base-9000-disk-0/vm-101-disk-0, with directories in between on some
			if isDiskKey(key) && strings.Contains(volumeOf(value), base) {
				clones = append(clones, cmp.Or(cfg["name"], vm.Name))
				return
			}
		}
	})
	if len(clones) > 0 {
		return slices.Min(clones), nil
	}
	return "", errors.Join(errs...)
}

// creating returns a VMNodePool that may be cloning the template vmid right now, or "".
func (p *templatePass) creating(ctx context.Context, vmid int32) (string, error) {
	var configs v1alpha1.CloudInitConfigList
	if err := p.Reader.List(ctx, &configs); err != nil {
		return "", fmt.Errorf("listing CloudInitConfigs: %w", err)
	}
	uses := map[string]bool{}
	for _, c := range configs.Items {
		// The status still has the template for a moment after the config selects another.
		uses[c.Name] = p.selects(c) || slices.ContainsFunc(c.Status.Templates, func(t v1alpha1.TemplateRef) bool { return t.VMID == vmid })
	}
	var pools v1alpha1.VMNodePoolList
	if err := p.Reader.List(ctx, &pools); err != nil {
		return "", fmt.Errorf("listing VMNodePools: %w", err)
	}
	for _, np := range pools.Items {
		// A VM that is Creating for longer isn't being cloned any more, for example in a paused pool.
		if uses[np.Spec.CloudInitConfigRef.Name] && slices.ContainsFunc(np.Status.VMs, func(e v1alpha1.VMStatus) bool {
			return e.Phase == v1alpha1.VMPhaseCreating && p.now().Sub(createdAt(e, p.now())) < createTimeout
		}) {
			return np.Name, nil
		}
	}
	return "", nil
}

// selects reports whether a CloudInitConfig selects one of the VMTemplate's templates.
func (p *templatePass) selects(c v1alpha1.CloudInitConfig) bool {
	sel := c.Spec.Template
	return sel.Name == p.vmt.Name || sel.VMID != nil && p.owned[*sel.VMID].cfg != nil
}

// remove deletes everything of a VMTemplate that is being deleted, once no CloudInitConfig
// selects it.
func (p *templatePass) remove(ctx context.Context) (metav1.Condition, error) {
	var configs v1alpha1.CloudInitConfigList
	if err := p.Reader.List(ctx, &configs); err != nil {
		return metav1.Condition{}, fmt.Errorf("listing CloudInitConfigs: %w", err)
	}
	for _, c := range configs.Items {
		if p.selects(c) {
			return notReady(v1alpha1.ReasonInUse, "CloudInitConfig %s uses the template: it's deleted once none does", c.Name), nil
		}
	}
	var kept []v1alpha1.BuiltTemplate
	var errs []error
	for _, t := range p.vmt.Status.Templates {
		if !online(p.nodes, t.Node) {
			t.Message = fmt.Sprintf("Proxmox node %s is offline", t.Node)
			kept = append(kept, t)
			continue
		}
		if t.Phase != v1alpha1.TemplatePhaseDeleting {
			task := t.Task
			p.enter(&t, v1alpha1.TemplatePhaseDeleting, "")
			t.Task = task
		}
		gone, err := p.drop(ctx, &t)
		if err != nil {
			errs = append(errs, err)
		}
		if !gone {
			kept = append(kept, t)
		}
	}
	p.vmt.Status.Templates = kept
	return notReady(v1alpha1.ReasonDeleting, "%d template(s) are still to be deleted", len(kept)), errors.Join(errs...)
}

// summary returns the Ready condition.
func (p *templatePass) summary() metav1.Condition {
	var ready, building []string
	targets := p.targets()
	for _, node := range targets {
		i := slices.IndexFunc(p.vmt.Status.Templates, func(t v1alpha1.BuiltTemplate) bool { return t.Node == node && p.wanted(t) })
		switch {
		case i < 0 && !online(p.nodes, node):
			return notReady(v1alpha1.ReasonProxmoxNodeOffline, "Proxmox node %s is offline: its template is built when it's back", node)
		case i < 0:
			building = append(building, node)
		case p.vmt.Status.Templates[i].Phase == v1alpha1.TemplatePhaseFailed:
			return notReady(v1alpha1.ReasonBuildFailed, "node %s: %s; the next try is %s after that", node, p.vmt.Status.Templates[i].Message, retryAfter(&p.vmt.Status.Templates[i]))
		case p.vmt.Status.Templates[i].Phase == v1alpha1.TemplatePhaseReady:
			ready = append(ready, node)
		default:
			building = append(building, node)
		}
	}
	if len(building) > 0 || len(targets) == 0 {
		return notReady(v1alpha1.ReasonBuilding, "%d of %d template(s) are built; still to do: %s", len(ready), len(targets), list(building, ", "))
	}
	return metav1.Condition{Status: metav1.ConditionTrue, Reason: v1alpha1.ReasonReady, Message: "template built on " + list(ready, ", ")}
}

// SetupWithManager registers the reconciler.
func (r *VMTemplateReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&v1alpha1.VMTemplate{}, builder.WithPredicates(predicate.Or[client.Object](
			predicate.GenerationChangedPredicate{},
			predicate.AnnotationChangedPredicate{}, // PausedAnnotation
		))).
		Named("vmtemplate").
		WithOptions(options()).Complete(quietShutdown(r))
}
