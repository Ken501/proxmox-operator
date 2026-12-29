package controller

import (
	"maps"
	"strings"

	corev1 "k8s.io/api/core/v1"
)

// SlimPod drops what the operator doesn't read from a pod before it's kept in memory. Thousands
// of pods can wait for a node, and most of a pod is things like environment variables, which can
// hold passwords too. What decides where a pod can run stays: labels, scheduling rules, volumes,
// and the containers' resources and ports.
func SlimPod(obj any) (any, error) {
	pod, ok := obj.(*corev1.Pod)
	if !ok {
		return obj, nil // a deletion that was missed, which has only the last known state
	}
	pod.ManagedFields = nil
	maps.DeleteFunc(pod.Annotations, func(key, _ string) bool { return !strings.HasPrefix(key, "pvekit.dev/") })
	slimContainers(pod.Spec.InitContainers)
	slimContainers(pod.Spec.Containers)
	pod.Spec.EphemeralContainers = nil
	conditions := pod.Status.Conditions
	for i := range conditions {
		conditions[i].Message = ""
	}
	pod.Status = corev1.PodStatus{Phase: pod.Status.Phase, NominatedNodeName: pod.Status.NominatedNodeName, Conditions: conditions}
	return pod, nil
}

func slimContainers(containers []corev1.Container) {
	for i, c := range containers {
		containers[i] = corev1.Container{Name: c.Name, Resources: c.Resources, Ports: c.Ports, RestartPolicy: c.RestartPolicy}
	}
}
