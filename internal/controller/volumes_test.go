package controller

import (
	"context"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
)

func storageClass(t *testing.T, name, provisioner string, mode storagev1.VolumeBindingMode, zones ...string) {
	t.Helper()
	class := &storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: name}, Provisioner: provisioner, VolumeBindingMode: &mode}
	if len(zones) > 0 {
		class.AllowedTopologies = []corev1.TopologySelectorTerm{{MatchLabelExpressions: []corev1.TopologySelectorLabelRequirement{{Key: "zone", Values: zones}}}}
	}
	createForTest(t, class)
}

func claimOf(t *testing.T, name string, class *string, change func(*corev1.PersistentVolumeClaim)) {
	t.Helper()
	pvc := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Namespace: testNamespace, Name: name}, Spec: corev1.PersistentVolumeClaimSpec{
		AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce}, StorageClassName: class,
		Resources: corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("1Gi")}},
	}}
	if change != nil {
		change(pvc)
	}
	createForTest(t, pvc)
}

func createForTest(t *testing.T, o client.Object) {
	t.Helper()
	if err := k8sClient.Create(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		o.SetFinalizers(nil)
		_ = k8sClient.Update(context.Background(), o)
		_ = k8sClient.Delete(context.Background(), o)
	})
}

func using(claim string) func(*corev1.Pod) {
	return func(p *corev1.Pod) {
		requesting("100m")(p)
		p.Spec.Volumes = []corev1.Volume{{Name: "data", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: claim}}}}
	}
}

// A claim that waits for its pod's node must not keep the pod from getting one.
func TestPendingPodsWithWaitingVolumes(t *testing.T) {
	const name = "demand-volumes"
	const csi = "csi.example.com"
	wait, now := storagev1.VolumeBindingWaitForFirstConsumer, storagev1.VolumeBindingImmediate
	storageClass(t, name+"-wait", csi, wait)
	storageClass(t, name+"-now", csi, now)
	storageClass(t, name+"-manual", noProvisioner, wait)
	storageClass(t, name+"-here", csi, wait, "a", "b")
	storageClass(t, name+"-there", csi, wait, "c")

	for _, tt := range []struct {
		name  string
		class string // "" for none
		want  string // why no VM is added, "" when one is
	}{
		{"wait", name + "-wait", ""},
		{"here", name + "-here", ""},
		{"there", name + "-there", "StorageClass " + name + "-there is tied to other nodes"},
		{"now", name + "-now", "it isn't bound yet"},
		{"manual", name + "-manual", "doesn't create volumes"},
		{"none", "", "has no StorageClass"},
		{"gone", name + "-gone", "not found"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			pool := name + "-" + tt.name
			_, r := demandSetup(t, pool, func(s *v1alpha1.VMNodePoolSpec) {
				s.Kubernetes = &v1alpha1.KubernetesNode{Labels: map[string]string{"zone": "a"}}
			})
			podOn(t, nodeOf(t, pool, 0).Name, pool+"-running", requesting("2"))
			claimOf(t, pool, &tt.class, nil)
			pod := waiting(t, pool, func(p *corev1.Pod) {
				using(pool)(p)
				requesting("2")(p)
			})
			defer removeNow(t, pod)
			mustReconcile(t, r, pool)
			n, c := scaling(t, pool)
			if tt.want == "" && n != 2 || tt.want != "" && (n != 1 || !strings.Contains(c.Message, tt.want)) {
				t.Errorf("desiredReplicas = %d, condition = %+v, want %q", n, c, tt.want)
			}
		})
	}
}

func TestVolumes(t *testing.T) {
	const name = "volumes"
	storageClass(t, name, "csi.example.com", storagev1.VolumeBindingWaitForFirstConsumer)
	class := name
	pod := podOn(t, "", name, requesting("100m"))
	defer removeNow(t, pod)
	scratch := &corev1.Volume{Name: "scratch", VolumeSource: corev1.VolumeSource{Ephemeral: &corev1.EphemeralVolumeSource{}}}
	data := &corev1.Volume{Name: "data", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: name + "-data"}}}
	r := &VMNodePoolReconciler{Reader: k8sClient}
	check := func(when string, v *corev1.Volume, want string) {
		t.Helper()
		got, err := (&pass{VMNodePoolReconciler: r}).volumes(context.Background())(pod, v)
		if want == "" && (err != nil || got.Nodes != nil) || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%s: %+v, %v, want %q", when, got, err, want)
		}
	}

	check("no claim yet", scratch, "not found")
	claimOf(t, name+"-scratch", &class, func(c *corev1.PersistentVolumeClaim) {
		c.OwnerReferences = []metav1.OwnerReference{*metav1.NewControllerRef(pod, corev1.SchemeGroupVersion.WithKind("Pod"))}
	})
	check("the pod's own", scratch, "")

	claimOf(t, name+"-data", &class, func(c *corev1.PersistentVolumeClaim) { c.Finalizers = []string{"example.com/keep"} })
	check("waits for a node", data, "")
	check("not of this pod", &corev1.Volume{Name: "data", VolumeSource: corev1.VolumeSource{Ephemeral: &corev1.EphemeralVolumeSource{}}}, "not created for pod")
	if err := k8sClient.Delete(context.Background(), &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Namespace: testNamespace, Name: name + "-data"}}); err != nil {
		t.Fatal(err)
	}
	check("being deleted", data, "being deleted")
}
