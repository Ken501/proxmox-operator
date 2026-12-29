package controller

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/cache"
)

func TestSlimPod(t *testing.T) {
	always := corev1.ContainerRestartPolicyAlways
	needs := corev1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("2")}}
	// What decides where the pod can run.
	want := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "shop", Name: "web", UID: "1", Labels: map[string]string{"app": "web"},
			Annotations:     map[string]string{"pvekit.dev/do-not-disrupt": "true"},
			OwnerReferences: []metav1.OwnerReference{{Kind: "ReplicaSet", Name: "web"}},
		},
		Spec: corev1.PodSpec{
			NodeSelector:              map[string]string{"disk": "ssd"},
			Tolerations:               []corev1.Toleration{{Key: "team", Operator: corev1.TolerationOpExists}},
			Affinity:                  &corev1.Affinity{PodAntiAffinity: &corev1.PodAntiAffinity{}},
			TopologySpreadConstraints: []corev1.TopologySpreadConstraint{{MaxSkew: 1}},
			SchedulingGates:           []corev1.PodSchedulingGate{{Name: "wait"}},
			Overhead:                  corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("1Gi")},
			Resources:                 &needs,
			Volumes:                   []corev1.Volume{{Name: "data", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "data"}}}},
			InitContainers:            []corev1.Container{{Name: "proxy", Resources: needs, RestartPolicy: &always}},
			Containers:                []corev1.Container{{Name: "web", Resources: needs, Ports: []corev1.ContainerPort{{HostPort: 80}}}},
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodPending, NominatedNodeName: "node-1",
			Conditions: []corev1.PodCondition{{Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: corev1.PodReasonUnschedulable, LastTransitionTime: metav1.Unix(1, 0)}},
		},
	}
	full := want.DeepCopy()
	full.ManagedFields = []metav1.ManagedFieldsEntry{{Manager: "dropped"}}
	full.Annotations["example.com/config"] = "dropped"
	for _, c := range []*corev1.Container{&full.Spec.InitContainers[0], &full.Spec.Containers[0]} {
		c.Image, c.Command, c.Args = "dropped", []string{"dropped"}, []string{"dropped"}
		c.Env = []corev1.EnvVar{{Name: "PASSWORD", Value: "dropped"}}
	}
	full.Spec.EphemeralContainers = []corev1.EphemeralContainer{{TargetContainerName: "dropped"}}
	full.Status.Message = "dropped"
	full.Status.Conditions[0].Message = "dropped"

	got, err := SlimPod(full)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		a, _ := json.Marshal(got)
		b, _ := json.Marshal(want)
		t.Errorf("got  %s\nwant %s", a, b)
	}
	if b, _ := json.Marshal(got); strings.Contains(string(b), "dropped") {
		t.Errorf("it still has what should be dropped: %s", b)
	}
	if _, err := SlimPod(&corev1.Pod{}); err != nil {
		t.Errorf("an empty pod: %v", err)
	}
	gone := cache.DeletedFinalStateUnknown{Key: "shop/web"}
	if got, err := SlimPod(gone); err != nil || !reflect.DeepEqual(got, gone) {
		t.Errorf("a missed deletion became %v, %v", got, err)
	}
}
