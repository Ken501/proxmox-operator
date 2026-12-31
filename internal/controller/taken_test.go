package controller

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
)

// serviceWith creates a LoadBalancer Service that has an address.
func serviceWith(t *testing.T, name, ip string, external ...string) {
	t.Helper()
	s := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"}, Spec: corev1.ServiceSpec{
		Type: corev1.ServiceTypeLoadBalancer, Ports: []corev1.ServicePort{{Port: 80}}, ExternalIPs: external,
	}}
	create(t, s)
	if ip != "" {
		s.Status.LoadBalancer.Ingress = []corev1.LoadBalancerIngress{{IP: ip}}
		if err := k8sClient.Status().Update(context.Background(), s); err != nil {
			t.Fatal(err)
		}
	}
}

// nodeWith creates a node that has an address.
func nodeWith(t *testing.T, name, ip string, ready corev1.ConditionStatus) {
	t.Helper()
	n := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name}}
	create(t, n)
	n.Status.Addresses = []corev1.NodeAddress{{Type: corev1.NodeHostName, Address: name}, {Type: corev1.NodeInternalIP, Address: ip}}
	n.Status.Conditions = []corev1.NodeCondition{{Type: corev1.NodeReady, Status: ready}}
	if err := k8sClient.Status().Update(context.Background(), n); err != nil {
		t.Fatal(err)
	}
}

func takenPool(t *testing.T, name string, ips ...string) (*fakeProxmox, *VMNodePoolReconciler) {
	t.Helper()
	pve := newFakeProxmox()
	pve.instantClone, pve.guestIPs = true, ips
	r := newNodePoolReconciler(pve)
	r.CheckAddresses = true
	cic := readyConfig(t, pve, name+"-config", nil)
	np := validVMNodePool(name, cic.Name)
	np.Spec.Replicas = ptr(int32(1))
	create(t, np)
	return pve, r
}

// A VM whose address a Service has is powered off without giving it back, and replaced later.
func TestTakenAddress(t *testing.T) {
	const name = "taken"
	serviceWith(t, name, "198.51.100.10")
	pve, r := takenPool(t, name, "2001:db8:1::5", "198.51.100.10")
	now := time.Now()
	r.Now = func() time.Time { return now }
	for range 5 {
		mustReconcile(t, r, name)
	}
	e := getNodePool(t, name).Status.VMs[0]
	if e.Phase != v1alpha1.VMPhaseFailed || e.TakenAddress != "198.51.100.10" || len(e.Addresses) != 0 || !strings.Contains(e.Message, "198.51.100.10, which the Service default/taken has") {
		t.Fatalf("VM = %+v", e)
	}
	if pve.vms[int(e.VMID)].running {
		t.Error("the VM still runs")
	}
	// Another replica takes over, and somebody starts the VM by hand.
	r = newNodePoolReconciler(pve)
	r.CheckAddresses, r.Now = true, func() time.Time { return now }
	pve.vms[int(e.VMID)].running = true
	now = now.Add(5 * time.Minute)
	for range 3 {
		mustReconcile(t, r, name)
	}
	np := getNodePool(t, name)
	if len(np.Status.VMs) != 1 || np.Status.VMs[0].Name != e.Name || pve.vms[int(e.VMID)].running {
		t.Fatalf("VMs = %+v, want the same one, powered off again", np.Status.VMs)
	}
	pve.guestIPs = []string{"198.51.100.11"}
	now = now.Add(5 * time.Minute)
	for range 8 {
		mustReconcile(t, r, name)
	}
	np = getNodePool(t, name)
	if len(np.Status.VMs) != 1 || np.Status.VMs[0].Name == e.Name || np.Status.VMs[0].Phase != v1alpha1.VMPhaseReady {
		t.Errorf("VMs = %+v, want another one that is Ready", np.Status.VMs)
	}
	for _, c := range pve.calls {
		if strings.HasPrefix(c, "ShutdownVM") {
			t.Errorf("%s: a guest that shuts down gives its address back", c)
		}
	}
}

// What counts as taken, and what doesn't.
func TestTakenBy(t *testing.T) {
	serviceWith(t, "taken-by", "198.51.100.20")
	serviceWith(t, "taken-by-external", "", "198.51.100.21")
	serviceWith(t, "taken-by-six", "2001:db8:2::a")
	nodeWith(t, "taken-by-ready", "198.51.100.22", corev1.ConditionTrue)
	nodeWith(t, "taken-by-gone", "198.51.100.23", corev1.ConditionUnknown)
	serviceWith(t, "taken-by-own", "198.51.100.24")
	nodeWith(t, "taken-by-own", "198.51.100.24", corev1.ConditionTrue)
	p := &pass{VMNodePoolReconciler: &VMNodePoolReconciler{Reader: k8sClient}}
	for name, tt := range map[string]struct {
		vm    string
		addrs []string
		want  string
	}{
		"a Service's":                  {"vm", []string{"198.51.100.20"}, "198.51.100.20 the Service default/taken-by"},
		"not the first one":            {"vm", []string{"198.51.100.99", "198.51.100.22"}, "198.51.100.22 the node taken-by-ready"},
		"IPv6, written differently":    {"vm", []string{"2001:db8:2:0::a"}, "2001:db8:2:0::a the Service default/taken-by-six"},
		"free":                         {"vm", []string{"198.51.100.99"}, " "},
		"none":                         {"vm", nil, " "},
		"externalIPs of a Service":     {"vm", []string{"198.51.100.21"}, " "},
		"a node that is gone":          {"vm", []string{"198.51.100.23"}, " "},
		"a VM whose own node is there": {"taken-by-own", []string{"198.51.100.24"}, " "},
	} {
		address, by, err := p.takenBy(context.Background(), tt.vm, tt.addrs)
		if got := address + " " + by; err != nil || got != tt.want {
			t.Errorf("%s: %q, %v; want %q", name, got, err, tt.want)
		}
	}
}

type silentReader struct{ client.Reader }

func (r silentReader) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	if _, ok := list.(*v1alpha1.VMNodePoolList); ok { // needed to create a VM at all
		return r.Reader.List(ctx, list, opts...)
	}
	return errors.New("no answer")
}

// Without an answer from the API server, the VM waits and isn't powered off. Without the
// setting, nothing is listed at all.
func TestTakenUnknown(t *testing.T) {
	const name = "taken-unknown"
	serviceWith(t, name, "198.51.100.30")
	pve, r := takenPool(t, name, "198.51.100.30")
	r.Reader = silentReader{k8sClient}
	for range 5 {
		mustReconcile(t, r, name)
	}
	e := getNodePool(t, name).Status.VMs[0]
	if e.Phase != v1alpha1.VMPhaseStarting || !strings.Contains(e.Message, "no answer") || len(e.Addresses) != 0 || !pve.vms[int(e.VMID)].running {
		t.Fatalf("VM = %+v, want it to run and wait", e)
	}
	r.CheckAddresses = false
	mustReconcile(t, r, name)
	if e = getNodePool(t, name).Status.VMs[0]; e.Phase != v1alpha1.VMPhaseReady {
		t.Errorf("VM = %+v without the setting", e)
	}
	// Once it's up, it's never powered off, also when a Service gets its address.
	r.CheckAddresses, r.Reader = true, k8sClient
	pve.vms[int(e.VMID)].running = false
	for range 4 {
		mustReconcile(t, r, name)
	}
	if e = getNodePool(t, name).Status.VMs[0]; e.Phase != v1alpha1.VMPhaseReady || e.TakenAddress != "" {
		t.Errorf("VM = %+v after a restart", e)
	}
}
