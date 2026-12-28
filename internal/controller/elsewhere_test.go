package controller

import (
	"context"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

// twoPools is a node pool with small VMs on pve1, which has no room, and one with larger VMs on
// pve2. Pods go to the small VMs first.
type twoPools struct {
	t            *testing.T
	pve          *fakeProxmox
	r            *VMNodePoolReconciler
	small, large string
	now          time.Time
	takeover     bool // each pass is by a replica that has just taken over
}

func newTwoPools(t *testing.T, name string, takeover bool) *twoPools {
	t.Helper()
	forgetVMs(t)
	w := &twoPools{t: t, pve: newFakeProxmox(), small: name + "-small", large: name + "-large", now: time.Now(), takeover: takeover}
	w.pve.instantClone = true
	w.room("pve1", "0")
	w.restart()
	for pool, node := range map[string]string{w.small: "pve1", w.large: "pve2"} {
		scalingPool(t, w.pve, pool, func(s *v1alpha1.VMNodePoolSpec) {
			s.Replicas, s.Placement = ptr(int32(0)), v1alpha1.Placement{Nodes: []string{node}, MinFreeMemory: ptr(resource.MustParse("0"))}
			if node == "pve2" {
				s.VM.Cores = 4
			}
		})
	}
	w.pass(0)
	return w
}

func (w *twoPools) restart() {
	w.r = newNodePoolReconciler(w.pve)
	w.r.ScaleForPods, w.r.ResyncPeriod, w.r.Now = true, 5*time.Minute, func() time.Time { return w.now }
}

// room sets how much memory a Proxmox node has left.
func (w *twoPools) room(node, free string) {
	w.pve.mu.Lock()
	defer w.pve.mu.Unlock()
	for i := range w.pve.nodes {
		if n := &w.pve.nodes[i]; n.Node == node {
			q := resource.MustParse(free)
			n.Mem = n.MaxMem - proxmox.Int(q.Value())
		}
	}
}

// pass lets time go by, and checks both node pools a few times.
func (w *twoPools) pass(d time.Duration) {
	w.t.Helper()
	w.now = w.now.Add(d)
	for range 4 {
		for _, name := range []string{w.small, w.large} {
			if w.takeover {
				w.restart()
			}
			mustReconcile(w.t, w.r, name)
		}
	}
}

func (w *twoPools) expect(when string, small, large int, outOfRoom bool) {
	w.t.Helper()
	for name, want := range map[string]int{w.small: small, w.large: large} {
		np := getNodePool(w.t, name)
		if n := len(np.Status.VMs); n != want || int(np.Status.DesiredReplicas) < want {
			w.t.Errorf("%s: %s has %d VM(s) and wants %d, want %d; conditions = %+v", when, name, n, np.Status.DesiredReplicas, want, np.Status.Conditions)
		}
	}
	if c := w.condition(w.small); (c != nil) != outOfRoom {
		w.t.Errorf("%s: OutOfRoom = %+v, want it: %t", when, c, outOfRoom)
	}
}

func (w *twoPools) condition(name string) *metav1.Condition {
	return meta.FindStatusCondition(getNodePool(w.t, name).Status.Conditions, v1alpha1.ConditionOutOfRoom)
}

// bind lets the pods run on the first node of a pool, as the scheduler does.
func (w *twoPools) bind(name string, pods []*corev1.Pod) {
	w.t.Helper()
	removeNow(w.t, pods...)
	podOn(w.t, nodeOf(w.t, name, 0).Name, name+"-running", requesting("1500m"))
}

func bothWays(t *testing.T, name string, test func(t *testing.T, w *twoPools)) {
	t.Run("one operator", func(t *testing.T) { test(t, newTwoPools(t, name, false)) })
	t.Run("takeovers", func(t *testing.T) { test(t, newTwoPools(t, name+"-new", true)) })
}

func TestElsewhere(t *testing.T) {
	bothWays(t, "elsewhere", func(t *testing.T, w *twoPools) {
		pods := pending(t, w.small, 1, "1500m", time.Minute)
		w.pass(0)
		w.expect("at first, the pod waits for room", 0, 0, true)
		n, c := scaling(t, w.small)
		if n != 1 || c.Reason != v1alpha1.ReasonLimitReached || !strings.Contains(c.Message, "0 of memory left") {
			t.Errorf("desiredReplicas = %d, condition = %+v; want 1, and why there is no VM", n, c)
		}
		w.pass(50 * time.Second)
		w.expect("still early", 0, 0, true)
		w.pass(15 * time.Second)
		w.expect("the other pool takes the pod", 0, 1, true)
		if n, c := scaling(t, w.small); n != 0 || c.Status != metav1.ConditionTrue {
			t.Errorf("the first pool still wants %d VM(s); condition = %+v", n, c)
		}

		w.room("pve1", "20Gi")
		w.pass(30 * time.Second)
		w.expect("room again while the other VM starts", 0, 1, true)
		if c := w.condition(w.small); c.Reason != v1alpha1.ReasonPodsElsewhere || !strings.Contains(c.Message, w.large) {
			t.Errorf("OutOfRoom = %+v, want the pool that has the pod", c)
		}
		joinNodes(t, w.large, time.Hour)
		w.bind(w.large, pods)
		w.pass(time.Minute)
		w.expect("the pod runs", 0, 1, false)
		more := pending(t, w.small+"-more", 1, "1500m", time.Minute)
		w.pass(30 * time.Second)
		w.expect("the next pod gets the small VM", 1, 1, false)
		removeNow(t, more...)
	})
}

// While a pool is out of room, new pods don't wait for it again, also after a time without any.
func TestElsewhereNextPod(t *testing.T) {
	bothWays(t, "elsewhere-next", func(t *testing.T, w *twoPools) {
		pods := pending(t, w.small, 1, "1500m", time.Minute)
		w.pass(0)
		removeNow(t, pods...)
		w.pass(time.Hour)
		w.expect("nothing waits", 0, 0, true)
		pods = pending(t, w.small+"-b", 1, "1500m", time.Minute)
		w.pass(0)
		w.expect("the next pod", 0, 1, true)
		removeNow(t, pods...)
	})
}

func TestElsewhereNoRoomAnywhere(t *testing.T) {
	bothWays(t, "elsewhere-none", func(t *testing.T, w *twoPools) {
		w.room("pve2", "0")
		pods := pending(t, w.small, 1, "1500m", time.Minute)
		for range 6 {
			w.pass(time.Minute)
			w.expect("no room", 0, 0, true)
		}
		// Both get room at the same time.
		w.room("pve1", "20Gi")
		w.room("pve2", "20Gi")
		w.pass(time.Minute)
		w.pass(time.Minute)
		total := len(getNodePool(t, w.small).Status.VMs) + len(getNodePool(t, w.large).Status.VMs)
		if total != 1 {
			t.Errorf("%d VMs for one pod", total)
		}
		removeNow(t, pods...)
	})
}

// A pod that only the first pool can take stays with it, and the others go.
func TestElsewhereOnlyFirstFits(t *testing.T) {
	bothWays(t, "elsewhere-only", func(t *testing.T, w *twoPools) {
		only := podOn(t, "", w.small+"-only", func(p *corev1.Pod) {
			requesting("1500m")(p)
			p.Spec.NodeSelector = map[string]string{nodePoolLabel: w.small}
		})
		only.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: corev1.PodReasonUnschedulable, LastTransitionTime: metav1.NewTime(time.Now().Add(-time.Minute))}}
		if err := k8sClient.Status().Update(context.Background(), only); err != nil {
			t.Fatal(err)
		}
		pods := pending(t, w.small, 1, "1500m", time.Minute)
		w.pass(0)
		w.pass(2 * time.Minute)
		w.expect("no room", 0, 1, true)
		if n, _ := scaling(t, w.small); n != 1 {
			t.Errorf("the first pool wants %d VM(s), want 1", n)
		}
		w.room("pve1", "20Gi")
		w.pass(time.Minute)
		if n := len(getNodePool(t, w.small).Status.VMs); n != 1 {
			t.Errorf("%d VMs for the pod that only fits the first pool, want 1", n)
		}
		removeNow(t, append(pods, only)...)
	})
}

// With room for two of three VMs, only the third pod goes elsewhere.
func TestElsewhereSome(t *testing.T) {
	bothWays(t, "elsewhere-some", func(t *testing.T, w *twoPools) {
		size := getNodePool(t, w.small).Spec.VM.Memory
		two := resource.NewQuantity(2*size.Value()+size.Value()/2, resource.BinarySI)
		w.room("pve1", two.String())
		pods := pending(t, w.small, 3, "1500m", time.Minute)
		w.pass(0)
		w.expect("two have room", 2, 0, true)
		w.pass(2 * time.Minute)
		w.expect("the third pod goes elsewhere", 2, 1, true)
		w.pass(2 * time.Minute)
		w.expect("and nothing more happens", 2, 1, true)
		removeNow(t, pods...)
	})
}

// The first pool takes the pod back when the other one can't help after all.
func TestElsewhereDoesNotHelp(t *testing.T) {
	bothWays(t, "elsewhere-back", func(t *testing.T, w *twoPools) {
		pods := pending(t, w.small, 1, "1500m", time.Minute)
		w.pass(0)
		w.pass(2 * time.Minute)
		w.expect("the other pool takes the pod", 0, 1, true)
		w.room("pve1", "20Gi")
		w.pass(20 * time.Minute)
		w.expect("its VM may still join", 0, 1, true)
		w.pass(11 * time.Minute) // it never joins
		w.pass(time.Minute)
		if n := len(getNodePool(t, w.small).Status.VMs); n != 1 {
			t.Errorf("%d VMs in the first pool, want 1; OutOfRoom = %+v", n, w.condition(w.small))
		}
		removeNow(t, pods...)
	})
}

// A new spec gets a new chance.
func TestElsewhereNewSpec(t *testing.T) {
	bothWays(t, "elsewhere-spec", func(t *testing.T, w *twoPools) {
		pods := pending(t, w.small, 1, "1500m", time.Minute)
		w.pass(0)
		np := getNodePool(t, w.small)
		np.Spec.Placement.Nodes = []string{"pve1", "pve3"}
		if err := k8sClient.Update(context.Background(), &np); err != nil {
			t.Fatal(err)
		}
		w.pass(2 * time.Minute)
		w.expect("pve3 has room", 1, 0, false)
		removeNow(t, pods...)
	})
}

// Changing the first pool while the VM of the other one starts doesn't bring a second VM either.
func TestElsewhereEdited(t *testing.T) {
	bothWays(t, "elsewhere-edit", func(t *testing.T, w *twoPools) {
		pods := pending(t, w.small, 1, "1500m", time.Minute)
		w.pass(0)
		w.pass(2 * time.Minute)
		w.expect("the other pool takes the pod", 0, 1, true)
		np := getNodePool(t, w.small)
		np.Spec.Placement.Nodes = []string{"pve1", "pve3"}
		if err := k8sClient.Update(context.Background(), &np); err != nil {
			t.Fatal(err)
		}
		w.pass(time.Minute)
		w.expect("pve3 has room", 0, 1, true)
		removeNow(t, pods...)
		w.pass(time.Minute)
		if c := w.condition(w.small); c != nil {
			t.Errorf("no pod waits, and OutOfRoom = %+v", c)
		}
	})
}
