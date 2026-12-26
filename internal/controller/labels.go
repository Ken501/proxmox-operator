package controller

import (
	"context"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
)

// Labels on the Kubernetes nodes of a VMNodePool's VMs, besides nodePoolLabel. They are set
// when a VM joins, and kept up to date with LabelNodes.
const (
	proxmoxNodeLabel = "pvekit.dev/proxmox-node"
	vmidLabel        = "pvekit.dev/vmid"
	configLabel      = "pvekit.dev/cloudinitconfig"
	cpuLabel         = "pvekit.dev/cpu"
	memoryLabel      = "pvekit.dev/memory" // MiB, a number so that Gt and Lt work
)

// labelled is when a VM's node was last checked for its labels and annotations, and which
// they were.
type labelled struct {
	labels      string
	annotations string
	at          time.Time
}

// vmLabels returns the labels of a VM's node. Values that Kubernetes doesn't allow in a
// label, such as a name of more than 63 characters, are left out.
func vmLabels(nodePool *v1alpha1.VMNodePool, e v1alpha1.VMStatus, cores int32, memoryMiB int64) map[string]string {
	labels := map[string]string{
		nodePoolLabel:    nodePool.Name,
		proxmoxNodeLabel: e.Node,
		vmidLabel:        strconv.Itoa(int(e.VMID)),
		configLabel:      nodePool.Spec.CloudInitConfigRef.Name,
		cpuLabel:         strconv.Itoa(int(cores)),
		memoryLabel:      strconv.FormatInt(memoryMiB, 10),
	}
	maps.DeleteFunc(labels, func(_, v string) bool { return v == "" || len(validation.IsValidLabelValue(v)) > 0 })
	return labels
}

// formatLabels writes labels as the kubelet's --node-labels takes them. Annotations are
// written like that in the log.
func formatLabels(labels map[string]string) string {
	pairs := make([]string, 0, len(labels))
	for _, k := range slices.Sorted(maps.Keys(labels)) {
		pairs = append(pairs, k+"="+labels[k])
	}
	return strings.Join(pairs, ",")
}

// labelNodes corrects the labels of the VMs' Kubernetes nodes, for example after a VM moved
// to another Proxmox node, and annotates the nodes with what their VMs were built from. A node is read once in a while only, or when its VM changed.
func (p *pass) labelNodes(ctx context.Context) {
	if !p.LabelNodes {
		return
	}
	for i := range p.nodePool.Status.VMs {
		e := &p.nodePool.Status.VMs[i]
		obs, ok := p.vms[int(e.VMID)]
		if !ok || e.Phase != v1alpha1.VMPhaseReady || !managed(obs.cfg) {
			continue
		}
		cores, memory := p.size(obs)
		want := vmLabels(p.nodePool, *e, cores, memory)
		origin := originOf(obs.cfg["description"])
		check := labelled{labels: formatLabels(want), annotations: formatLabels(origin), at: p.now()}
		p.mu.Lock()
		last := p.labelled[int(e.VMID)]
		fresh := last.labels == check.labels && last.annotations == check.annotations && check.at.Sub(last.at) < p.ResyncPeriod/2
		if !fresh {
			p.labelled[int(e.VMID)] = check
		}
		p.mu.Unlock()
		if fresh {
			continue
		}
		node, err := p.kubeNode(ctx, e.Name)
		if err == nil && node != nil {
			base := node.DeepCopy()
			maps.Copy(node.Labels, want)
			if node.Annotations == nil {
				node.Annotations = map[string]string{}
			}
			maps.Copy(node.Annotations, origin)
			if maps.Equal(base.Labels, node.Labels) && maps.Equal(base.Annotations, node.Annotations) {
				continue
			}
			if err = p.Patch(ctx, node, client.MergeFrom(base)); err == nil {
				vmLog(ctx, e).Info("updated the labels and annotations of Kubernetes node "+e.Name, "labels", check.labels, "annotations", check.annotations)
			}
		}
		if client.IgnoreNotFound(err) != nil {
			vmLog(ctx, e).Info("couldn't update the labels and annotations of Kubernetes node "+e.Name+"; trying again later", "error", err.Error())
		}
	}
}
