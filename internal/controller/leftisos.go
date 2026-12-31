package controller

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

// leftISO is the cloud-init ISO of a VM that is gone, which couldn't be deleted yet.
type leftISO struct {
	volume string
	pool   string
	vm     v1alpha1.VMStatus
	since  time.Time
}

// key tells ISOs apart: on a local storage, two nodes can have the same volume.
func (i leftISO) key() string { return i.vm.Node + "/" + i.volume }

// leftISORetry is how often deleting an ISO is tried again, for leftISOPatience. A node pool that is
// being deleted waits for leftISOPoolPatience.
const (
	leftISORetry        = time.Minute
	leftISOPatience     = 24 * time.Hour
	leftISOPoolPatience = 10 * time.Minute
)

// deleteISO deletes the cloud-init ISO of a VM that is gone. If that fails, later passes try again.
// An error means that it can't tell yet where the ISO is.
func (p *pass) deleteISO(ctx context.Context, e *v1alpha1.VMStatus) error {
	p.mu.Lock()
	vol := p.isos[int(e.VMID)]
	p.mu.Unlock()
	if vol == "" {
		// The config names the storage, whether it's Ready or not.
		var cic v1alpha1.CloudInitConfig
		err := p.Get(ctx, types.NamespacedName{Name: p.nodePool.Spec.CloudInitConfigRef.Name}, &cic)
		if client.IgnoreNotFound(err) != nil {
			return fmt.Errorf("reading its CloudInitConfig, to delete its cloud-init ISO: %w", err)
		}
		if err == nil {
			vol = isoVolume(cic.Spec.ISOStorage, initialName(*e))
		}
	}
	if vol == "" {
		vmLog(ctx, e).Info("can't tell where a cloud-init ISO is without its CloudInitConfig; delete it by hand", "file", isoFile(initialName(*e)), "proxmoxNode", e.Node)
		return nil
	}
	p.mu.Lock()
	delete(p.isos, int(e.VMID))
	p.mu.Unlock()
	p.tryISO(ctx, leftISO{volume: vol, pool: p.nodePool.Name, vm: *e, since: p.now()})
	return nil
}

// tryISO deletes an ISO, or remembers it for a later pass.
func (p *pass) tryISO(ctx context.Context, iso leftISO) {
	storage, _, _ := strings.Cut(iso.volume, ":")
	upid, err := p.Proxmox.DeleteVolume(ctx, iso.vm.Node, storage, iso.volume)
	if err == nil {
		err = p.Proxmox.WaitTask(ctx, upid, shortTask)
	}
	again := err != nil && !proxmox.IsNotFound(err)
	if again && (proxmox.IsForbidden(err) || p.now().Sub(iso.since) >= leftISOPatience) {
		vmLog(ctx, &iso.vm).Info("couldn't delete a cloud-init ISO; delete it by hand", "volume", iso.volume, "error", err.Error())
		again = false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if !again {
		delete(p.leftISOs, iso.key())
		return
	}
	if _, known := p.leftISOs[iso.key()]; !known {
		vmLog(ctx, &iso.vm).Info("couldn't delete a cloud-init ISO; trying again", "volume", iso.volume, "error", err.Error())
	}
	p.leftISOs[iso.key()] = iso
	p.recheckIn(leftISORetry)
}

// deleteLeftISOs tries again to delete the ISOs of the node pool's VMs that are gone.
func (p *pass) deleteLeftISOs(ctx context.Context) {
	var left []leftISO
	p.mu.Lock()
	for key, iso := range p.leftISOs {
		switch {
		case iso.pool != p.nodePool.Name:
		case slices.ContainsFunc(p.nodePool.Status.VMs, func(e v1alpha1.VMStatus) bool { return initialName(e) == initialName(iso.vm) }):
			delete(p.leftISOs, key) // with spec.vmNames, a new VM can have the name, and then the ISO is its own
		default:
			left = append(left, iso)
		}
	}
	p.mu.Unlock()
	for _, iso := range left {
		p.tryISO(ctx, iso)
	}
}

// waitsForISOs is true while a node pool that is being deleted should stay for the ISOs that are
// left. After leftISOPoolPatience it goes without them.
func (p *pass) waitsForISOs(ctx context.Context) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	wait := false
	for key, iso := range p.leftISOs {
		if iso.pool != p.nodePool.Name {
			continue
		}
		if p.now().Sub(iso.since) < leftISOPoolPatience {
			wait = true
			continue
		}
		vmLog(ctx, &iso.vm).Info("couldn't delete a cloud-init ISO; delete it by hand", "volume", iso.volume)
		delete(p.leftISOs, key)
	}
	return wait
}
