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
			pod := r.job(hc, time.Minute).Spec.Template.Spec
			got := JobPod{ImagePullPolicy: pod.Containers[0].ImagePullPolicy, ImagePullSecrets: pod.ImagePullSecrets, Resources: pod.Containers[0].Resources}
			if !reflect.DeepEqual(got, set) {
				t.Errorf("the Job has %+v, want %+v", got, set)
			}
		})
	}
}
