package fit

import (
	"errors"
	"maps"
	"slices"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Pods that must run next to others: required affinity over the host name. A new VM only helps
// such a pod when a pod it needs goes there too. The scheduler makes one exception: when no
// such pod runs anywhere and the pod is one itself, it may go first.

// Offer is a kind of VM that pods can get.
type Offer struct {
	Shape Shape
	Node  *corev1.Node // what Shape.Node returned
}

// Groups are the pending pods that must share a node with others, by pod.
type Groups map[*corev1.Pod]*member

// member is a pod of a group.
type member struct {
	pod    *corev1.Pod
	group  *group
	needs  []rule // the pods it needs match all of them
	apart  []rule
	want   map[corev1.ResourceName]int64
	starts bool // it may go to a node without the pods it needs
	served bool // a DaemonSet brings the pods it needs
}

// group is a set of pods that go to one VM. Each comes after one that it needs.
type group struct {
	members []*member
	offers  []int // the kinds of VMs with room for all of them
	want    map[corev1.ResourceName]int64
}

func affinity(pod *corev1.Pod) []corev1.PodAffinityTerm {
	if a := pod.Spec.Affinity; a != nil && a.PodAffinity != nil {
		return a.PodAffinity.RequiredDuringSchedulingIgnoredDuringExecution
	}
	return nil
}

// MustJoin reports whether a pod must run next to others.
func MustJoin(pod *corev1.Pod) bool { return len(affinity(pod)) > 0 }

// joinable returns why a pod's required affinity can't be judged.
func joinable(pod *corev1.Pod) error {
	if _, err := termRules(pod, affinity(pod), "affinity"); err != nil {
		return err
	}
	if MustJoin(pod) && MustSpread(pod) {
		return errors.New("required pod affinity together with a topology spread constraint with DoNotSchedule isn't supported")
	}
	return nil
}

// serves reports whether a pod is one that a pod with these needs can run next to.
func serves(pod *corev1.Pod, needs []rule) bool {
	return pod.Status.Phase != corev1.PodSucceeded && pod.Status.Phase != corev1.PodFailed &&
		!slices.ContainsFunc(needs, func(r rule) bool { return !r.matches(pod) })
}

// runs reports whether a pod with which these needs are met is on any node.
func runs(needs []rule, pods Pods) (bool, error) {
	namespaces := needs[0].namespaces
	if namespaces == nil {
		namespaces = []string{metav1.NamespaceAll}
	}
	for _, namespace := range namespaces {
		found, err := pods(namespace, needs[0].pods)
		if err != nil {
			return false, err
		}
		if slices.ContainsFunc(found, func(p corev1.Pod) bool { return p.Spec.NodeName != "" && serves(&p, needs) }) {
			return true, nil
		}
	}
	return false, nil
}

// Join puts the pods that must share a node into groups. Each pod must have passed Judge for the
// offers that places has for it. For the pods of a group, Join leaves those there that have room
// for the whole group. It returns why no VM helps the others.
func Join(pods []*corev1.Pod, places map[*corev1.Pod][]int, offers []Offer, list Pods) (Groups, map[*corev1.Pod]string, error) {
	if !slices.ContainsFunc(pods, MustJoin) {
		return nil, nil, nil
	}
	sizes := make([]map[corev1.ResourceName]int64, len(offers))
	for i, o := range offers {
		sizes[i] = amounts(o.Node.Status.Allocatable)
	}
	var groups []*group
	var wait []*member
	running := map[*member]bool{}
	for _, pod := range pods {
		m := &member{pod: pod, want: amounts(requests(pod))}
		m.needs, _ = termRules(pod, affinity(pod), "affinity")
		m.apart, _ = rules(pod)
		if len(m.needs) > 0 {
			if with := slices.DeleteFunc(slices.Clone(places[pod]), func(i int) bool { return !offers[i].brings(m.needs) }); len(with) > 0 {
				places[pod], m.served = with, true
			} else {
				there, err := runs(m.needs, list)
				if err != nil {
					return nil, nil, err
				}
				running[m], m.starts = there, !there && serves(pod, m.needs)
				wait = append(wait, m)
				continue
			}
		}
		groups = append(groups, newGroup(m, places[pod]))
	}
	why := map[*corev1.Pod]string{}
	// First those that find a pod they need. Only when none is left, others go first.
	for start := false; ; {
		var rest []*member
		for _, m := range wait {
			g, no := m.find(groups, places[m.pod], sizes)
			if no == "" && g == nil && start && m.starts {
				groups = append(groups, newGroup(m, places[m.pod]))
				continue
			}
			if g == nil {
				why[m.pod] = no
				rest = append(rest, m)
			}
		}
		grown := len(rest) < len(wait)
		wait = rest
		if !grown && start {
			break
		}
		start = !grown
	}
	left := map[*corev1.Pod]string{}
	for _, m := range wait {
		switch {
		case why[m.pod] != "":
			left[m.pod] = why[m.pod]
		case running[m]:
			left[m.pod] = "the pods it must run next to are on other nodes, so a new VM wouldn't help"
		default:
			left[m.pod] = "none of the pods it must run next to runs or gets a VM"
		}
	}
	out := Groups{}
	for _, g := range groups {
		if len(g.members) == 1 && len(g.members[0].needs) == 0 {
			continue
		}
		for _, m := range g.members {
			out[m.pod], places[m.pod] = m, g.offers
		}
	}
	return out, left, nil
}

func newGroup(m *member, offers []int) *group {
	m.group = &group{members: []*member{m}, offers: offers, want: maps.Clone(m.want)}
	return m.group
}

// find adds a pod to the smallest of the groups that have a pod it needs, and room. When there
// are only groups without room, it returns why it can't join them.
func (m *member) find(groups []*group, places []int, sizes []map[corev1.ResourceName]int64) (*group, string) {
	var best *group
	var offers []int
	why := ""
	for _, g := range groups {
		if best != nil && len(g.members) >= len(best.members) || !slices.ContainsFunc(g.members, func(o *member) bool { return serves(o.pod, m.needs) }) {
			continue
		}
		if slices.ContainsFunc(g.members, func(o *member) bool { return excludes(m.apart, o.pod) || excludes(o.apart, m.pod) }) {
			why = "its pod anti-affinity, or that of another pod, keeps it away from the pods it must run next to"
			continue
		}
		var room []int
		for _, i := range g.offers {
			if slices.Contains(places, i) && holds(sizes[i], sum(g.want, m.want)) {
				room = append(room, i)
			}
		}
		if len(room) == 0 {
			why = "no VM has room for it together with the pods it must run next to"
			continue
		}
		best, offers = g, room
	}
	if best == nil {
		return nil, why
	}
	best.members, best.offers, best.want = append(best.members, m), offers, sum(best.want, m.want)
	m.group = best
	return best, ""
}

func sum(a, b map[corev1.ResourceName]int64) map[corev1.ResourceName]int64 {
	out := maps.Clone(a)
	for name, n := range b {
		out[name] += n
	}
	return out
}

// brings reports whether a DaemonSet runs pods on the VMs that meet a pod's needs.
func (o Offer) brings(needs []rule) bool {
	return slices.ContainsFunc(o.Shape.DaemonSets, func(ds appsv1.DaemonSet) bool {
		pod := podOf(&ds)
		return serves(pod, needs) && admits(o.Node, pod) == nil
	})
}

// Allow reports whether a pod's affinity lets it go to a node with these pods.
func (g Groups) Allow(pod *corev1.Pod, on []corev1.Pod) bool {
	m := g[pod]
	return m == nil || len(m.needs) == 0 || m.starts || slices.ContainsFunc(on, func(o corev1.Pod) bool { return serves(&o, m.needs) })
}

// Keep returns those of the pods that a new VM still helps when only these get one. The others
// need pods that aren't among them, or one of those that have found a place on another node.
func (g Groups) Keep(pods, placed []*corev1.Pod) (kept, dropped []*corev1.Pod) {
	if len(g) == 0 {
		return pods, nil
	}
	among := make(map[*corev1.Pod]bool, len(pods))
	for _, pod := range pods {
		among[pod] = true
	}
	stays := map[*corev1.Pod]bool{}
	seen := map[*group]bool{}
	for _, pod := range pods {
		m := g[pod]
		if m == nil {
			stays[pod] = true
			continue
		}
		if seen[m.group] {
			continue
		}
		seen[m.group] = true
		// Each pod comes after one that it needs, so once through is enough.
		for _, o := range m.group.members {
			if !among[o.pod] {
				continue
			}
			needed := func(p *corev1.Pod) bool { return serves(p, o.needs) }
			stays[o.pod] = len(o.needs) == 0 || o.served || o.starts && !slices.ContainsFunc(placed, needed) ||
				slices.ContainsFunc(m.group.members, func(p *member) bool { return stays[p.pod] && needed(p.pod) })
		}
	}
	for _, pod := range pods {
		if stays[pod] {
			kept = append(kept, pod)
		} else {
			dropped = append(dropped, pod)
		}
	}
	return kept, dropped
}
