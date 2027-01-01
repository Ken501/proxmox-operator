package fit

import (
	"cmp"
	"errors"
	"fmt"
	"slices"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Target is a node that pods could move to.
type Target struct {
	// Free is the node as Free returned it.
	Free *corev1.Node
	// Pods are those on the node.
	Pods []corev1.Pod
}

// Movable returns why a running pod must not be moved to another node, nil when it may be. The
// data in its emptyDir volumes would be lost, which emptyDir allows.
func Movable(pod *corev1.Pod, emptyDir bool) error {
	if err := Replaceable(pod, emptyDir); err != nil {
		return err
	}
	if len(antiAffinity(pod)) > 0 {
		return errors.New("moving pods with required pod anti-affinity isn't supported")
	}
	if MustJoin(pod) {
		return errors.New("moving pods with required pod affinity isn't supported")
	}
	if MustSpread(pod) {
		return errors.New("moving pods with topology spread constraints with DoNotSchedule isn't supported")
	}
	return Shape{}.judgeable(pod)
}

// Replaceable returns why evicting a pod would lose something, nil when another one takes its
// place. It says nothing about where that one can run.
func Replaceable(pod *corev1.Pod, emptyDir bool) error {
	switch owner := metav1.GetControllerOf(pod); {
	case owner == nil:
		return errors.New("nothing would create it again")
	case owner.Kind == "Job":
		return errors.New("it belongs to a Job, which would start over")
	}
	for _, v := range pod.Spec.Volumes {
		if v.HostPath != nil {
			return fmt.Errorf("its volume %s is on the node", v.Name)
		}
		if v.Ephemeral != nil {
			return fmt.Errorf("its volume %s would be deleted with it", v.Name)
		}
	}
	for _, v := range pod.Spec.Volumes { // last, so that the setting helps when it is named
		if v.EmptyDir != nil && !emptyDir {
			return fmt.Errorf("its emptyDir volume %s would be deleted, which disruption.deleteEmptyDirData allows", v.Name)
		}
	}
	return nil
}

// Move returns why not all of the pods have room on the targets together, nil when they have.
// It doesn't look for the best way to place them: when it finds none, there may still be one.
// The targets stay as they are.
func Move(pods []*corev1.Pod, targets []Target, volumes Volumes, emptyDir bool) error {
	free := make([]*corev1.Node, 0, len(targets))
	for _, t := range targets {
		if !t.Free.Spec.Unschedulable && !slices.ContainsFunc(t.Pods, keepsOthersOff) {
			free = append(free, t.Free.DeepCopy())
		}
	}
	// The largest first: the small ones then fill the gaps.
	pods = slices.Clone(pods)
	slices.SortStableFunc(pods, func(a, b *corev1.Pod) int {
		x, y := requests(a), requests(b)
		return cmp.Or(y.Memory().Cmp(*x.Memory()), y.Cpu().Cmp(*x.Cpu()))
	})
	for _, pod := range pods {
		if err := Movable(pod, emptyDir); err != nil {
			return fmt.Errorf("pod %s/%s: %w", pod.Namespace, pod.Name, err)
		}
		i := slices.IndexFunc(free, func(n *corev1.Node) bool {
			return admits(n, pod) == nil && fitsVolumes(n, pod, volumes) == nil && hasRoom(n, pod)
		})
		if i < 0 {
			return fmt.Errorf("pod %s/%s has no room on another node", pod.Namespace, pod.Name)
		}
		take(free[i].Status.Allocatable, pod)
	}
	return nil
}

// Admitted returns which of the pods no target takes because of its node selector, node affinity,
// tolerations or volumes, nil when there is one for each. It is for pods that Move doesn't judge:
// whether they find a place there depends on more.
func Admitted(pods []*corev1.Pod, targets []Target, volumes Volumes) error {
	for _, pod := range pods {
		if !slices.ContainsFunc(targets, func(t Target) bool { return admits(t.Free, pod) == nil && fitsVolumes(t.Free, pod, volumes) == nil }) {
			return fmt.Errorf("pod %s/%s can't run on another node", pod.Namespace, pod.Name)
		}
	}
	return nil
}

// keepsOthersOff reports whether a pod may keep other pods off its node, by rules that aren't
// judged here.
func keepsOthersOff(pod corev1.Pod) bool {
	if pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed {
		return false
	}
	return len(antiAffinity(&pod)) > 0
}

func hasRoom(node *corev1.Node, pod *corev1.Pod) bool {
	for name, q := range requests(pod) {
		if free, ok := node.Status.Allocatable[name]; !q.IsZero() && (!ok || q.Cmp(free) > 0) {
			return false
		}
	}
	return true
}
