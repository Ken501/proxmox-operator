package controller

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/cloudinit"
	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

// pass is one reconciliation of one VMNodePool: it observes the node pool's VMs in Proxmox,
// updates status.vms, decides which VMs to create and delete, and moves each VM one
// or more steps through its life.
type pass struct {
	*VMNodePoolReconciler
	nodePool *v1alpha1.VMNodePool
	deleting bool
	// cic is the node pool's CloudInitConfig when it's Ready; VMs are only created and
	// configured with it.
	cic *v1alpha1.CloudInitConfig
	// problem, when set, is why VMs can't be created (the Ready condition).
	problem *metav1.Condition

	nodes []proxmox.Resource
	// guests are all VMs and containers that the operator's token sees.
	guests []proxmox.Resource
	// vms are the node pool's VMs found in Proxmox, by VMID.
	vms map[int]*observedVM
	// offline are VMs in the operator's pool that can't be read because their Proxmox node
	// is offline or doesn't answer; the value says which.
	offline map[int]string
	// all VMIDs and VM names the token sees, so new VMs don't reuse them.
	seen      map[int]bool
	seenNames map[string]bool
	// templateNames are the names of the templates the token sees, by VMID.
	templateNames map[int32]string
	// newVMs are entries added in this pass, by name, with the template to clone;
	// they are cloned once the status that records them is stored.
	newVMs map[string]v1alpha1.TemplateRef
	// patterns are the names that new VMs get at their first boot, by the ones they have now.
	patterns map[string]string
	// usedAddresses are addresses that no new VM may get; nil until they are needed.
	usedAddresses map[netip.Addr]bool
	// key is what the hashes of new VMs are made with; nil when it can't be used.
	key []byte

	busy     bool               // something is in flight: check again soon
	waited   time.Duration      // for tasks, see taskWait
	limit    string             // why the pool can't grow
	roomless string             // why no Proxmox node could take a VM that is missing
	tryPods  []*corev1.Pod      // pods that VMs are added for in this pass
	tryAgain bool               // the VMs added for them earlier have all arrived
	stuck    []string           // VMs that should have joined long ago
	extraFor *v1alpha1.VMStatus // the outdated VM that one more VM is created for, when known
	allStay  bool               // no outdated VM may be replaced now
	lacking  []string           // VMs whose node should have offered something long ago, and what
	outside  []*candidate       // the pools that pods go to because this one is out of room
	retryAt  time.Time          // when VMs may be created again after a failure; zero when not waiting
	recheck  time.Duration      // when to look at pods again; zero when there is no need
	podsRead bool               // the pending pods are known
	settling bool               // a pod has just begun to wait
	waiting  bool               // pods wait for a VM of this node pool
	failures []string           // VMs that failed in this pass
	errs     []error            // errors that should be retried with backoff
}

// unanswering is the status a pass gives a node that is online but doesn't answer.
const unanswering = "unanswering"

type observedVM struct {
	res   proxmox.Resource
	cfg   proxmox.VMConfig
	err   error // of reading cfg
	owned bool  // belongs to this node pool
	// addrs is what the guest agent reported in this pass, when asked is set.
	asked    bool
	addrs    []string
	addrsErr error
}

// observe finds the node pool's VMs in Proxmox: in the operator's pool, with a
// description that names this cluster and node pool.
func (p *pass) observe(ctx context.Context) error {
	resources, err := p.Proxmox.Resources(ctx, proxmox.ResourceVM)
	if err != nil {
		return fmt.Errorf("listing VMs: %w", err)
	}
	if p.nodes, err = p.Proxmox.Resources(ctx, proxmox.ResourceNode); err != nil {
		return fmt.Errorf("listing nodes: %w", err)
	}
	p.nodes, p.guests = slices.Clone(p.nodes), resources
	p.seen, p.seenNames, p.templateNames = map[int]bool{}, map[string]bool{}, map[int32]string{}
	others, err := p.otherPools(ctx)
	if err != nil {
		return err
	}
	var found []*observedVM
	for _, res := range resources {
		p.seen[int(res.VMID)] = true
		p.seenNames[res.Name] = true
		if res.IsTemplate() {
			p.templateNames[int32(res.VMID)] = res.Name //nolint:gosec // VMIDs fit
		}
		if res.Type != "qemu" || res.IsTemplate() || res.Pool != p.Pool {
			continue
		}
		if !online(p.nodes, res.Node) {
			p.offline[int(res.VMID)] = fmt.Sprintf("Proxmox node %s is offline", res.Node)
			if slices.ContainsFunc(p.nodes, func(n proxmox.Resource) bool { return n.Node == res.Node && n.Status == unanswering }) {
				p.offline[int(res.VMID)] = fmt.Sprintf("Proxmox node %s doesn't answer", res.Node)
			}
			continue
		}
		if !p.recorded(int(res.VMID)) && belongsToOther(res.Tags, p.nodePool.Name, others) {
			continue
		}
		found = append(found, &observedVM{res: res})
	}
	return p.read(ctx, found)
}

// read reads the configurations of VMs, and what the guest agents of this node pool's
// running ones report, several at a time. It keeps the VMs of this node pool.
func (p *pass) read(ctx context.Context, found []*observedVM) error {
	var mu sync.Mutex
	silent := map[string]error{} // Proxmox nodes that didn't answer
	inParallel(len(found), func(i int) {
		vm := found[i]
		vmid := int(vm.res.VMID)
		mu.Lock()
		err := silent[vm.res.Node]
		mu.Unlock()
		if err != nil {
			// The node isn't asked again in this pass, since each request can take until
			// its timeout.
			vm.err = err
			return
		}
		if vm.cfg, vm.err = p.Proxmox.VMConfig(ctx, vm.res.Node, vmid); vm.err != nil {
			if proxmox.IsTransient(vm.err) {
				mu.Lock()
				silent[vm.res.Node] = vm.err
				mu.Unlock()
			}
			return
		}
		vm.owned = ownedBy(vm.cfg["description"], p.ClusterID, p.nodePool.Name)
		if vm.owned && managed(vm.cfg) && vm.cfg["lock"] == "" && vm.res.Status == "running" && !p.leaving(vmid) {
			vm.asked = true
			vm.addrs, vm.addrsErr = p.guestAddresses(ctx, vm.res.Node, vmid, vm.cfg)
		}
	})
	for node, err := range silent {
		// One node that hangs doesn't hold up the VMs on the others.
		ctrl.LoggerFrom(ctx).Info("a Proxmox node doesn't answer; leaving its VMs alone for now", "proxmoxNode", node, "error", err.Error())
		for i := range p.nodes {
			if p.nodes[i].Node == node {
				p.nodes[i].Status = unanswering
			}
		}
	}
	for _, vm := range found {
		vmid := int(vm.res.VMID)
		switch {
		case silent[vm.res.Node] != nil:
			p.offline[vmid] = fmt.Sprintf("Proxmox node %s doesn't answer", vm.res.Node)
		case p.gone(ctx, vmid, vm.err): // deleted since the listing
		case vm.err != nil:
			return fmt.Errorf("reading VM %d: %w", vmid, vm.err)
		case vm.owned:
			p.vms[vmid] = vm
		}
	}
	return nil
}

// gone reports whether err, of a request about a VM or of its task, means that the VM was
// deleted since the listing. Its VMID is free then, which tells it from a missing
// permission and from a task that failed for another reason.
func (p *pass) gone(ctx context.Context, vmid int, err error) bool {
	if !proxmox.IsForbidden(err) && !proxmox.IsTaskError(err) {
		return proxmox.IsNotFound(err)
	}
	free, freeErr := p.Proxmox.VMIDFree(ctx, vmid)
	return freeErr == nil && free
}

// otherPools returns the names of the other VMNodePools.
func (p *pass) otherPools(ctx context.Context) (map[string]bool, error) {
	var list v1alpha1.VMNodePoolList
	if err := p.List(ctx, &list); err != nil {
		return nil, fmt.Errorf("listing VMNodePools: %w", err)
	}
	others := map[string]bool{}
	for _, np := range list.Items {
		if np.Name != p.nodePool.Name {
			others[np.Name] = true
		}
	}
	return others, nil
}

// recorded reports whether the node pool's status has a VM with this VMID.
func (p *pass) recorded(vmid int) bool {
	return slices.ContainsFunc(p.nodePool.Status.VMs, func(e v1alpha1.VMStatus) bool { return int(e.VMID) == vmid })
}

// leaving reports whether a VM is being deleted.
func (p *pass) leaving(vmid int) bool {
	return p.deleting || slices.ContainsFunc(p.nodePool.Status.VMs, func(e v1alpha1.VMStatus) bool {
		return int(e.VMID) == vmid && e.Phase == v1alpha1.VMPhaseDeleting
	})
}

// sync matches status.vms with what observe found: it adopts VMs missing from the
// status, follows clones still in flight and drops VMs that are gone.
func (p *pass) sync(ctx context.Context) {
	now := p.now()
	var kept []v1alpha1.VMStatus
	recorded := map[int]bool{}
	for _, e := range p.nodePool.Status.VMs {
		recorded[int(e.VMID)] = true
		if obs, ok := p.vms[int(e.VMID)]; ok {
			e.Node = obs.res.Node
			kept = append(kept, e)
			continue
		}
		if why, ok := p.offline[int(e.VMID)]; ok {
			// It keeps its phase: the VM may still run, or come back with its node.
			if e.Phase == v1alpha1.VMPhaseDeleting {
				why += ", the VM is deleted when it's back"
			}
			e.Message = why
			kept = append(kept, e)
			continue
		}
		age := now.Sub(createdAt(e, now))
		switch e.Phase {
		case v1alpha1.VMPhaseCreating:
			// Proxmox adds a clone to the pool when it finishes; until then only its
			// task and its VMID show it.
			if keep, blame, msg := p.cloneInFlight(ctx, e, age); keep {
				p.busy = true
				kept = append(kept, e)
			} else if err := p.deleteISO(ctx, &e); err != nil { // someone may have deleted the VM while it was set up
				kept = append(kept, p.staysFor(e, err))
			} else {
				p.fail(ctx, e, blame, msg)
			}
		case v1alpha1.VMPhaseDeleting:
			// Gone once its VMID is free, or was: somebody else's VM may have it by now. A VMID
			// still taken otherwise is a clone or a destroy in flight, or a VM someone moved out
			// of the pool.
			free, err := p.Proxmox.VMIDFree(ctx, int(e.VMID))
			working := false
			if err == nil && !free {
				_, working, _ = p.pending(ctx, int(e.VMID))
				free = p.destroyed(ctx, int(e.VMID))
			}
			switch {
			case err != nil:
				p.errs = append(p.errs, err)
				kept = append(kept, e)
			case free:
				if err := p.cleanUp(ctx, &e); err != nil {
					kept = append(kept, p.staysFor(e, err))
					continue
				}
				p.event(ctx, &e, normal, "Deleted", "deleted VM %s (VMID %d)", e.Name, e.VMID)
			case working || age < createTimeout:
				p.busy = true
				kept = append(kept, e)
			default:
				p.event(ctx, &e, warning, "VMOutsidePool", "VMID %d (%s) is no longer in pool %q; delete it by hand", e.VMID, e.Name, p.Pool)
			}
		default:
			free, err := p.Proxmox.VMIDFree(ctx, int(e.VMID))
			if err != nil {
				p.errs = append(p.errs, err)
				kept = append(kept, e) // the next pass asks again
				continue
			}
			// A VM someone moved out of the pool may still run.
			if free {
				if err := p.cleanUp(ctx, &e); err != nil {
					kept = append(kept, p.staysFor(e, err))
					continue
				}
			}
			p.event(ctx, &e, warning, "VMDisappeared", "VM %s (VMID %d) is no longer in Proxmox", e.Name, e.VMID)
		}
	}
	adopted := false
	for vmid, obs := range p.vms {
		if !recorded[vmid] {
			adopted = true
			e := v1alpha1.VMStatus{Name: cmp.Or(obs.cfg["name"], obs.res.Name), VMID: int32(vmid), Node: obs.res.Node, Phase: v1alpha1.VMPhaseCreating, CreatedAt: &metav1.Time{Time: now}} //nolint:gosec // VMIDs fit
			if name := nameFromISO(obs.cfg["ide2"]); name != "" && name != e.Name {
				e.InitialName = name
			}
			e.AssignedAddress, e.ExtraAddresses = recordedAddresses(obs.cfg)
			e.PCIDevices = mappingsIn(obs.cfg)
			if name := nameFromISO(obs.cfg["ide2"]); name != "" {
				e.StartedAt = e.CreatedAt // the ISO is attached right before the first start: it may have run
			}
			kept = append(kept, e)
			p.mu.Lock()
			p.found[e.Name] = true
			p.mu.Unlock()
			p.event(ctx, &e, normal, "Adopted", "found VM %s (VMID %d) in Proxmox", e.Name, vmid)
		}
	}
	slices.SortFunc(kept, func(a, b v1alpha1.VMStatus) int { return strings.Compare(a.Name, b.Name) })
	p.nodePool.Status.VMs = kept
	if n := len(activeVMs(kept)); adopted && scalesForPods(p.nodePool) && n > target(p.nodePool) {
		// How many VMs the pods needed is lost with the status. They all stay, and go once they are empty.
		p.nodePool.Status.DesiredReplicas = int32(n) //nolint:gosec // as many as there are VMs
	}
}

// cloneInFlight reports whether the clone of a VM missing from the pool may still be
// running. When it isn't, msg says why it failed, and blame whether that may be due to the
// VM's Proxmox node.
func (p *pass) cloneInFlight(ctx context.Context, e v1alpha1.VMStatus, age time.Duration) (inFlight, blame bool, msg string) {
	vmid := int(e.VMID)
	p.mu.Lock()
	upid := p.tasks[vmid].upid
	p.mu.Unlock()
	if upid != "" {
		ts, err := p.Proxmox.TaskStatus(ctx, upid)
		switch {
		case err != nil:
			// Unknown; fall through to the VMID check.
		case !ts.Done():
			return true, false, ""
		case ts.Err() != nil:
			return false, !proxmox.IsLocked(ts.Err()), fmt.Sprintf("cloning VM %s failed: %v", e.Name, ts.Err())
		default:
			// Done: the VM shows up in the pool on the next listing.
			return age < createTimeout, true, fmt.Sprintf("VM %s was cloned but never appeared in pool %q", e.Name, p.Pool)
		}
	}
	free, err := p.Proxmox.VMIDFree(ctx, vmid)
	if err != nil {
		p.errs = append(p.errs, err)
		return true, false, ""
	}
	if !free {
		return age < createTimeout, true, fmt.Sprintf("cloning VM %s took longer than %s", e.Name, createTimeout)
	}
	// The operator was restarted, or another replica took over, so the reason is unknown.
	return age < cloneGrace, false, fmt.Sprintf("cloning VM %s didn't start or failed", e.Name)
}

// startStep is the step that starts a VM, and firstStart the one that does so for a VM that has
// never run.
const (
	startStep  = "starting the VM"
	firstStart = "starting the VM for the first time"
)

// pending follows the last task of a VM. working is true while the task runs, or while
// Proxmox can't say; err is the task's error once it failed. step says what the task
// does. A finished task is forgotten, so its error is returned once.
func (p *pass) pending(ctx context.Context, vmid int) (step string, working bool, err error) {
	p.mu.Lock()
	t, ok := p.tasks[vmid]
	p.mu.Unlock()
	if !ok {
		return "", false, nil
	}
	ts, err := p.Proxmox.TaskStatus(ctx, t.upid)
	if proxmox.IsTransient(err) || (err == nil && !ts.Done()) {
		return t.step, true, nil
	}
	p.mu.Lock()
	delete(p.tasks, vmid)
	p.mu.Unlock()
	if err != nil {
		return t.step, false, nil // Proxmox forgot the task; the VM shows what it did
	}
	return t.step, false, ts.Err()
}

// follow gives a VM's new task a moment to finish, unless this pass has waited for long
// enough. When working is true it still runs, and a later pass picks it up with pending.
func (p *pass) follow(ctx context.Context, vmid int, step, upid string) (working bool, err error) {
	if upid == "" {
		return false, nil
	}
	p.mu.Lock()
	p.tasks[vmid] = vmTask{upid: upid, step: step}
	p.mu.Unlock()
	if left := taskWait - p.waited; left > 0 {
		start := p.now()
		_ = p.Proxmox.WaitTask(ctx, upid, left) // pending tells a failure from a timeout
		p.waited += p.now().Sub(start)
	}
	_, working, err = p.pending(ctx, vmid)
	return working, err
}

// scale marks VMs for deletion when the pool is too big and adds entries for new VMs
// when it's too small.
func (p *pass) scale(ctx context.Context) {
	vms := p.nodePool.Status.VMs
	if p.deleting {
		for i := range vms {
			vms[i].Phase = v1alpha1.VMPhaseDeleting
		}
		return
	}
	desired := wanted(p.nodePool)
	active := activeVMs(vms)

	if extra := len(active) - desired; extra > 0 {
		var protected map[string]bool
		if desired > 0 {
			var err error
			if protected, err = p.protected(ctx, vms); err != nil {
				// Rather no VM is deleted for now than the wrong one.
				p.errs = append(p.errs, fmt.Errorf("looking for nodes to keep while scaling down: %w", err))
				return
			}
		}
		rank := func(e v1alpha1.VMStatus) int {
			if protected[e.Name] {
				return deletionRank(e) + 3 // after all others
			}
			if requested(&e) {
				return -1
			}
			return deletionRank(e)
		}
		perNode := map[string]int{}
		for _, i := range active {
			perNode[vms[i].Node]++
		}
		victims := slices.Clone(active)
		slices.SortStableFunc(victims, func(a, b int) int {
			if d := rank(vms[a]) - rank(vms[b]); d != 0 {
				return d
			}
			if x, y := len(vms[a].Outdated) > 0, len(vms[b].Outdated) > 0; x != y {
				if x {
					return -1
				}
				return 1
			}
			if p.nodePool.Spec.Placement.Strategy == v1alpha1.PlacementPack { // empty the Proxmox node with the fewest
				if d := cmp.Or(perNode[vms[a].Node]-perNode[vms[b].Node], strings.Compare(vms[a].Node, vms[b].Node)); d != 0 {
					return d
				}
			}
			return createdAt(vms[b], p.now()).Compare(createdAt(vms[a], p.now())) // newest first
		})
		for _, i := range victims[:extra] {
			vms[i].Phase = v1alpha1.VMPhaseDeleting
			vms[i].Message = "scaling down"
			note := ""
			if protected[vms[i].Name] {
				note = fmt.Sprintf(" in spite of %s: only protected VMs are left, and replicas is %d", v1alpha1.DoNotDisruptAnnotation, desired)
			}
			p.event(ctx, &vms[i], normal, "ScalingDown", "deleting VM %s (VMID %d)%s", vms[i].Name, vms[i].VMID, note)
		}
		return
	}

	missing := desired - len(active)
	if missing <= 0 || p.cic == nil || p.problem != nil {
		return
	}
	// The status of a config that was just changed still has the templates from before.
	if p.freesName() || p.cic.Status.ObservedGeneration != p.cic.Generation {
		p.busy = true
		return
	}
	defer p.withoutExtra()
	if b, ok := p.backoff(); ok {
		p.limit = fmt.Sprintf("waiting until %s to create VMs after a failure", b.until.Format(time.RFC3339))
		p.retryAt = b.until
		return
	}
	if name := p.makesWay(); name != "" {
		p.limit = fmt.Sprintf("VM %s can't be set up and makes way before others are created", name)
		p.busy = true
		return
	}
	maxNew := p.MaxNewVMs
	if maxNew == 0 {
		maxNew = DefaultMaxNewVMs
	}
	starting := 0
	for _, e := range vms {
		if e.Phase == v1alpha1.VMPhaseCreating || e.Phase == v1alpha1.VMPhaseStarting {
			starting++
		}
	}
	taken := map[int]bool{}
	for id := range p.seen {
		taken[id] = true
	}
	for _, e := range vms {
		taken[int(e.VMID)] = true
	}
	if missing <= 0 || starting >= maxNew {
		p.busy = p.busy || missing > 0 // the rest follow as soon as these are up
		return
	}
	around, err := p.lookAround(ctx)
	if err == nil {
		err = takenByPools(ctx, p.Reader, taken)
	}
	if err == nil {
		err = p.readKey(ctx)
	}
	if err != nil {
		p.errs = append(p.errs, err)
		return
	}
	for ; missing > 0 && starting < maxNew; missing-- {
		isExtra := len(activeVMs(p.nodePool.Status.VMs)) >= target(p.nodePool)
		size, ok := p.nextSize()
		if isExtra {
			size, ok = p.extraSize(), true
		}
		if !ok {
			break // the next pass says which
		}
		if msg := p.exceedsLimits(size); msg != "" {
			p.limit = msg
			return
		}
		node, tpl, err := p.place(around, size)
		if err != nil {
			p.limit = err.Error()
			if smallest := sizesOf(p.nodePool)[0]; size != smallest {
				if _, _, err := p.place(around, smallest); err == nil {
					p.recheckIn(demandRequeue) // the next pass takes another size
					return
				}
			}
			p.roomless = err.Error()
			return
		}
		vmid, err := allocateVMID(ctx, p.Proxmox, p.VMIDs, taken, p.recentlyFailedVMIDs())
		if err != nil {
			p.errs = append(p.errs, err)
			return
		}
		name, pattern, err := p.uniqueName(node, vmid, size)
		if err != nil {
			p.limit = err.Error()
			return
		}
		address, extra, err := p.newAddresses(ctx)
		if none := (*addressError)(nil); errors.As(err, &none) {
			p.limit, p.roomless = none.text, none.text
			return
		} else if err != nil {
			p.errs = append(p.errs, err)
			return
		}
		taken[vmid] = true
		p.nodePool.Status.VMs = append(p.nodePool.Status.VMs, v1alpha1.VMStatus{
			Name:      name,
			VMID:      int32(vmid), //nolint:gosec // VMIDs fit
			Node:      node,
			Cores:     size.cores,
			Memory:    size.memory(),
			Phase:     v1alpha1.VMPhaseCreating,
			CreatedAt: &metav1.Time{Time: p.now()},
			Message:   fmt.Sprintf("cloning template %d from %s", tpl.VMID, tpl.Node),

			AssignedAddress: address,
			ExtraAddresses:  extra,
			PCIDevices:      mappingsOf(p.nodePool),
		})
		p.newVMs[name] = tpl
		if isExtra {
			p.event(ctx, &p.nodePool.Status.VMs[len(p.nodePool.Status.VMs)-1], normal, "ReplacingOutdated", "creating VM %s (VMID %d) to replace another", name, vmid)
		} else {
			p.takePlanned(size)
		}
		if pattern != "" {
			p.patterns[name] = pattern
		}
		starting++
		p.busy = true
	}
	if missing > 0 {
		p.busy = true // the rest follow as soon as these are up
	}
}

// place chooses the Proxmox node for another VM, and the template it is cloned from. The error
// says why there is none now.
func (p *pass) place(around surroundings, size vmSize) (node string, tpl v1alpha1.TemplateRef, err error) {
	nodes, err := p.withRoom(around, size)
	if err != nil {
		return "", tpl, err
	}
	if node, err = pickNode(nodes, p.nodePool.Spec.Placement, p.nodePool.Status.VMs, p.recentlyFailed(), p.left(nodes, around)); err != nil {
		return "", tpl, err
	}
	tpl, err = pickTemplate(p.templates(), p.nodes, node)
	return node, tpl, err
}

// templates returns the templates that new VMs can be cloned from: those that the CloudInitConfig's
// last check found and that it still selects. If there are none, for example because a VMTemplate
// has just replaced them, it is those that it selects now.
func (p *pass) templates() []v1alpha1.TemplateRef {
	checked := p.cic.Status.Templates
	now := matchTemplates(p.guests, p.cic.Spec.Template)
	if len(now) == 0 {
		return checked // such as while their nodes are offline
	}
	both := slices.DeleteFunc(slices.Clone(now), func(t v1alpha1.TemplateRef) bool { return !slices.Contains(checked, t) })
	if len(both) > 0 {
		return both
	}
	return slices.DeleteFunc(now, func(t v1alpha1.TemplateRef) bool {
		return slices.ContainsFunc(p.guests, func(g proxmox.Resource) bool {
			return int64(g.VMID) == int64(t.VMID) && slices.Contains(tagsOf(g.Tags), managedTag) // the check refuses it
		})
	})
}

// deletionRank orders VMs to delete when scaling down: failed first, then those not
// ready yet, then ready ones.
func deletionRank(e v1alpha1.VMStatus) int {
	switch e.Phase {
	case v1alpha1.VMPhaseFailed:
		return 0
	case v1alpha1.VMPhaseReady:
		return 2
	default:
		return 1
	}
}

// uniqueName returns a name for a new VM that no other VM has: the first free one of
// spec.vmNames, otherwise a generated one, which may come with a pattern.
func (p *pass) uniqueName(node string, vmid int, size vmSize) (name, pattern string, err error) {
	taken := func(name string) bool {
		return p.seenNames[name] || slices.ContainsFunc(p.nodePool.Status.VMs, func(e v1alpha1.VMStatus) bool { return e.Name == name || e.InitialName == name })
	}
	for _, name := range p.nodePool.Spec.VMNames {
		if !taken(name) {
			return name, "", nil
		}
	}
	for {
		name, pattern, err := generateName(p.nodePool, node, vmid, size)
		if err != nil {
			return "", "", err
		}
		if !taken(name) {
			return name, pattern, nil
		}
		if !strings.Contains(nameTemplate(p.nodePool), randomPlaceholder) {
			return "", "", fmt.Errorf("vmNameTemplate makes the name %s, which another VM has; add {random}", name)
		}
	}
}

// exceedsLimits says which limit one more VM of a size would break, or "".
func (p *pass) exceedsLimits(size vmSize) string {
	l := p.nodePool.Spec.Limits
	if l == nil {
		return ""
	}
	res := p.resources()
	count := int32(len(activeVMs(p.nodePool.Status.VMs)) + 1) //nolint:gosec // small
	if l.MaxVMs != nil && count > *l.MaxVMs {
		return fmt.Sprintf("limits.maxVMs %d reached", *l.MaxVMs)
	}
	if l.Cores != nil && res.Cores+size.cores > *l.Cores {
		return fmt.Sprintf("limits.cores %d reached (%d in use, a VM has %d)", *l.Cores, res.Cores, size.cores)
	}
	if l.Memory != nil {
		total := res.Memory.DeepCopy()
		total.Add(*size.memory())
		if total.Cmp(*l.Memory) > 0 {
			return fmt.Sprintf("limits.memory %s reached (%s in use, a VM has %s)", l.Memory.String(), res.Memory.String(), size.memory())
		}
	}
	return ""
}

// resources totals the cores and memory of the pool's VMs that aren't being deleted:
// from Proxmox when the VM is configured, otherwise what they will get.
func (p *pass) resources() v1alpha1.PoolResources {
	var cores int32
	var memMiB int64
	for _, i := range activeVMs(p.nodePool.Status.VMs) {
		e := &p.nodePool.Status.VMs[i]
		size := p.size(e, p.vms[int(e.VMID)])
		cores += size.cores
		memMiB += size.mib
	}
	return v1alpha1.PoolResources{Cores: cores, Memory: *resource.NewQuantity(memMiB<<20, resource.BinarySI)}
}

// size returns the size of a VM: from Proxmox when it's configured, otherwise what it will get.
func (p *pass) size(e *v1alpha1.VMStatus, obs *observedVM) vmSize {
	size := sizeOf(p.nodePool, e)
	if obs != nil && managed(obs.cfg) {
		if v, err := strconv.ParseInt(obs.cfg["cores"], 10, 32); err == nil {
			size.cores = int32(v)
		}
		if v, err := strconv.ParseInt(obs.cfg["memory"], 10, 64); err == nil {
			size.mib = v
		}
	}
	return size
}

// progress moves each recorded VM forward: configure and start new ones, delete the
// ones marked for deletion.
func (p *pass) progress(ctx context.Context) {
	for i := range p.nodePool.Status.VMs {
		e := &p.nodePool.Status.VMs[i]
		if _, isNew := p.newVMs[e.Name]; isNew {
			continue // cloned after the status is stored
		}
		obs, ok := p.vms[int(e.VMID)]
		if !ok {
			continue // clone in flight, followed by sync
		}
		if managed(obs.cfg) {
			size := p.size(e, obs)
			e.Cores, e.Memory = size.cores, size.memory()
		}
		if e.Phase == v1alpha1.VMPhaseDeleting {
			p.deleteVM(ctx, e, obs)
			continue
		}
		p.advance(ctx, e, obs)
	}
}

// advance takes a VM through configuration, its cloud-init ISO and start-up. Each
// step checks Proxmox first, so a pass that stopped half-way picks up where it was.
func (p *pass) advance(ctx context.Context, e *v1alpha1.VMStatus, obs *observedVM) {
	node, vmid, cfg := obs.res.Node, int(e.VMID), obs.cfg
	if lock := cfg["lock"]; lock != "" {
		e.Message = fmt.Sprintf("waiting for Proxmox lock %q", lock)
		p.busy = true
		return
	}
	step, working, taskErr := p.pending(ctx, vmid)
	if working {
		e.Message = step
		p.busy = true
		return
	}
	if e.TakenAddress != "" {
		p.holdTaken(ctx, e, obs)
		return
	}
	if p.cic == nil {
		// Without a Ready config nothing new is configured; running VMs are still
		// followed.
		if managed(cfg) && obs.res.Status == "running" {
			p.checkUp(ctx, e, node, vmid, cfg)
		}
		return
	}
	fail := func(step string, err error) {
		if step == firstStart {
			e.StartedAt = nil // it still has never run
		}
		if proxmox.IsTransient(err) {
			// Proxmox is slow or busy. The next pass looks at what happened and goes on.
			vmLog(ctx, e).Info("Proxmox is busy; trying again", "step", step, "error", err.Error())
			e.Message = step + ": Proxmox is busy; trying again"
			p.busy = true
			return
		}
		if p.gone(ctx, vmid, err) {
			// Deleted during this pass. The next one no longer finds it and replaces it.
			e.Message = "no longer in Proxmox"
			p.busy = true
			return
		}
		if p.startsElsewhere(ctx, e, step) {
			e.Phase, e.Message = v1alpha1.VMPhaseDeleting, fmt.Sprintf("%s: %v", step, err)
			p.busy = true
			p.fail(ctx, *e, true, fmt.Sprintf("VM %s can't start on %s: %v", e.Name, node, err))
			return
		}
		if p.givesUp(e) {
			e.Phase, e.Message = v1alpha1.VMPhaseDeleting, fmt.Sprintf("%s: %v", step, err)
			p.busy = true
			p.fail(ctx, *e, true, fmt.Sprintf("VM %s (VMID %d) couldn't be set up on %s for %s, and makes way for another: %s", e.Name, vmid, node, setUpPatience, e.Message))
			return
		}
		e.Phase = v1alpha1.VMPhaseFailed
		e.Message = fmt.Sprintf("%s: %v", step, err)
		p.errs = append(p.errs, fmt.Errorf("VM %s: %s", e.Name, e.Message))
	}

	if taskErr != nil {
		fail(step, taskErr)
		return
	}
	// run follows the task of a step and reports whether the step is done.
	run := func(step, upid string, err error) bool {
		working := false
		if err == nil {
			working, err = p.follow(ctx, vmid, step, upid)
		}
		if err != nil {
			fail(step, err)
			return false
		}
		if working {
			e.Message = step
			p.busy = true
		}
		return !working
	}

	running, err := p.isRunning(ctx, e, obs)
	if err != nil {
		fail("reading the VM's status", err)
		return
	}
	if running && e.StartedAt == nil {
		e.StartedAt = &metav1.Time{Time: p.now()} // someone else's start, or one that Proxmox reported as failed
	}
	if running && managed(cfg) {
		// Configured and booted: spec changes apply to new VMs only.
		p.checkUp(ctx, e, node, vmid, cfg)
		p.keepFirewall(ctx, e, node, vmid, cfg)
		return
	}

	if !managed(cfg) {
		e.Phase = v1alpha1.VMPhaseCreating
		disk, err := p.unseenDisk(ctx, e, node, cfg)
		if err != nil {
			fail("looking for the VM's disks", err)
			return
		}
		if disk != "" {
			e.Message = fmt.Sprintf("waiting for %s to see the disk %s", node, disk)
			p.busy = true
			return
		}
		e.PCIDevices = append(mappingsIn(cfg), mappingsOf(p.nodePool)...) // the template's too; and the spec can have changed since
		upid, err := p.Proxmox.UpdateVMConfig(ctx, node, vmid, p.hardware(e, cfg))
		if !run("configuring the VM", upid, err) {
			return
		}
		if cfg, err = p.Proxmox.VMConfig(ctx, node, vmid); err != nil {
			fail("reading the VM's configuration", err)
			return
		}
		if cfg["cpu"] == "" {
			p.event(ctx, e, warning, "NoCPUType", "VM %s (VMID %d) gets Proxmox's basic CPU model, which much of today's software doesn't run on: neither vm.cpuType nor the template sets a type", e.Name, e.VMID)
		}
	}

	// A VM that has run and is powered off is only started again: spec changes apply to
	// new VMs only.
	hasRun := e.StartedAt != nil || len(e.Addresses) > 0
	if want := p.nodePool.Spec.VM.DiskSize; want != nil && !hasRun {
		disk, size, err := bootDisk(cfg)
		if err != nil {
			fail("finding the boot disk", err)
			return
		}
		if size < want.Value() {
			upid, err := p.Proxmox.ResizeDisk(ctx, node, vmid, disk, fmt.Sprintf("%dM", mib(*want)))
			if !run("growing the boot disk", upid, err) {
				return
			}
		}
	}
	if params := missingDisks(p.nodePool.Spec.VM.ExtraDisks, cfg, p.cic.Spec.Storage); len(params) > 0 && !hasRun {
		upid, err := p.Proxmox.UpdateVMConfig(ctx, node, vmid, params)
		if !run("adding the extra disks", upid, err) {
			return
		}
	}

	iso := isoVolume(p.cic.Spec.ISOStorage, initialName(*e))
	if volumeOf(cfg["ide2"]) != iso && !hasRun {
		e.Phase = v1alpha1.VMPhaseCreating
		why := ""
		if _, fits := p.interfaces(e, cfg); !fits {
			why = "the addresses in its CloudInitConfig have changed"
		} else if other, err := p.sharesAddress(ctx, e); err != nil {
			fail("comparing its static address with those of other VMs", err)
			return
		} else if other != "" {
			why = "VM " + other + " has the same static address"
		}
		if why != "" && !running {
			vmLog(ctx, e).Info("replacing a VM before its first start: "+why, "assignedAddress", e.AssignedAddress)
			e.Phase = v1alpha1.VMPhaseDeleting
			e.Message = "replaced, because " + why
			p.busy = true
			return
		}
		if err := p.uploadISO(ctx, e, node, cfg); err != nil {
			fail("uploading the cloud-init ISO", err)
			return
		}
		upid, err := p.Proxmox.UpdateVMConfig(ctx, node, vmid, url.Values{"ide2": {iso + ",media=cdrom"}})
		if !run("attaching the cloud-init ISO", upid, err) {
			return
		}
	}

	if want := p.cic.Spec.Firewall; want != nil && len(e.Addresses) == 0 {
		// Without its firewall it doesn't start.
		if _, err := p.setFirewall(ctx, proxmox.GuestFirewall(node, "qemu", int64(vmid)), want); err != nil {
			fail("setting up the firewall", err)
			return
		}
	}

	if running {
		// Running but never configured: someone started it early. Configured now,
		// it boots with the right settings next time.
		e.Message = "configured while running; restart the VM to apply"
		return
	}
	e.Message = ""
	step = startStep
	if !hasRun {
		step = firstStart
	}
	upid, err := p.Proxmox.StartVM(ctx, node, vmid)
	if err == nil {
		e.Phase = v1alpha1.VMPhaseStarting
		e.StartedAt = &metav1.Time{Time: p.now()}
	}
	if !run(step, upid, err) {
		return
	}
	p.event(ctx, e, normal, "Started", "started VM %s (VMID %d) on %s", e.Name, vmid, node)
	e.Message = "booting"
	p.busy = true
}

// givesUp is true when a new VM should be deleted, because setting it up has failed for too long.
// Its disks may be what fills the storage, so one goes at a time, and the others try again before
// the next one. Only a VM that has never run goes, so nothing is lost.
func (p *pass) givesUp(e *v1alpha1.VMStatus) bool {
	vmid := int(e.VMID)
	p.mu.Lock()
	defer p.mu.Unlock()
	if e.StartedAt != nil || len(e.Addresses) > 0 {
		delete(p.unfinished, vmid)
		return false
	}
	first := p.unfinished[vmid]
	if first.vm != e.Name {
		p.unfinished[vmid] = unfinished{vm: e.Name, since: p.now()}
		return false
	}
	if p.now().Sub(first.since) < setUpPatience || p.leavingVMs() > 0 {
		return false
	}
	delete(p.unfinished, vmid)
	return true
}

// makesWay returns a VM of the pool that is about to go because of givesUp, or "". A new one would
// take the space that it and the ones before it free.
func (p *pass) makesWay() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, e := range p.nodePool.Status.VMs {
		first := p.unfinished[int(e.VMID)]
		if e.Phase == v1alpha1.VMPhaseFailed && first.vm == e.Name && p.now().Sub(first.since) >= setUpPatience {
			return e.Name
		}
	}
	return ""
}

// unseenDisk returns a disk of a new VM that its node doesn't see yet, or "". When another
// node wrote the disks to a shared storage, that can take a while. Proxmox would then
// report that it deleted a disk which stays behind, and fail to grow another one. After
// diskWait the VM is configured anyway.
func (p *pass) unseenDisk(ctx context.Context, e *v1alpha1.VMStatus, node string, cfg proxmox.VMConfig) (string, error) {
	vmid, missing := int(e.VMID), ""
	for storage, want := range ownDisks(cfg, vmid) {
		seen, err := p.Proxmox.VMDisks(ctx, node, storage, vmid)
		if proxmox.IsTransient(err) {
			return "", err
		}
		if err != nil {
			vmLog(ctx, e).V(debug).Info("can't list the VM's disks; going on", "storage", storage, "error", err.Error())
			continue
		}
		for _, disk := range want {
			if !slices.ContainsFunc(seen, func(v proxmox.Volume) bool { return v.VolID == disk }) {
				missing = disk
			}
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if missing == "" {
		delete(p.unseen, vmid)
		return "", nil
	}
	first := p.unseen[vmid]
	if first.vm != e.Name {
		first = unseenDisks{vm: e.Name, since: p.now()}
		p.unseen[vmid] = first
	}
	if p.now().Sub(first.since) >= diskWait {
		delete(p.unseen, vmid)
		vmLog(ctx, e).Info("the VM's Proxmox node still doesn't see a disk; going on", "disk", missing, "waited", diskWait.String())
		return "", nil
	}
	return missing, nil
}

// isRunning reports whether a VM runs. The cluster's list of VMs, which obs is from, may
// be some seconds old, so a VM that it shows as stopped is asked for itself. So is a new one that it
// shows as running: a deleted VM may have had its VMID before.
func (p *pass) isRunning(ctx context.Context, e *v1alpha1.VMStatus, obs *observedVM) (bool, error) {
	if obs.res.Status == "running" && (e.StartedAt != nil || len(e.Addresses) > 0) {
		return true, nil
	}
	s, err := p.Proxmox.VMStatus(ctx, obs.res.Node, int(e.VMID))
	return s.Status == "running", err
}

// checkUp asks a running VM's QEMU guest agent for its addresses. The VM is Ready
// once the agent reports one; until then it is Starting, and Failed when that takes longer
// than VMReadyTimeout from its last start. A Ready VM whose agent stops answering keeps its
// phase and its last addresses.
func (p *pass) checkUp(ctx context.Context, e *v1alpha1.VMStatus, node string, vmid int, cfg proxmox.VMConfig) {
	var addrs []string
	var err error
	if vm := p.vms[vmid]; vm != nil && vm.asked {
		addrs, err = vm.addrs, vm.addrsErr
	} else {
		addrs, err = p.guestAddresses(ctx, node, vmid, cfg)
	}
	unnamed := ""
	if err == nil && len(addrs) > 0 && len(e.Addresses) == 0 && p.CheckAddresses && p.refuseTaken(ctx, e, node, vmid, addrs) {
		return
	}
	if err == nil && len(addrs) > 0 {
		unnamed = p.takeName(ctx, e, node, vmid, cfg, addrs)
	}
	if err == nil && len(addrs) > 0 && unnamed == "" {
		restarted := len(e.Addresses) > 0
		e.Addresses = addrs
		if e.Phase != v1alpha1.VMPhaseReady {
			since, what := createdAt(*e, p.now()), "creation"
			if restarted && e.StartedAt != nil {
				since, what = e.StartedAt.Time, "restart"
			}
			p.event(ctx, e, normal, "Ready", "VM %s (VMID %d) is up on %s at %s, %s after its %s", e.Name, vmid, node, strings.Join(addrs, ", "), p.now().Sub(since).Round(time.Second), what)
			p.resetBackoff()
			p.nodePool.Status.CreateFailures = nil
			if !restarted && e.CreatedAt != nil {
				vmReadySeconds.WithLabelValues(p.nodePool.Name).Observe(p.now().Sub(e.CreatedAt.Time).Seconds())
			}
			// They may have changed since it was up. Keys that were unknown aren't waited for again.
			e.HostKeys = nil
		}
		e.Phase = v1alpha1.VMPhaseReady
		e.Message = ""
		p.learnHostKeys(ctx, e, node, vmid)
		return
	}
	if e.Phase == v1alpha1.VMPhaseReady {
		// Its agent went quiet. A HostConfig that waits for the keys must hear so.
		p.learnHostKeys(ctx, e, node, vmid)
		return
	}

	var apiErr *proxmox.APIError
	switch {
	case unnamed != "":
		e.Message = unnamed
	case errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusForbidden:
		e.Message = fmt.Sprintf("the API token can't read the QEMU guest agent (%v): grant VM.Monitor (Proxmox VE 8) or VM.GuestAgent.Audit (9) on the operator's pool", err)
	case errors.As(err, &apiErr) && strings.Contains(apiErr.Message, "guest agent is not running"):
		e.Message = "waiting for the QEMU guest agent to start"
		since := createdAt(*e, p.now())
		if e.StartedAt != nil {
			since = e.StartedAt.Time
		}
		if p.now().Sub(since) > addressPatience {
			e.Message += "; if the VM has booted, check that the DHCP server has a free address for it and that it can install the agent"
		}
	case err != nil:
		e.Message = fmt.Sprintf("waiting for the QEMU guest agent: %v", err)
	default:
		e.Message = "waiting for the QEMU guest agent to report an address"
	}
	timeout := p.readyTimeout()
	started := createdAt(*e, p.now())
	if e.StartedAt != nil {
		started = e.StartedAt.Time
	}
	if p.now().Sub(started) > timeout {
		e.Phase = v1alpha1.VMPhaseFailed
		if unnamed != "" {
			e.Message += fmt.Sprintf(" (still so %s after its start: did cloud-init run in the guest?)", timeout)
			return
		}
		e.Message += fmt.Sprintf(" (nothing %s after its start: is qemu-guest-agent installed and running in the guest?)", timeout)
		return
	}
	e.Phase = v1alpha1.VMPhaseStarting
	p.busy = true
}

// maxAddresses is how many addresses of a VM are kept. The guest decides how many it reports,
// and all VMs of a node pool share one status.
const maxAddresses = 16

// readyTimeout is how long a VM may take, from its start, to be up.
func (p *pass) readyTimeout() time.Duration {
	return cmp.Or(p.VMReadyTimeout, DefaultVMReadyTimeout)
}

// guestAddresses returns the addresses the guest agent reports for the VM's net0,
// matched by MAC address: IPv4 first, without loopback and link-local addresses.
func (p *pass) guestAddresses(ctx context.Context, node string, vmid int, cfg proxmox.VMConfig) ([]string, error) {
	ifaces, err := p.Proxmox.GuestNetworkInterfaces(ctx, node, vmid)
	if err != nil {
		return nil, err
	}
	mac := macOf(cfg["net0"])
	var v4, v6 []string
	for _, iface := range ifaces {
		if mac == "" || !strings.EqualFold(iface.HardwareAddress, mac) {
			continue
		}
		for _, a := range iface.IPAddresses {
			// The guest decides what its agent answers. A zone may hold any text.
			ip, err := netip.ParseAddr(a.Address)
			if err != nil || ip.Zone() != "" || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() || ip.IsMulticast() {
				continue
			}
			if ip.Is4() {
				v4 = append(v4, ip.String())
			} else {
				v6 = append(v6, ip.String())
			}
		}
	}
	addrs := append(v4, v6...)
	return addrs[:min(len(addrs), maxAddresses)], nil
}

// hardware returns the configuration that turns a fresh clone into one of the pool's
// VMs. The managed tag in it marks the step as done.
func (p *pass) hardware(e *v1alpha1.VMStatus, cfg proxmox.VMConfig) url.Values {
	vm, size, net := p.nodePool.Spec.VM, sizeOf(p.nodePool, e), p.cic.Spec.Network
	params := url.Values{
		"cores":  {strconv.Itoa(int(size.cores))},
		"memory": {strconv.FormatInt(size.mib, 10)},
		"onboot": {boolParam(ptrValue(vm.StartOnBoot))},
		"tags":   {strings.Join(vmTags(p.nodePool, p.cic), ";")},
		"agent":  {"enabled=1"},
	}
	if vm.CPUType != "" {
		params.Set("cpu", vm.CPUType)
	}
	filter := p.cic.Spec.Firewall != nil
	params.Set("net0", netDevice(net.NetworkSpec, filter))
	for i, extra := range p.cic.Spec.ExtraNetworks {
		params.Set(fmt.Sprintf("net%d", i+1), netDevice(extra.NetworkSpec, filter))
	}
	for key, value := range pciParams(mappingsOf(p.nodePool), cfg) {
		params.Set(key, value)
	}
	if drives := cloudInitDrives(cfg); len(drives) > 0 {
		slices.Sort(drives)
		params.Set("delete", strings.Join(drives, ","))
	}
	return params
}

// netDevice is a network device of a VM, which Proxmox gives a new MAC address.
func netDevice(net v1alpha1.NetworkSpec, firewall bool) string {
	nic := fmt.Sprintf("%s,bridge=%s", net.Model, net.Bridge)
	if net.VLAN != nil {
		nic += fmt.Sprintf(",tag=%d", *net.VLAN)
	}
	if net.MTU != nil {
		nic += fmt.Sprintf(",mtu=%d", *net.MTU)
	}
	if firewall {
		nic += firewallOn
	}
	return nic
}

// uploadISO builds the VM's cloud-init ISO and uploads it to the config's ISO storage
// on the VM's node. It replaces an ISO of the same name, which an earlier VM may have left.
func (p *pass) uploadISO(ctx context.Context, e *v1alpha1.VMStatus, node string, cfg proxmox.VMConfig) error {
	storage := p.cic.Spec.ISOStorage
	in := cloudinit.Input{
		Hostname:          e.Name,
		User:              p.cic.Spec.User,
		SSHAuthorizedKeys: p.cic.Spec.SSHAuthorizedKeys,
		UserData:          p.cic.Spec.UserData,
		WriteFiles:        []cloudinit.File{cloudinit.AnnounceHostKey(e.Name)},
	}
	if disks := p.nodePool.Spec.VM.ExtraDisks; len(disks) > 0 {
		names := make([]string, len(disks))
		for i, d := range disks {
			names[i] = d.Name
		}
		in.BootCmdFirst = []string{cloudinit.NameDisks(names)}
	}
	if ptrValue(p.cic.Spec.InstallGuestAgent) {
		// Started before the user's commands, so the VM reports its address early.
		in.Packages = []string{"qemu-guest-agent"}
		in.RunCmdFirst = []string{"systemctl start qemu-guest-agent"}
	}
	if pattern := namePattern(cfg); pattern != "" {
		in.RunCmdFirst = slices.Insert(in.RunCmdFirst, 0, cloudinit.NameByAddress(macOf(cfg["net0"]), pattern, ipPlaceholder))
	}
	userData, err := cloudinit.UserData(in)
	if err != nil {
		return err
	}
	files := map[string][]byte{
		"user-data": userData,
		"meta-data": cloudinit.MetaData(e.Name, e.Name), // HostConfig runs check the instance ID
	}
	if interfaces, _ := p.interfaces(e, cfg); interfaces != nil {
		files["network-config"] = cloudinit.NetworkConfig(interfaces)
	}
	iso, err := cloudinit.ISO(files)
	if err != nil {
		return err
	}
	upid, err := p.Proxmox.UploadISO(ctx, node, storage, isoFile(initialName(*e)), iso)
	if err != nil {
		return err
	}
	return p.Proxmox.WaitTask(ctx, upid, shortTask)
}

// destroyStep is the step that destroys a VM, for messages.
const destroyStep = "deleting the VM"

// storageBusy returns another VM whose disks Proxmox still deletes from one of the storages
// in disks. Proxmox lists the whole storage to destroy a VM, which fails on Ceph while
// another disk is half deleted.
func (p *pass) storageBusy(ctx context.Context, vmid int, disks map[string][]string) (int, bool) {
	others := map[int]string{}
	p.mu.Lock()
	for id, d := range p.destroys {
		for storage := range d.disks {
			if id != vmid && len(disks[storage]) > 0 {
				others[id] = d.upid
			}
		}
	}
	p.mu.Unlock()
	for id, upid := range others {
		// A task Proxmox can't tell about holds up nothing: its node may be gone for good.
		ts, err := p.Proxmox.TaskStatus(ctx, upid)
		if err != nil {
			continue
		}
		if !ts.Done() {
			return id, true
		}
		// Don't ask again for each VM that is still to be deleted.
		p.mu.Lock()
		if d, ok := p.destroys[id]; ok && d.upid == upid {
			d.disks = nil
			p.destroys[id] = d
		}
		p.mu.Unlock()
	}
	return 0, false
}

// destroyed reports whether Proxmox says that it has destroyed a VM.
func (p *pass) destroyed(ctx context.Context, vmid int) bool {
	p.mu.Lock()
	upid := p.destroys[vmid].upid
	p.mu.Unlock()
	if upid == "" {
		return false
	}
	ts, err := p.Proxmox.TaskStatus(ctx, upid)
	return err == nil && ts.Done() && ts.Err() == nil
}

// refused records that Proxmox failed to destroy a VM. It reports whether that has gone on
// for longer than destroyPatience.
func (p *pass) refused(vmid int) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	d := p.destroys[vmid]
	if d.refusals.IsZero() {
		d.refusals = p.now()
		p.destroys[vmid] = d
	}
	return p.now().Sub(d.refusals) >= destroyPatience
}

// deleteVM drains a VM's Kubernetes node, shuts the VM down and destroys it. Its ISO is deleted once the VM is gone.
func (p *pass) deleteVM(ctx context.Context, e *v1alpha1.VMStatus, obs *observedVM) {
	node, vmid, cfg := obs.res.Node, int(e.VMID), obs.cfg
	p.busy = true
	if vol := volumeOf(cfg["ide2"]); strings.Contains(vol, ":iso/"+isoPrefix) {
		p.mu.Lock()
		p.isos[vmid] = vol
		p.mu.Unlock()
	}
	if lock := cfg["lock"]; lock != "" {
		e.Message = fmt.Sprintf("waiting for Proxmox lock %q", lock)
		return
	}
	// run follows the task of a step and reports whether the step is done.
	run := func(step, upid string, err error) bool {
		working := false
		if err == nil {
			working, err = p.follow(ctx, vmid, step, upid)
		}
		e.Message = step
		if err != nil && !p.gone(ctx, vmid, err) {
			e.Message = fmt.Sprintf("%s: %v", step, err)
			switch {
			case proxmox.IsTransient(err):
			case step == destroyStep && proxmox.IsTaskError(err) && !p.refused(vmid):
				vmLog(ctx, e).Info("Proxmox couldn't delete the VM yet; trying again", "error", err.Error())
			default:
				p.errs = append(p.errs, fmt.Errorf("VM %s: %s", e.Name, e.Message))
			}
		}
		return err == nil && !working
	}
	step, working, err := p.pending(ctx, vmid)
	if working {
		e.Message = step
		return
	}
	if err != nil {
		if step == destroyStep {
			p.refused(vmid) // since now, if it wasn't before
		}
		// The step below is tried again.
		vmLog(ctx, e).Info("a Proxmox task failed on a VM being deleted", "step", step, "error", err.Error())
	}
	running, err := p.isRunning(ctx, e, obs)
	if err != nil {
		run("reading the VM's status", "", err)
		return
	}
	if running {
		if !p.drain(ctx, e) {
			return
		}
		// Only a guest that shuts down gives its address back to the DHCP server. Without
		// an address there is nothing to give back.
		var upid string
		if len(e.Addresses) > 0 {
			upid, err = p.Proxmox.ShutdownVM(ctx, node, vmid, shutdownTimeout)
		} else {
			upid, err = p.Proxmox.StopVM(ctx, node, vmid)
		}
		if !run("stopping the VM", upid, err) {
			return
		}
	}
	disks := ownDisks(cfg, vmid)
	if other, busy := p.storageBusy(ctx, vmid, disks); busy {
		e.Message = fmt.Sprintf("waiting until the disks of VM %d are deleted from the same storage", other)
		return
	}
	// Once it's destroyed, the next pass sees the VM gone.
	upid, err := p.Proxmox.DeleteVM(ctx, node, vmid)
	if err == nil {
		p.mu.Lock()
		p.destroys[vmid] = destroy{upid: upid, disks: disks, refusals: p.destroys[vmid].refusals}
		p.mu.Unlock()
	}
	run(destroyStep, upid, err)
}

// cleanUp deletes what is left of a VM that is gone: its Kubernetes node and its cloud-init
// ISO.
func (p *pass) cleanUp(ctx context.Context, e *v1alpha1.VMStatus) error {
	if err := p.deleteNode(ctx, e); err != nil {
		return err
	}
	if err := p.deleteISO(ctx, e); err != nil {
		return err
	}
	p.forget(int(e.VMID))
	return nil
}

// staysFor returns the entry of a VM that is gone but stays in the status, because what is left of it
// couldn't be deleted. The next pass tries again, also after a restart.
func (p *pass) staysFor(e v1alpha1.VMStatus, err error) v1alpha1.VMStatus {
	p.errs = append(p.errs, fmt.Errorf("VM %s is gone: %w", e.Name, err))
	e.Phase, e.Message = v1alpha1.VMPhaseDeleting, fmt.Sprintf("the VM is gone; %v", err) // so that another can take its place
	return e
}

// forget drops what is remembered of a VM that is gone. Proxmox gives its VMID to another one.
func (p *pass) forget(vmid int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.tasks, vmid)
	delete(p.isos, vmid)
	delete(p.destroys, vmid)
	delete(p.labelled, vmid)
	delete(p.firewalls, vmid)
	delete(p.unseen, vmid)
	delete(p.unfinished, vmid)
}

// fail records a VM that couldn't be created; it is dropped from the status, and
// creating VMs backs off. With blame, other Proxmox nodes are preferred for a while.
func (p *pass) fail(ctx context.Context, e v1alpha1.VMStatus, blame bool, msg string) {
	p.failures = append(p.failures, msg)
	vmCreateFailures.WithLabelValues(p.nodePool.Name).Inc()
	p.event(ctx, &e, warning, "CreateFailed", "%s", msg)
	p.mu.Lock()
	delete(p.tasks, int(e.VMID))
	if blame {
		if p.failedNodes[p.nodePool.Name] == nil {
			p.failedNodes[p.nodePool.Name] = map[string]time.Time{}
		}
		p.failedNodes[p.nodePool.Name][e.Node] = p.now()
	}
	p.failedVMIDs[int(e.VMID)] = p.now()
	p.mu.Unlock()
	p.setBackoff()
	p.countFailure(e, msg)
}

// recentlyFailed returns the Proxmox nodes where creating a VM of the pool failed within
// nodeAvoidance, and when.
func (p *pass) recentlyFailed() map[string]time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	recent := map[string]time.Time{}
	for node, at := range p.failedNodes[p.nodePool.Name] {
		if p.now().Sub(at) < nodeAvoidance {
			recent[node] = at
		}
	}
	return recent
}

// recentlyFailedVMIDs returns the VMIDs with which creating a VM failed within
// nodeAvoidance. A disk image that an old VM left behind blocks its VMID, for example.
func (p *pass) recentlyFailedVMIDs() map[int]bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	recent := map[int]bool{}
	for vmid, at := range p.failedVMIDs {
		if p.now().Sub(at) < nodeAvoidance {
			recent[vmid] = true
		} else {
			delete(p.failedVMIDs, vmid)
		}
	}
	return recent
}

func (p *pass) forgetFailures() {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.backoffs, p.nodePool.Name)
	delete(p.failedNodes, p.nodePool.Name)
	delete(p.emptyChecks, p.nodePool.Name)
}

// cloneNew starts the clones of the VMs this pass recorded. It reports whether any
// failed, in which case their entries were removed and the status must be stored
// again.
func (p *pass) cloneNew(ctx context.Context) bool {
	failed := false
	for name, tpl := range p.newVMs {
		i := slices.IndexFunc(p.nodePool.Status.VMs, func(e v1alpha1.VMStatus) bool { return e.Name == name })
		e := p.nodePool.Status.VMs[i]
		if !p.keepsAddresses(&e) {
			p.fail(ctx, e, false, "the CRD of VMNodePools is from an earlier version and can't store static addresses: apply the chart's CRDs")
			p.nodePool.Status.VMs = slices.Delete(p.nodePool.Status.VMs, i, i+1)
			failed = true
			continue
		}
		upid, err := p.Proxmox.CloneVM(ctx, tpl.Node, int(tpl.VMID), proxmox.CloneOptions{
			NewID:       int(e.VMID),
			Name:        e.Name,
			Description: description(p.ClusterID, p.nodePool.Name, p.origin(tpl, sizeOf(p.nodePool, &e))) + patternLine(p.patterns[name]) + addressLines(e.AssignedAddress, e.ExtraAddresses),
			Pool:        p.Pool,
			Storage:     p.cic.Spec.Storage,
			Linked:      p.cic.Spec.CloneMode == v1alpha1.CloneLinked,
			Target:      e.Node,
		})
		if err != nil && shuttingDown(ctx) {
			return failed // the clone may have started: the next leader finds out
		}
		if err != nil {
			p.fail(ctx, e, !proxmox.IsLocked(err), fmt.Sprintf("cloning template %d to VM %s (VMID %d) on %s: %v", tpl.VMID, e.Name, e.VMID, e.Node, err))
			p.nodePool.Status.VMs = slices.Delete(p.nodePool.Status.VMs, i, i+1)
			failed = true
			continue
		}
		p.forget(int(e.VMID)) // an earlier VM may have gone unnoticed
		p.mu.Lock()
		p.tasks[int(e.VMID)] = vmTask{upid: upid, step: "cloning the template"}
		p.mu.Unlock()
		p.event(ctx, &e, normal, "Creating", "cloning template %d to VM %s (VMID %d) on %s", tpl.VMID, e.Name, e.VMID, e.Node)
	}
	return failed
}

// readyCondition summarises the pool.
func (p *pass) readyCondition() metav1.Condition {
	if p.problem != nil {
		return *p.problem
	}
	vms := p.nodePool.Status.VMs
	if p.deleting {
		return notReady(v1alpha1.ReasonDeleting, "deleting %d VM(s)", len(vms))
	}
	desired := wanted(p.nodePool)
	active := activeVMs(vms)
	ready, deletingCount := 0, p.leavingVMs()
	var failed, waiting, offline []string
	for _, i := range active {
		if _, ok := p.offline[int(vms[i].VMID)]; ok {
			offline = append(offline, vms[i].Name+": "+vms[i].Message)
			continue
		}
		switch vms[i].Phase {
		case v1alpha1.VMPhaseReady:
			ready++
		case v1alpha1.VMPhaseFailed:
			failed = append(failed, vms[i].Name+": "+vms[i].Message)
		default:
			if vms[i].Message != "" {
				waiting = append(waiting, vms[i].Name+": "+vms[i].Message)
			}
		}
	}
	failed = append(failed, p.failures...)
	summary := fmt.Sprintf("%d/%d VMs ready", ready, desired)
	if n := len(vms) - len(active) - deletingCount; n > 0 {
		summary += fmt.Sprintf(", and %d to delete when their Proxmox node is back", n)
	}
	switch {
	case len(failed) > 0:
		return notReady(v1alpha1.ReasonVMFailed, "%s; %s", summary, list(failed, "; "))
	case len(offline) > 0:
		return notReady(v1alpha1.ReasonProxmoxNodeOffline, "%s; %s", summary, list(offline, "; "))
	case p.limit != "" && len(active) < desired:
		return notReady(v1alpha1.ReasonLimitReached, "%s; %s", summary, p.limit)
	case ready == desired && len(active) == desired && deletingCount == 0:
		return metav1.Condition{Status: metav1.ConditionTrue, Reason: v1alpha1.ReasonReady, Message: summary}
	case deletingCount > 0:
		return notReady(v1alpha1.ReasonProvisioning, "%s; deleting %d VM(s)", summary, deletingCount)
	default:
		return notReady(v1alpha1.ReasonProvisioning, "%s", list(append([]string{summary}, waiting...), "; "))
	}
}

// setConditions sets both conditions and the counters of the status.
func (p *pass) setConditions(configCond, ready metav1.Condition) {
	ready.Type = v1alpha1.ConditionReady
	for _, c := range []metav1.Condition{configCond, ready} {
		c.ObservedGeneration = p.nodePool.Generation
		meta.SetStatusCondition(&p.nodePool.Status.Conditions, c)
	}
	st := &p.nodePool.Status
	st.Replicas = int32(len(activeVMs(st.VMs))) //nolint:gosec // small
	st.ReadyReplicas = 0
	for _, e := range st.VMs {
		if e.Phase == v1alpha1.VMPhaseReady {
			st.ReadyReplicas++
		}
	}
	res := p.resources()
	st.Resources = &res
}

// result says when to look at the node pool again.
func (p *pass) result() ctrl.Result {
	if p.busy || len(p.errs) > 0 {
		return ctrl.Result{RequeueAfter: busyRequeue}
	}
	if !p.retryAt.IsZero() {
		// The time may have come during this pass, so it isn't compared with the clock again.
		return ctrl.Result{RequeueAfter: max(p.retryAt.Sub(p.now()), time.Second)}
	}
	for _, e := range p.nodePool.Status.VMs {
		if _, ok := p.offline[int(e.VMID)]; ok {
			return ctrl.Result{RequeueAfter: failedRequeue}
		}
		switch e.Phase {
		case v1alpha1.VMPhaseReady:
		case v1alpha1.VMPhaseFailed:
			// Still checked, but not every few seconds.
			return ctrl.Result{RequeueAfter: failedRequeue}
		default:
			return ctrl.Result{RequeueAfter: busyRequeue}
		}
	}
	if p.recheck > 0 {
		return ctrl.Result{RequeueAfter: min(p.recheck, p.ResyncPeriod)}
	}
	return ctrl.Result{RequeueAfter: p.ResyncPeriod}
}

func (p *pass) backoff() (backoff, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	b, ok := p.backoffs[p.nodePool.Name]
	return b, ok && p.now().Before(b.until)
}

func (p *pass) setBackoff() {
	p.mu.Lock()
	defer p.mu.Unlock()
	b := p.backoffs[p.nodePool.Name]
	b.delay = min(max(2*b.delay, minBackoff), maxBackoff)
	b.until = p.now().Add(b.delay)
	p.backoffs[p.nodePool.Name] = b
	p.retryAt = b.until
}

func (p *pass) resetBackoff() {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.backoffs, p.nodePool.Name)
}

// activeVMs returns the indexes of the VMs not being deleted.
func activeVMs(vms []v1alpha1.VMStatus) []int {
	var out []int
	for i, e := range vms {
		if e.Phase != v1alpha1.VMPhaseDeleting {
			out = append(out, i)
		}
	}
	return out
}

func createdAt(e v1alpha1.VMStatus, fallback time.Time) time.Time {
	if e.CreatedAt != nil {
		return e.CreatedAt.Time
	}
	return fallback
}

func ptrValue[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}

func boolParam(b bool) string {
	if b {
		return "1"
	}
	return "0"
}
