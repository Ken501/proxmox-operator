package controller

import (
	"fmt"
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/fit"
)

// What keeps the operator from adding VMs that don't help, again and again.

const (
	// minTryAgain and maxTryAgain bound how long after adding a VM for a pod the operator adds
	// another one for the same pod. The time doubles with each.
	minTryAgain = 5 * time.Minute
	maxTryAgain = 4 * time.Hour
)

// try is how often VMs were added for a pod that still waits, and when last.
type try struct {
	times int
	at    time.Time
}

func (t try) again() time.Time {
	wait := minTryAgain
	for i := 1; i < t.times && wait < maxTryAgain; i++ {
		wait *= 2
	}
	return t.at.Add(min(wait, maxTryAgain))
}

// triedFor remembers that VMs are added for the pods. It is another try when the earlier VMs
// have arrived, and otherwise part of the same one. A replica that takes over starts afresh.
func (p *pass) triedFor(pods []*corev1.Pod, another bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.tried == nil {
		p.tried = map[types.UID]try{}
	}
	for _, pod := range pods {
		times := p.tried[pod.UID].times
		if another || times == 0 {
			times++
		}
		p.tried[pod.UID] = try{times: times, at: p.now()}
	}
}

// withoutTried returns the pods for which a VM may be added now. The others go to left.
func (p *pass) withoutTried(pods []*corev1.Pod, groups fit.Groups, left map[*corev1.Pod]string) []*corev1.Pod {
	p.mu.Lock()
	defer p.mu.Unlock()
	pods = slices.DeleteFunc(slices.Clone(pods), func(pod *corev1.Pod) bool {
		t, ok := p.tried[pod.UID]
		if !ok || !p.now().Before(t.again()) {
			return false
		}
		left[pod] = fmt.Sprintf("VMs were added for it %d time(s), and it still has no place; the next one isn't added before %s", t.times, t.again().UTC().Format(time.RFC3339))
		return true
	})
	pods, dropped := groups.Keep(pods, nil)
	for _, pod := range dropped {
		left[pod] = "VMs were added for a pod that it must run next to, which still has no place"
	}
	return pods
}

// forgetTried forgets the pods that no longer wait.
func (p *pass) forgetTried(pending []*corev1.Pod) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for uid := range p.tried {
		if !slices.ContainsFunc(pending, func(pod *corev1.Pod) bool { return pod.UID == uid }) {
			delete(p.tried, uid)
		}
	}
}

// learnOffer stores the least that the node pool's nodes of the current size offer to pods. It
// is kept when they are gone, for a pool that starts from zero again.
func (p *pass) learnOffer(nodes []corev1.Node) {
	np := p.nodePool
	vm := &np.Spec.VM
	size := vmLabels(np, v1alpha1.VMStatus{}, vm.Cores, mib(vm.Memory))
	var least corev1.ResourceList
	for i := range nodes {
		node := &nodes[i]
		if node.Labels[nodePoolLabel] != np.Name || node.Labels[cpuLabel] != size[cpuLabel] || node.Labels[memoryLabel] != size[memoryLabel] || !isNodeReady(node) {
			continue
		}
		if least == nil {
			least = node.Status.Allocatable.DeepCopy()
			continue
		}
		for name, q := range least {
			switch other, ok := node.Status.Allocatable[name]; {
			case !ok:
				delete(least, name)
			case other.Cmp(q) < 0:
				least[name] = other.DeepCopy()
			}
		}
	}
	if len(least) > 0 {
		np.Status.NodeOffer = &v1alpha1.NodeOffer{Cores: vm.Cores, Memory: vm.Memory, DiskSize: vm.DiskSize, Allocatable: least}
	}
}

func sameSize(o *v1alpha1.NodeOffer, vm *v1alpha1.VMSpec) bool {
	if (o.DiskSize == nil) != (vm.DiskSize == nil) || o.DiskSize != nil && o.DiskSize.Cmp(*vm.DiskSize) != 0 {
		return false
	}
	return o.Cores == vm.Cores && o.Memory.Cmp(vm.Memory) == 0
}
