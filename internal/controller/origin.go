package controller

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	ctrl "sigs.k8s.io/controller-runtime"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
)

// What a VM was built from is recorded in its Proxmox description when it is cloned, and
// shown as annotations of its Kubernetes node. Unlike the status, the description is still
// there when a VMNodePool is restored without its status.

// originKeys are the annotations, which are also the keys in the description.
var originKeys = []string{v1alpha1.ConfigHashAnnotation, v1alpha1.CreatedByAnnotation, v1alpha1.TemplateAnnotation}

// maxOriginValue bounds what is copied from a description, which people can edit in Proxmox.
const maxOriginValue = 253

// readKey reads the key that the hashes of new VMs are made with. A VM without a hash is never
// outdated, so none is created while the API server doesn't answer. A key that can't be used is
// no reason to create no VMs: that needs someone to repair it.
func (p *pass) readKey(ctx context.Context) error {
	key, err := hashKey(ctx, p.Reader, p.Client, p.Namespace)
	if unusable := (*problem)(nil); errors.As(err, &unusable) || apierrors.IsForbidden(err) {
		ctrl.LoggerFrom(ctx).Info("couldn't work out the configuration's hash; new VMs don't get the annotation "+v1alpha1.ConfigHashAnnotation, "error", err.Error())
		return nil
	}
	p.key = key
	return err
}

// origin returns what a VM cloned from tpl now is built from.
func (p *pass) origin(tpl v1alpha1.TemplateRef, size vmSize) map[string]string {
	origin := map[string]string{
		v1alpha1.CreatedByAnnotation: p.Version,
		v1alpha1.TemplateAnnotation:  fmt.Sprintf("%s (%d)", p.templateNames[tpl.VMID], tpl.VMID),
	}
	if p.key == nil {
		return origin
	}
	origin[v1alpha1.ConfigHashAnnotation] = configHash(p.key, p.nodePool, size, p.cic)
	origin[descHashKey] = keyID(p.key)
	return origin
}

// configHash is the hash of what a node pool's VMs of a size are built from. It leaves out what
// makes no other VM: Proxmox tags, the ISO storage, how the disk is cloned, the ranges of static addresses, and where VMs are placed. The key keeps
// people who can read nodes from testing guesses of a password in the user data against it.
//
// Another hash means that a VM is out of date. So a new field may only be added in a way that
// keeps the hash of configurations that don't use it.
func configHash(key []byte, nodePool *v1alpha1.VMNodePool, size vmSize, cic *v1alpha1.CloudInitConfig) string {
	vm, c := nodePool.Spec.VM, cic.Spec
	var disk int64
	if vm.DiskSize != nil {
		disk = vm.DiskSize.Value()
	}
	network := c.Network
	if network.IPv4 != nil { // a longer range replaces no VMs
		v4 := *network.IPv4
		v4.Addresses, network.IPv4 = nil, &v4
	}
	mac := hmac.New(sha256.New, key)
	// Written to a hash, and made of plain values: this can't fail.
	_ = json.NewEncoder(mac).Encode([]any{
		size.cores, size.mib, disk, vm.CPUType, ptrValue(vm.StartOnBoot),
		c.Template, c.Storage, network, c.User, append([]string{}, c.SSHAuthorizedKeys...), c.UserData, ptrValue(c.InstallGuestAgent),
	})
	if len(c.ExtraNetworks) > 0 { // apart, so that the others keep their hash
		extra := slices.Clone(c.ExtraNetworks)
		for i := range extra {
			extra[i].IPv4.Addresses = nil
		}
		_ = json.NewEncoder(mac).Encode(extra)
	}
	if c.Firewall != nil { // its rules also reach VMs that run already
		_ = json.NewEncoder(mac).Encode(map[string]any{"firewall": true})
	}
	if len(vm.ExtraDisks) > 0 {
		var extra [][]any
		for _, d := range vm.ExtraDisks {
			extra = append(extra, []any{d.Name, d.Size.Value(), cmp.Or(d.Storage, c.Storage), d.SSD, d.Discard == nil || *d.Discard})
		}
		slices.SortFunc(extra, func(a, b []any) int { return cmp.Compare(a[0].(string), b[0].(string)) })
		_ = json.NewEncoder(mac).Encode(map[string]any{"extraDisks": extra})
	}
	if devices := mappingsOf(nodePool); len(devices) > 0 {
		slices.Sort(devices)
		_ = json.NewEncoder(mac).Encode(map[string]any{"pciDevices": devices})
	}
	return hex.EncodeToString(mac.Sum(nil))[:12]
}

// originOf returns the annotations for a VM's Kubernetes node from the VM's description. VMs
// created by an earlier version of the operator have none.
func originOf(desc string) map[string]string {
	values := descriptionValues(desc)
	origin := map[string]string{}
	for _, key := range originKeys {
		if v := values[key]; v != "" && len(v) <= maxOriginValue {
			origin[key] = v
		}
	}
	return origin
}
