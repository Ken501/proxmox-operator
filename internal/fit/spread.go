package fit

import (
	"fmt"
	"math"
	"slices"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	schedulinghelper "k8s.io/component-helpers/scheduling/corev1"
	"k8s.io/component-helpers/scheduling/corev1/nodeaffinity"
)

// Pods that must be spread evenly over nodes: topology spread constraints over the host name
// with DoNotSchedule. A pod may go to a node when the node then has at most maxSkew more of the
// counted pods than the node with the fewest.

// Spread is such a constraint of a pod, with the nodes as they are now.
type Spread struct {
	pods      labels.Selector
	namespace string
	self      int // 1 when the pod counts itself
	skew      int
	// domains is how many nodes there must be before the fewest pods on one count: until then,
	// it is as if another node had none.
	domains int
	// on is how many counted pods each node has that the pod could use, by host name.
	on     map[string]int
	fewest int
}

// Spreads are the constraints of pending pods.
type Spreads map[*corev1.Pod][]Spread

// Pods returns the pods in a namespace that match, on all nodes; "" stands for all namespaces.
type Pods func(namespace string, match labels.Selector) ([]corev1.Pod, error)

func hardSpread(pod *corev1.Pod) []corev1.TopologySpreadConstraint {
	var hard []corev1.TopologySpreadConstraint
	for _, c := range pod.Spec.TopologySpreadConstraints {
		if c.WhenUnsatisfiable == corev1.DoNotSchedule {
			hard = append(hard, c)
		}
	}
	return hard
}

// MustSpread reports whether a pod has constraints that SpreadOf looks at.
func MustSpread(pod *corev1.Pod) bool { return len(hardSpread(pod)) > 0 }

// spreadable returns why a pod's constraints can't be judged.
func spreadable(pod *corev1.Pod) error {
	for _, c := range hardSpread(pod) {
		if c.TopologyKey != corev1.LabelHostname {
			return fmt.Errorf("topology spread constraints with DoNotSchedule are only supported over %s, not %s", corev1.LabelHostname, c.TopologyKey)
		}
		if _, err := spreadSelector(pod, &c); err != nil {
			return fmt.Errorf("its topology spread constraint is invalid: %w", err)
		}
	}
	return nil
}

func spreadSelector(pod *corev1.Pod, c *corev1.TopologySpreadConstraint) (labels.Selector, error) {
	selector, err := metav1.LabelSelectorAsSelector(c.LabelSelector)
	if err != nil {
		return nil, err
	}
	for _, key := range c.MatchLabelKeys {
		if value, ok := pod.Labels[key]; ok {
			same, err := labels.NewRequirement(key, "in", []string{value})
			if err != nil {
				return nil, err
			}
			selector = selector.Add(*same)
		}
	}
	return selector, nil
}

// SpreadOf returns a pod's constraints. Nodes are all nodes of the cluster: by default, the
// scheduler also counts those whose taints keep the pod off.
func SpreadOf(pod *corev1.Pod, nodes []corev1.Node, pods Pods) ([]Spread, error) {
	if err := spreadable(pod); err != nil {
		return nil, err
	}
	var out []Spread
	for _, c := range hardSpread(pod) {
		selector, err := spreadSelector(pod, &c)
		if err != nil {
			return nil, err
		}
		s := Spread{pods: selector, namespace: pod.Namespace, skew: int(c.MaxSkew), domains: 1, on: map[string]int{}}
		if c.MinDomains != nil {
			s.domains = int(*c.MinDomains)
		}
		if s.counts(pod) {
			s.self = 1
		}
		host := map[string]string{}
		for i := range nodes {
			if name, ok := nodes[i].Labels[corev1.LabelHostname]; ok && isDomain(&nodes[i], pod, &c) {
				host[nodes[i].Name], s.on[name] = name, 0
			}
		}
		counted, err := pods(pod.Namespace, selector)
		if err != nil {
			return nil, err
		}
		for i := range counted {
			if name, ok := host[counted[i].Spec.NodeName]; ok && s.counts(&counted[i]) {
				s.on[name]++
			}
		}
		s.fewest = math.MaxInt
		for _, n := range s.on {
			s.fewest = min(s.fewest, n)
		}
		out = append(out, s)
	}
	return out, nil
}

// isDomain reports whether the scheduler counts a node for a constraint of a pod.
func isDomain(node *corev1.Node, pod *corev1.Pod, c *corev1.TopologySpreadConstraint) bool {
	if c.NodeAffinityPolicy == nil || *c.NodeAffinityPolicy == corev1.NodeInclusionPolicyHonor {
		if ok, err := nodeaffinity.GetRequiredNodeAffinity(pod).Match(node); err != nil || !ok {
			return false
		}
	}
	if c.NodeTaintsPolicy != nil && *c.NodeTaintsPolicy == corev1.NodeInclusionPolicyHonor {
		hard := func(t *corev1.Taint) bool { return t.Effect != corev1.TaintEffectPreferNoSchedule }
		if _, found := schedulinghelper.FindMatchingUntoleratedTaint(logr.Discard(), node.Spec.Taints, pod.Spec.Tolerations, hard, false); found {
			return false
		}
	}
	return true
}

// counts reports whether a pod is one of those to spread.
func (s *Spread) counts(pod *corev1.Pod) bool {
	return pod.Namespace == s.namespace && pod.DeletionTimestamp == nil &&
		pod.Status.Phase != corev1.PodSucceeded && pod.Status.Phase != corev1.PodFailed && s.pods.Matches(labels.Set(pod.Labels))
}

// allows reports whether a node with n counted pods can take the pod, next to more new nodes.
func (s *Spread) allows(n, more int) bool {
	fewest := s.fewest
	if len(s.on)+more < s.domains {
		fewest = 0
	}
	// Without other nodes, the new ones fill up together, and none is ahead of the others.
	return fewest == math.MaxInt || n+s.self-fewest <= s.skew
}

// Allow reports whether a pod's constraints let it go to a node there is.
func (s Spreads) Allow(pod *corev1.Pod, node *corev1.Node) bool {
	return !slices.ContainsFunc(s[pod], func(c Spread) bool { return !c.allows(c.on[node.Labels[corev1.LabelHostname]], 0) })
}
