package controller

import (
	"strings"
	"testing"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
)

// The tags of the pool come after the operator's and the CloudInitConfig's, each once. A change
// only reaches new VMs, and doesn't make the others outdated.
func TestPoolTags(t *testing.T) {
	pve := newFakeProxmox()
	r := newNodePoolReconciler(pve)
	cic := readyConfig(t, pve, "tags-config", func(c *v1alpha1.CloudInitConfigSpec) { c.Tags = []string{"web", "shared"} })
	np := validVMNodePool("tags", cic.Name)
	np.Spec.Replicas = ptr(int32(1))
	np.Spec.VM.Tags = []string{"team-a", "shared", "pvekit", "team-a"}
	create(t, np)
	for range 6 {
		mustReconcile(t, r, np.Name)
		pve.completeClones()
	}
	first := getNodePool(t, np.Name).Status.VMs[0]
	if got := pve.vms[int(first.VMID)].cfg["tags"]; got != "pvekit;tags;web;shared;team-a" {
		t.Errorf("tags = %s", got)
	}

	got := getNodePool(t, np.Name)
	got.Spec.Replicas, got.Spec.VM.Tags = ptr(int32(2)), []string{"team-b"}
	update(t, &got)
	for range 6 {
		mustReconcile(t, r, np.Name)
		pve.completeClones()
	}
	got = getNodePool(t, np.Name)
	if len(got.Status.VMs) != 2 {
		t.Fatalf("VMs = %+v", got.Status.VMs)
	}
	for _, e := range got.Status.VMs {
		want := "pvekit;tags;web;shared;team-b"
		if e.Name == first.Name {
			want = "pvekit;tags;web;shared;team-a"
		}
		if tags := pve.vms[int(e.VMID)].cfg["tags"]; tags != want || len(e.Outdated) != 0 {
			t.Errorf("%s: tags = %s, want %s; outdated: %v", e.Name, tags, want, e.Outdated)
		}
	}

	got.Spec.VM.Tags = []string{"Team A"}
	if err := k8sClient.Update(t.Context(), &got); err == nil || !strings.Contains(err.Error(), "spec.vm.tags") {
		t.Errorf("an invalid tag: %v", err)
	}
}
