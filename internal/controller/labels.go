package controller

import (
	"context"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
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

const (
	// rolePrefix starts the label that gives a node a role. The operator sets it once the
	// node has joined: a kubelet that is told to give itself a role doesn't start.
	rolePrefix  = "node-role.kubernetes.io/"
	defaultRole = "worker"
	// roleAnnotation is the role the operator gave a node, so that it can take it away
	// again without touching roles that others gave.
	roleAnnotation = "pvekit.dev/node-role"
)

// roleOf returns the role of a node pool's nodes, "" for none.
func roleOf(nodePool *v1alpha1.VMNodePool) string {
	if k := nodePool.Spec.Kubernetes; k != nil && k.Role != nil {
		return *k.Role
	}
	return defaultRole
}

// setRole gives a node its role, in place of the one the operator gave it before.
func setRole(node *corev1.Node, role string) {
	if old := node.Annotations[roleAnnotation]; old != "" && old != role {
		delete(node.Labels, rolePrefix+old)
		delete(node.Annotations, roleAnnotation)
	}
	if role != "" {
		node.Labels[rolePrefix+role] = ""
		node.Annotations[roleAnnotation] = role
	}
}

// labelled is when a VM's node was last checked for its labels and annotations, and which
// they were.
type labelled struct {
	role        string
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
		role := roleOf(p.nodePool)
		check := labelled{role: role, labels: formatLabels(want), annotations: formatLabels(origin), at: p.now()}
		p.mu.Lock()
		last := p.labelled[int(e.VMID)]
		fresh := last.role == check.role && last.labels == check.labels && last.annotations == check.annotations && check.at.Sub(last.at) < p.ResyncPeriod/2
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
			setRole(node, role)
			if maps.Equal(base.Labels, node.Labels) && maps.Equal(base.Annotations, node.Annotations) {
				continue
			}
			if err = p.Patch(ctx, node, client.MergeFrom(base)); err == nil {
				vmLog(ctx, e).Info("updated the labels and annotations of Kubernetes node "+e.Name, "role", role, "labels", check.labels, "annotations", check.annotations)
			}
		}
		if node == nil {
			// Not joined yet: look again in the next pass, which its HostConfig starts.
			p.mu.Lock()
			delete(p.labelled, int(e.VMID))
			p.mu.Unlock()
		}
		if client.IgnoreNotFound(err) != nil {
			vmLog(ctx, e).Info("couldn't update the labels and annotations of Kubernetes node "+e.Name+"; trying again later", "error", err.Error())
		}
	}
}
