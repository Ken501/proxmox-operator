package controller

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"k8s.io/apimachinery/pkg/api/meta"
	ctrl "sigs.k8s.io/controller-runtime"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

// Which VMs were built from another configuration or template than a new one would be. When
// that can't be told, a VM keeps what was last known about it: an outage must not make VMs
// outdated.

// descHashKey says in a VM's description with which key its configuration hash was made. With
// another key, the hashes can't be compared.
const descHashKey = "pvekit.dev/hash-key"

// keyID tells keys apart without giving anything away: they are random, and long.
func keyID(key []byte) string {
	sum := sha256.Sum256(append([]byte("id:"), key...))
	return hex.EncodeToString(sum[:])[:8]
}

// markOutdated updates what makes each VM outdated, and how many are.
func (p *pass) markOutdated(ctx context.Context) {
	st := &p.nodePool.Status
	defer func() {
		st.OutdatedVMs = 0
		for _, i := range activeVMs(st.VMs) {
			if isOld(&st.VMs[i]) {
				st.OutdatedVMs++
			}
		}
	}()
	p.markRequested()
	// A VM that is still being created isn't in p.vms until the next pass.
	if p.cic == nil || p.problem != nil || p.deleting || len(p.vms) == 0 {
		return
	}
	log := ctrl.LoggerFrom(ctx)
	key, err := hashKey(ctx, p.Reader, p.Client, p.Namespace)
	if err != nil {
		log.Info("couldn't compare the VMs with the configuration; trying again", "error", err.Error())
		return
	}
	built, err := p.builtTemplates(ctx)
	if err != nil {
		log.Info("couldn't compare the VMs with the templates; trying again", "error", err.Error())
		return
	}
	var hashes []string
	for _, size := range sizesOf(p.nodePool) {
		hashes = append(hashes, configHash(key, p.nodePool, size, p.cic))
	}
	templates := matchTemplates(p.guests, p.cic.Spec.Template)

	versions := p.otherVersions(ctx)
	for i := range st.VMs {
		e := &st.VMs[i]
		other, known := versions[e.Name]
		if !known {
			other = slices.Contains(e.Outdated, v1alpha1.OutdatedVersions)
		}
		obs := p.vms[int(e.VMID)]
		if obs == nil {
			continue
		}
		values := descriptionValues(obs.cfg["description"])
		hash, madeWith := values[v1alpha1.ConfigHashAnnotation], values[descHashKey]
		asked := slices.DeleteFunc(slices.Clone(e.Outdated), func(r v1alpha1.OutdatedReason) bool { return !isRequest(r) })
		e.Outdated = nil
		if hash != "" && (madeWith == "" || madeWith == keyID(key)) && !slices.Contains(hashes, hash) {
			e.Outdated = append(e.Outdated, v1alpha1.OutdatedConfiguration)
		}
		if vmid, ok := templateVMID(values[v1alpha1.TemplateAnnotation]); ok && p.isOldTemplate(e, vmid, templates, built) {
			e.Outdated = append(e.Outdated, v1alpha1.OutdatedTemplate)
		}
		if other {
			e.Outdated = append(e.Outdated, v1alpha1.OutdatedVersions)
		}
		e.Outdated = append(e.Outdated, asked...)
	}
}

// isOldTemplate reports whether a new VM would no longer be cloned from the template with this
// VMID that e was cloned from.
func (p *pass) isOldTemplate(e *v1alpha1.VMStatus, vmid int32, now []v1alpha1.TemplateRef, built []v1alpha1.BuiltTemplate) bool {
	if len(now) == 0 {
		return false
	}
	if !slices.ContainsFunc(now, func(t v1alpha1.TemplateRef) bool { return t.VMID == vmid }) {
		// Proxmox doesn't say what the guests on an offline node are.
		return !slices.ContainsFunc(p.guests, func(g proxmox.Resource) bool {
			return int64(g.VMID) == int64(vmid) && !online(p.nodes, g.Node)
		})
	}
	// A VMTemplate's newer template can have the VMID of one that is gone.
	return e.CreatedAt != nil && slices.ContainsFunc(built, func(t v1alpha1.BuiltTemplate) bool {
		return t.VMID == vmid && t.Phase == v1alpha1.TemplatePhaseReady && t.Since != nil && e.CreatedAt.Before(t.Since)
	})
}

// builtTemplates returns the templates the operator has built itself.
func (p *pass) builtTemplates(ctx context.Context) (built []v1alpha1.BuiltTemplate, err error) {
	var list v1alpha1.VMTemplateList
	if err := p.List(ctx, &list); meta.IsNoMatchError(err) {
		return nil, nil // its CRD is optional
	} else if err != nil {
		return nil, fmt.Errorf("listing VMTemplates: %w", err)
	}
	for _, t := range list.Items {
		built = append(built, t.Status.Templates...)
	}
	return built, nil
}

// templateVMID returns the VMID in "name (9000)", as origin records it.
func templateVMID(s string) (vmid int32, ok bool) {
	i := strings.LastIndex(s, " (")
	if i < 0 || !strings.HasSuffix(s, ")") {
		return 0, false
	}
	n, err := strconv.ParseInt(s[i+2:len(s)-1], 10, 32)
	return int32(n), err == nil
}
