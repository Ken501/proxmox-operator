package controller

import (
	"reflect"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
)

func TestJobPod(t *testing.T) {
	for _, tc := range []struct {
		name, json string
		wrong      bool
	}{
		{name: "nothing set", json: `{}`},
		{name: "the chart's defaults", json: `{"imagePullPolicy":"IfNotPresent","imagePullSecrets":[],"resources":{}}`},
		{name: "all set", json: `{"imagePullPolicy":"Always","imagePullSecrets":[{"name":"registry"}],"resources":{"requests":{"cpu":"100m","memory":"128Mi"},"limits":{"memory":"1Gi"}}}`},
		{name: "unknown policy", json: `{"imagePullPolicy":"always"}`, wrong: true},
		{name: "unknown setting", json: `{"image":"example.com/ansible"}`, wrong: true},
		{name: "not a quantity", json: `{"resources":{"limits":{"memory":"lots"}}}`, wrong: true},
		{name: "allowed images", json: `{"allowedImages":["example.com/ansible/*","example.com/other:1","*"]}`},
		{name: "an empty allowed image", json: `{"allowedImages":[""]}`, wrong: true},
		{name: "a * in the middle", json: `{"allowedImages":["example.com/*/ansible"]}`, wrong: true},
		{name: "two *", json: `{"allowedImages":["example.com/**"]}`, wrong: true},
		{name: "request above the limit", json: `{"resources":{"requests":{"memory":"2Gi"},"limits":{"memory":"1Gi"}}}`, wrong: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var set JobPod
			err := yaml.UnmarshalStrict([]byte(tc.json), &set)
			if err == nil {
				err = set.Validate()
			}
			if (err != nil) != tc.wrong {
				t.Fatalf("error = %v, want one: %v", err, tc.wrong)
			}
			if tc.wrong {
				return
			}
			r := &HostConfigReconciler{Image: "example.com/ansible:1", Namespace: "default", JobPod: set}
			hc := &v1alpha1.HostConfig{ObjectMeta: metav1.ObjectMeta{Name: "hosts"}, Status: v1alpha1.HostConfigStatus{CurrentRun: &v1alpha1.HostConfigRun{JobName: "hostconfig-hosts-1"}}}
			pod := r.job(hc, *hc.Status.CurrentRun, time.Minute).Spec.Template.Spec
			set.AllowedImages = nil // not part of the pod
			got := JobPod{ImagePullPolicy: pod.Containers[0].ImagePullPolicy, ImagePullSecrets: pod.ImagePullSecrets, Resources: pod.Containers[0].Resources}
			if !reflect.DeepEqual(got, set) {
				t.Errorf("the Job has %+v, want %+v", got, set)
			}
		})
	}
}

func TestAllowedImages(t *testing.T) {
	for _, tc := range []struct {
		allowed []string
		image   string
		want    bool
	}{
		{nil, "example.com/ansible:1", false},
		{[]string{"example.com/ansible:1"}, "example.com/ansible:1", true},
		{[]string{"example.com/ansible:1"}, "example.com/ansible:10", false},
		{[]string{"example.com/ansible:1"}, "example.com/ansible", false},
		{[]string{"example.com/other:1", "example.com/ansible/*"}, "example.com/ansible/network:1.4.0", true},
		{[]string{"example.com/ansible/*"}, "example.com/ansible-evil/x:1", false},
		{[]string{"example.com/ansible/*"}, "evil.example/example.com/ansible/x:1", false},
		{[]string{"*"}, "example.com/ansible:1", true},
	} {
		if got := (JobPod{AllowedImages: tc.allowed}).allows(tc.image); got != tc.want {
			t.Errorf("%v allows %s: %v, want %v", tc.allowed, tc.image, got, tc.want)
		}
	}
}
