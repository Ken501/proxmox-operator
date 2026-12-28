package controller

import (
	"context"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/version"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
)

func TestNodeVersions(t *testing.T) {
	server := version.MustParseGeneric("v1.36.2+build")
	for _, tc := range []struct {
		name                   string
		want                   *v1alpha1.NodeVersions
		kubernetes, containerd string
		wrong                  string
	}{
		{name: "nothing chosen"},
		{name: "empty", want: &v1alpha1.NodeVersions{}},
		{name: "both", want: &v1alpha1.NodeVersions{Kubernetes: "1.36.4", Containerd: "2.2.1"}, kubernetes: "1.36.4", containerd: "2.2.1"},
		{name: "older patch than the cluster", want: &v1alpha1.NodeVersions{Kubernetes: "1.36.0"}, kubernetes: "1.36.0"},
		{name: "only containerd", want: &v1alpha1.NodeVersions{Containerd: "2.2.1"}, containerd: "2.2.1"},
		{name: "the cluster's", want: &v1alpha1.NodeVersions{Kubernetes: v1alpha1.SameAsCluster}, kubernetes: "1.36.2"},
		{name: "newer minor", want: &v1alpha1.NodeVersions{Kubernetes: "1.37.0"}, wrong: "only a version 1.36.x can join"},
		{name: "older minor", want: &v1alpha1.NodeVersions{Kubernetes: "1.35.9"}, wrong: "only a version 1.36.x can join"},
		{name: "other major", want: &v1alpha1.NodeVersions{Kubernetes: "2.36.1"}, wrong: "only a version 1.36.x can join"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			kubernetes, containerd, err := nodeVersions(tc.want, server)
			if tc.wrong != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wrong) {
					t.Fatalf("error = %v, want %q", err, tc.wrong)
				}
				return
			}
			if err != nil || kubernetes != tc.kubernetes || containerd != tc.containerd {
				t.Errorf("versions = %q, %q, %v; want %q, %q", kubernetes, containerd, err, tc.kubernetes, tc.containerd)
			}
		})
	}
}

// What gets into the package manager's arguments is checked by the API server.
func TestNodeVersionsValidation(t *testing.T) {
	no, yes := false, true
	for _, tc := range []struct {
		name string
		join v1alpha1.KubeadmJoin
		ok   bool
	}{
		{"exact", v1alpha1.KubeadmJoin{Versions: &v1alpha1.NodeVersions{Kubernetes: "1.36.4", Containerd: "2.2.1"}, InstallPackages: &yes}, true},
		{"cluster", v1alpha1.KubeadmJoin{Versions: &v1alpha1.NodeVersions{Kubernetes: "Cluster"}}, true},
		{"minor only", v1alpha1.KubeadmJoin{Versions: &v1alpha1.NodeVersions{Kubernetes: "1.36"}}, false},
		{"with a v", v1alpha1.KubeadmJoin{Versions: &v1alpha1.NodeVersions{Kubernetes: "v1.36.4"}}, false},
		{"template", v1alpha1.KubeadmJoin{Versions: &v1alpha1.NodeVersions{Containerd: "{{ x }}"}}, false},
		{"option", v1alpha1.KubeadmJoin{Versions: &v1alpha1.NodeVersions{Containerd: "2.2.1 --force"}}, false},
		{"second line", v1alpha1.KubeadmJoin{Versions: &v1alpha1.NodeVersions{Containerd: "2.2.1\nx"}}, false},
		{"without packages", v1alpha1.KubeadmJoin{Versions: &v1alpha1.NodeVersions{Kubernetes: "1.36.4"}, InstallPackages: &no}, false},
	} {
		hc := &v1alpha1.HostConfig{ObjectMeta: metav1.ObjectMeta{Name: "versions"}, Spec: v1alpha1.HostConfigSpec{
			VMNodePoolRef: &v1alpha1.VMNodePoolReference{Name: "versions"},
			SSH:           v1alpha1.SSHSpec{User: "me", PrivateKeySecretRef: v1alpha1.SSHKeyReference{Name: "none"}},
			KubeadmJoin:   &tc.join,
		}}
		if err := k8sClient.Create(context.Background(), hc, client.DryRunAll); (err == nil) != tc.ok {
			t.Errorf("%s: error = %v, want accepted: %v", tc.name, err, tc.ok)
		}
	}
}
