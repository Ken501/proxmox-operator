package controller

import (
	"errors"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
)

// breakClones lets clones to a Proxmox node fail; without a node, all of them.
func (w *twoPools) breakClones(node string, err error) {
	w.pve.mu.Lock()
	defer w.pve.mu.Unlock()
	w.pve.badNode, w.pve.cloneErr = node, err
}

// failThrice lets time go by until creating VMs has failed three times.
func (w *twoPools) failThrice() {
	w.t.Helper()
	for range 3 {
		w.pass(2 * time.Minute)
	}
	if f := getNodePool(w.t, w.small).Status.CreateFailures; f == nil || f.Count < 3 || f.AvoidUntil == nil {
		w.t.Fatalf("createFailures = %+v, want at least 3", f)
	}
}

func (w *twoPools) failing(when string, want bool) {
	w.t.Helper()
	if _, c := scaling(w.t, w.small); (c.Reason == v1alpha1.ReasonVMsFail) != want {
		w.t.Errorf("%s: condition = %+v, want VMsFail: %t", when, c, want)
	}
}

var errFull = errors.New("no space left on device")

func TestFailingElsewhere(t *testing.T) {
	bothWays(t, "failing", func(t *testing.T, w *twoPools) {
		w.room("pve1", "20Gi")
		w.breakClones("pve1", errFull)
		pods := pending(t, w.small, 1, "1500m", time.Minute)
		w.pass(0)
		w.expect("after one failure", 0, 0, false)
		w.failing("after one failure", false)
		w.failThrice()
		w.pass(5 * time.Minute)
		w.expect("the other pool takes the pod", 0, 1, false)
		w.failing("the other pool takes the pod", true)
		if _, c := scaling(t, w.small); !strings.Contains(c.Message, errFull.Error()) {
			t.Errorf("message = %q, want the error", c.Message)
		}

		w.breakClones("", nil)
		w.pass(10 * time.Minute)
		w.expect("the storage works again while the other VM starts", 0, 1, false)
		joinNodes(t, w.large, time.Hour)
		w.bind(w.large, pods)
		w.pass(time.Minute)
		more := pending(t, w.small+"-more", 1, "1500m", time.Minute)
		w.pass(31 * time.Minute)
		w.expect("the pool is tried again", 1, 1, false)
		w.failing("the pool is tried again", false)
		w.pass(time.Minute)
		if f := getNodePool(t, w.small).Status.CreateFailures; f != nil {
			t.Errorf("createFailures = %+v after a VM is Ready, want none", f)
		}
		removeNow(t, more...)
	})
}

// A pod has a VM of its own on the way: the first pool must not add a second one.
func TestFailingNoSecondVM(t *testing.T) {
	bothWays(t, "failing-second", func(t *testing.T, w *twoPools) {
		w.room("pve1", "20Gi")
		w.breakClones("pve1", errFull)
		pods := pending(t, w.small, 1, "1500m", time.Minute)
		w.pass(0)
		w.failThrice()
		w.breakClones("", nil)
		for len(getNodePool(t, w.large).Status.VMs) == 0 {
			w.pass(30 * time.Second)
		}
		// The failures are forgotten before the other VM has had all its time.
		for vm := getNodePool(t, w.large).Status.VMs[0]; w.now.Sub(vm.CreatedAt.Time) < elsewherePatience-time.Minute; {
			w.pass(time.Minute)
			w.expect("while that VM starts", 0, 1, false)
		}
		w.pass(5 * time.Minute)
		w.expect("that VM didn't help", 1, 1, false)
		removeNow(t, pods...)
	})
}

func TestFailingEverywhere(t *testing.T) {
	bothWays(t, "failing-all", func(t *testing.T, w *twoPools) {
		w.room("pve1", "20Gi")
		w.breakClones("", errFull)
		pods := pending(t, w.small, 1, "1500m", time.Minute)
		for range 15 {
			w.pass(2 * time.Minute)
			w.expect("both fail", 0, 0, false)
		}
		w.breakClones("", nil)
		w.pass(11 * time.Minute)
		small, large := len(getNodePool(t, w.small).Status.VMs), len(getNodePool(t, w.large).Status.VMs)
		if small+large != 1 {
			t.Errorf("%d small and %d large VMs once Proxmox works again, want one VM", small, large)
		}
		removeNow(t, pods...)
	})
}

func TestFailingEdited(t *testing.T) {
	bothWays(t, "failing-edited", func(t *testing.T, w *twoPools) {
		w.room("pve1", "20Gi")
		w.breakClones("pve1", errFull)
		pods := pending(t, w.small, 1, "1500m", time.Minute)
		w.pass(0)
		w.failThrice()
		removeNow(t, pods...)
		w.pass(time.Minute)
		w.breakClones("", nil)
		np := getNodePool(t, w.small)
		np.Spec.Limits.MaxVMs = ptr(int32(3))
		if err := k8sClient.Update(t.Context(), &np); err != nil {
			t.Fatal(err)
		}
		w.pass(11 * time.Minute)
		w.failing("the pool was edited", false)
		more := pending(t, w.small+"-more", 1, "1500m", time.Minute)
		w.pass(time.Minute)
		if n := len(getNodePool(t, w.small).Status.VMs); n != 1 {
			t.Errorf("the edited pool has %d VM(s), want 1 for the next pod", n)
		}
		removeNow(t, more...)
	})
}

// VMs that are created together and fail one after the other are one failure.
func TestFailingTogether(t *testing.T) {
	p := &pass{VMNodePoolReconciler: &VMNodePoolReconciler{}, nodePool: &v1alpha1.VMNodePool{}}
	p.nodePool.Spec.Scaling = &v1alpha1.Scaling{PendingPods: true}
	now := time.Now()
	p.Now = func() time.Time { return now }
	e := v1alpha1.VMStatus{CreatedAt: &metav1.Time{Time: now}}
	for range 4 {
		now = now.Add(10 * time.Second)
		p.countFailure(e, "failed")
	}
	if f := p.nodePool.Status.CreateFailures; f.Count != 1 || f.AvoidUntil != nil {
		t.Errorf("createFailures = %+v, want one", f)
	}
}

func TestNotJoiningElsewhere(t *testing.T) {
	bothWays(t, "unjoined", func(t *testing.T, w *twoPools) {
		w.room("pve1", "20Gi")
		pods := pending(t, w.small, 1, "1500m", time.Minute)
		w.pass(0)
		w.expect("a VM for the pod", 1, 0, false)
		w.pass(55 * time.Minute)
		w.expect("slow storage", 1, 0, false)
		w.pass(6 * time.Minute)
		w.expect("the VM never joined", 1, 1, false)
		w.failing("the VM never joined", true)
		for range 5 { // the other pool's VM doesn't join either, as with a HostConfig problem in both
			w.pass(65 * time.Minute)
			w.expect("no VM after VM", 1, 1, false)
		}
		joinNodes(t, w.small, time.Hour)
		w.bind(w.small, pods)
		w.pass(time.Minute)
		w.failing("the VM joined late", false)
	})
}

// Without another pool, all stays as it was: no second VM of the same kind.
func TestNotJoiningAlone(t *testing.T) {
	const name = "unjoined-alone"
	_, r := demandSetup(t, name, nil)
	now := time.Now()
	r.Now = func() time.Time { return now }
	podOn(t, getNodePool(t, name).Status.VMs[0].Name, name+"-running", requesting("1500m"))
	pods := pending(t, name, 1, "1500m", time.Minute)
	for range 6 {
		for range 4 {
			mustReconcile(t, r, name)
		}
		if n := len(getNodePool(t, name).Status.VMs); n != 2 {
			t.Fatalf("%d VMs, want 2", n)
		}
		now = now.Add(65 * time.Minute)
	}
	if _, c := scaling(t, name); c.Reason != v1alpha1.ReasonVMsFail {
		t.Errorf("condition = %+v, want VMsFail", c)
	}
	removeNow(t, pods...)
}
