package controller

import (
	"context"
	"errors"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
)

// loseWholeStatus empties a node pool's status, as restoring it from a backup does.
func loseWholeStatus(t *testing.T, name string) {
	t.Helper()
	np := getNodePool(t, name)
	np.Status = v1alpha1.VMNodePoolStatus{}
	if err := k8sClient.Status().Update(context.Background(), &np); err != nil {
		t.Fatal(err)
	}
}

// lockedNodes is a client that can't change nodes.
type lockedNodes struct {
	client.Client
	tried int
}

func (c *lockedNodes) Patch(ctx context.Context, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
	if _, is := obj.(*corev1.Node); is {
		c.tried++
		return errors.New("no answer")
	}
	return c.Client.Patch(ctx, obj, patch, opts...)
}

// The status is lost while a VM is drained to be deleted, and then the VM is wanted again.
func TestLostStatusWhileDraining(t *testing.T) {
	for name, byHand := range map[string]bool{"lost-drain": false, "lost-drain-hand": true} {
		t.Run(name, func(t *testing.T) {
			s := newISOPool(t, name)
			s.r.DrainTimeout = time.Hour
			joinNodes(t, name, time.Hour)
			node := nodeOf(t, name, 0)
			if byHand {
				node.Spec.Unschedulable = true
				update(t, node)
			}
			pod := podOn(t, node.Name, name+"-pod", requesting("1"))
			defer removeNow(t, pod)
			s.scale(0)
			s.pass(2)
			if n := getNode(t, node.Name); !n.Spec.Unschedulable || (n.Annotations[deletingAnnotation] == "") != byHand {
				t.Fatalf("cordoned: %v, annotations: %v", n.Spec.Unschedulable, n.Annotations)
			}

			loseWholeStatus(t, name)
			s.scale(1)
			// Once, the node can't be changed.
			ok := s.r.Client
			nodes := &lockedNodes{Client: ok}
			s.r.Client = nodes
			s.pass(1)
			s.r.Client = ok
			if (nodes.tried > 0) == byHand {
				t.Errorf("tried %d times to uncordon the node", nodes.tried)
			}
			s.pass(1)
			n := getNode(t, node.Name)
			if n.Spec.Unschedulable != byHand || n.Annotations[deletingAnnotation] != "" {
				t.Errorf("cordoned: %v, annotations: %v", n.Spec.Unschedulable, n.Annotations)
			}
		})
	}
}

// The other reasons for a cordon are lost with the status as well. A cordon that was there before stays.
func TestLostStatusOtherCordons(t *testing.T) {
	const name = "lost-other"
	for _, tt := range []struct {
		marks map[string]string
		stays bool
	}{
		{map[string]string{removingAnnotation: "2026-01-01T00:00:00Z"}, false},
		{map[string]string{replacingAnnotation: "2026-01-01T00:00:00Z"}, false},
		{map[string]string{replacingAnnotation: "2026-01-01T00:00:00Z", cordonedAnnotation: "true"}, true},
		{map[string]string{drainedForAnnotation: "another"}, true},
	} {
		s := name + map[bool]string{true: "-stays", false: "-goes"}[tt.stays] + map[bool]string{true: "-r", false: "-o"}[tt.marks[replacingAnnotation] != ""]
		t.Run(s, func(t *testing.T) {
			_, _, pass := emptySetup(t, s, 1, 1, nil)
			node := nodeOf(t, s, 0)
			node.Spec.Unschedulable = true
			for k, v := range tt.marks {
				if node.Annotations == nil {
					node.Annotations = map[string]string{}
				}
				node.Annotations[k] = v
			}
			update(t, node)
			loseWholeStatus(t, s)
			pass(time.Second)
			pass(time.Minute)
			if n := getNode(t, node.Name); n.Spec.Unschedulable != tt.stays {
				t.Errorf("cordoned: %v, want %v; annotations: %v", n.Spec.Unschedulable, tt.stays, n.Annotations)
			}
		})
	}
}

// The status is lost right after a VM was destroyed, and another VM gets its VMID. What was
// remembered of the first isn't used for the second.
func TestLostStatusReusedVMID(t *testing.T) {
	s := newISOPool(t, "lost-vmid")
	old := getNodePool(t, s.name).Status.VMs[0]
	s.scale(0)
	for range 10 {
		s.pass(1)
		if s.pve.vms[int(old.VMID)] == nil {
			break
		}
	}
	loseWholeStatus(t, s.name)
	s.scale(1)
	s.pass(6)
	vms := getNodePool(t, s.name).Status.VMs
	if len(vms) != 1 || vms[0].VMID != old.VMID || vms[0].Phase != v1alpha1.VMPhaseReady {
		t.Fatalf("VMs = %+v, want one with VMID %d", vms, old.VMID)
	}
	delete(s.pve.vms, int(old.VMID)) // by hand
	s.scale(0)
	s.pass(6)
	for iso := range s.pve.isos {
		if iso != vms[0].Node+"/local:iso/"+isoFile(old.Name) {
			t.Errorf("%s is left", iso)
		}
	}
}
