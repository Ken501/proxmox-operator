package controller

import (
	"context"
	"fmt"
	"slices"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/labels"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/Ken501/proxmox-operator/internal/fit"
)

// spreads finds out for the pods that must be spread evenly how many of the same kind each
// node has. It returns the other pods too; those whose constraints can't be judged go to left.
func (p *pass) spreads(ctx context.Context, pods []*corev1.Pod, left map[*corev1.Pod]string) (fit.Spreads, []*corev1.Pod, error) {
	if !slices.ContainsFunc(pods, fit.MustSpread) {
		return nil, pods, nil
	}
	var nodes corev1.NodeList
	if err := p.Reader.List(ctx, &nodes); err != nil {
		return nil, nil, fmt.Errorf("listing nodes: %w", err)
	}
	// A node that is still arriving has none of the pods yet. Counted as it is, it would keep
	// the others from taking more, and each pod would get a VM of its own.
	there := slices.DeleteFunc(nodes.Items, p.arriving)
	var failed error
	list := p.matching(ctx)
	matching := func(namespace string, match labels.Selector) (found []corev1.Pod, err error) {
		found, failed = list(namespace, match)
		return found, failed
	}
	out := fit.Spreads{}
	var rest []*corev1.Pod
	for _, pod := range pods {
		if fit.MustSpread(pod) {
			s, err := fit.SpreadOf(pod, there, matching)
			if failed != nil {
				return nil, nil, failed
			}
			if err != nil {
				left[pod] = err.Error()
				continue
			}
			out[pod] = s
		}
		rest = append(rest, pod)
	}
	return out, rest, nil
}

// matching returns a function that lists pods, and asks for the same ones only once.
func (p *pass) matching(ctx context.Context) fit.Pods {
	type query struct{ namespace, selector string }
	read := map[query][]corev1.Pod{}
	return func(namespace string, match labels.Selector) ([]corev1.Pod, error) {
		q := query{namespace, match.String()}
		if found, ok := read[q]; ok {
			return found, nil
		}
		var list corev1.PodList
		if err := p.Reader.List(ctx, &list, client.InNamespace(namespace), client.MatchingLabelsSelector{Selector: match}); err != nil {
			return nil, fmt.Errorf("listing the pods that match %q in namespace %q: %w", match, namespace, err)
		}
		read[q] = list.Items
		return list.Items, nil
	}
}

// arriving reports whether a node belongs to a VM that still counts as on its way.
func (p *pass) arriving(node corev1.Node) bool {
	if node.Labels[nodePoolLabel] == "" {
		return false
	}
	since := readySince(&node)
	if since.IsZero() {
		return true
	}
	if isNodeReady(&node) {
		return p.now().Sub(since) < nodeSettle
	}
	return p.now().Sub(since) < nodeLost
}
