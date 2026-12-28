package fit

import (
	"errors"
	"fmt"
	"slices"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
)

// Pods that must not share a node: required anti-affinity over the host name.

// rule is one such term of a pod.
type rule struct {
	pods       labels.Selector
	namespaces []string // nil means all
}

func (r rule) matches(pod *corev1.Pod) bool {
	return (r.namespaces == nil || slices.Contains(r.namespaces, pod.Namespace)) && r.pods.Matches(labels.Set(pod.Labels))
}

func antiAffinity(pod *corev1.Pod) []corev1.PodAffinityTerm {
	if a := pod.Spec.Affinity; a != nil && a.PodAntiAffinity != nil {
		return a.PodAntiAffinity.RequiredDuringSchedulingIgnoredDuringExecution
	}
	return nil
}

// rules returns the pods that a pod can't share a node with. The error says which of its terms
// can't be judged; the others are returned all the same.
func rules(pod *corev1.Pod) ([]rule, error) {
	var out []rule
	var errs error
	for _, t := range antiAffinity(pod) {
		if t.TopologyKey != corev1.LabelHostname {
			errs = fmt.Errorf("required pod anti-affinity is only supported over %s, not %s", corev1.LabelHostname, t.TopologyKey)
			continue
		}
		selector, err := metav1.LabelSelectorAsSelector(t.LabelSelector)
		if err != nil {
			errs = fmt.Errorf("its pod anti-affinity is invalid: %w", err)
			continue
		}
		r := rule{pods: selector, namespaces: t.Namespaces}
		switch s := t.NamespaceSelector; {
		case s == nil && len(t.Namespaces) == 0:
			r.namespaces = []string{pod.Namespace}
		case s == nil:
		case len(s.MatchLabels)+len(s.MatchExpressions) == 0:
			r.namespaces = nil
		default:
			errs = errors.New("required pod anti-affinity with a namespaceSelector isn't supported")
			continue
		}
		out = append(out, r)
	}
	return out, errs
}

// Apart returns the first of the pods on a node that a pod can't run next to, nil when there is
// none. It is enough that one of the two excludes the other.
func Apart(pod *corev1.Pod, on []corev1.Pod) *corev1.Pod {
	own, _ := rules(pod)
	for i := range on {
		other := &on[i]
		if phase := other.Status.Phase; phase == corev1.PodSucceeded || phase == corev1.PodFailed {
			continue
		}
		theirs, _ := rules(other)
		if excludes(own, other) || excludes(theirs, pod) {
			return other
		}
	}
	return nil
}

func excludes(rules []rule, pod *corev1.Pod) bool {
	return slices.ContainsFunc(rules, func(r rule) bool { return r.matches(pod) })
}
