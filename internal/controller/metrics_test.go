package controller

import (
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	dto "github.com/prometheus/client_model/go"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
)

func TestResourceMetrics(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	created := metav1.NewTime(time.Unix(1700000000, 0))
	pool := &v1alpha1.VMNodePool{ObjectMeta: metav1.ObjectMeta{Name: "workers"}, Spec: v1alpha1.VMNodePoolSpec{Replicas: ptr(int32(2))}}
	pool.Status.Conditions = []metav1.Condition{{Type: v1alpha1.ConditionReady, Status: metav1.ConditionFalse, Reason: v1alpha1.ReasonVMFailed}}
	pool.Status.OutdatedVMs = 1
	pool.Status.VMs = []v1alpha1.VMStatus{
		{Name: "workers-a", VMID: 100, Node: "pve1", Phase: v1alpha1.VMPhaseReady, CreatedAt: &created},
		{Name: "workers-b", VMID: 101, Node: "pve2", Phase: v1alpha1.VMPhaseFailed, CreatedAt: &created},
	}
	hc := &v1alpha1.HostConfig{ObjectMeta: metav1.ObjectMeta{Name: "join"}}
	hc.Status.Conditions = []metav1.Condition{{Type: v1alpha1.ConditionReady, Status: metav1.ConditionTrue, Reason: v1alpha1.ReasonReady}}
	hc.Status.Hosts = []v1alpha1.HostStatus{{Name: "workers-a", State: v1alpha1.HostConfigured}}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(pool, hc).Build()

	elected := make(chan struct{})
	reg := prometheus.NewRegistry()
	reg.MustRegister(&resourceCollector{c, elected})
	if n, err := testutil.GatherAndCount(reg); err != nil || n != 0 {
		t.Errorf("a standby replica reports %d series, %v; want none", n, err)
	}
	close(elected)
	want := `
# HELP proxmox_operator_hosts Hosts of a HostConfig, by state.
# TYPE proxmox_operator_hosts gauge
proxmox_operator_hosts{hostconfig="join",state="Configured"} 1
proxmox_operator_hosts{hostconfig="join",state="Failed"} 0
proxmox_operator_hosts{hostconfig="join",state="Pending"} 0
proxmox_operator_hosts{hostconfig="join",state="Running"} 0
# HELP proxmox_operator_resource_ready 1 when a resource's Ready condition is True, otherwise 0; the label reason says why.
# TYPE proxmox_operator_resource_ready gauge
proxmox_operator_resource_ready{kind="HostConfig",name="join",reason="Ready"} 1
proxmox_operator_resource_ready{kind="VMNodePool",name="workers",reason="VMFailed"} 0
# HELP proxmox_operator_vm_created_timestamp_seconds When a VM was created, as a Unix time; the labels say what and where it is.
# TYPE proxmox_operator_vm_created_timestamp_seconds gauge
proxmox_operator_vm_created_timestamp_seconds{phase="Failed",proxmox_node="pve2",vm="workers-b",vmid="101",vmnodepool="workers"} 1.7e+09
proxmox_operator_vm_created_timestamp_seconds{phase="Ready",proxmox_node="pve1",vm="workers-a",vmid="100",vmnodepool="workers"} 1.7e+09
# HELP proxmox_operator_vms VMs of a VMNodePool, by phase.
# TYPE proxmox_operator_vms gauge
proxmox_operator_vms{phase="Creating",vmnodepool="workers"} 0
proxmox_operator_vms{phase="Deleting",vmnodepool="workers"} 0
proxmox_operator_vms{phase="Failed",vmnodepool="workers"} 1
proxmox_operator_vms{phase="Ready",vmnodepool="workers"} 1
proxmox_operator_vms{phase="Starting",vmnodepool="workers"} 0
# HELP proxmox_operator_vms_desired VMs a VMNodePool should have (spec.replicas).
# TYPE proxmox_operator_vms_desired gauge
proxmox_operator_vms_desired{vmnodepool="workers"} 2
# HELP proxmox_operator_vms_outdated VMs of a VMNodePool that were built from an older configuration or template.
# TYPE proxmox_operator_vms_outdated gauge
proxmox_operator_vms_outdated{vmnodepool="workers"} 1
`
	if err := testutil.GatherAndCompare(reg, strings.NewReader(want)); err != nil {
		t.Error(err)
	}
	if problems, err := testutil.GatherAndLint(reg); err != nil || len(problems) > 0 {
		t.Errorf("metric names: %v, %v", problems, err)
	}
	// Labels Prometheus sets on every series of a scraped pod would be renamed.
	families, _ := reg.Gather()
	for _, f := range families {
		for _, l := range f.GetMetric()[0].GetLabel() {
			switch l.GetName() {
			case "namespace", "pod", "job", "instance", "container", "service", "endpoint", "node":
				t.Errorf("%s has the label %s, which clashes with the scrape's", f.GetName(), l.GetName())
			}
		}
	}
}

// A VM that becomes Ready is measured once, from its creation.
func TestVMReadyMetric(t *testing.T) {
	pve := newFakeProxmox()
	pve.instantClone = true
	r := newNodePoolReconciler(pve)
	cic := readyConfig(t, pve, "metric-config", nil)
	nodePool := validVMNodePool("metric", cic.Name)
	nodePool.Spec.Replicas = ptr(int32(1))
	create(t, nodePool)
	for range 5 {
		mustReconcile(t, r, nodePool.Name)
	}
	reg := prometheus.NewRegistry()
	reg.MustRegister(vmReadySeconds)
	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range families[0].GetMetric() {
		if m.GetLabel()[0].GetValue() == nodePool.Name {
			if n := m.GetHistogram().GetSampleCount(); n != 1 {
				t.Errorf("%d measurements of one VM, want 1", n)
			}
			return
		}
	}
	t.Error("the VM wasn't measured")
}

// A restart long after a VM's creation isn't counted as the time to become ready.
func TestVMReadySecondsSkipsRestarts(t *testing.T) {
	pve := newFakeProxmox()
	pve.instantClone = true
	r := newNodePoolReconciler(pve)
	cic := readyConfig(t, pve, "ready-seconds-config", nil)
	nodePool := validVMNodePool("ready-seconds", cic.Name)
	nodePool.Spec.Replicas = ptr(int32(1))
	create(t, nodePool)
	for range 4 {
		mustReconcile(t, r, nodePool.Name)
	}
	r.Now = func() time.Time { return time.Now().Add(24 * time.Hour) }
	for _, v := range pve.vms {
		if !v.template {
			v.running = false
		}
	}
	for range 3 {
		mustReconcile(t, r, nodePool.Name)
	}
	expectReady(t, getNodePool(t, nodePool.Name), metav1.ConditionTrue, v1alpha1.ReasonReady)

	var m dto.Metric
	if err := vmReadySeconds.WithLabelValues(nodePool.Name).(prometheus.Histogram).Write(&m); err != nil {
		t.Fatal(err)
	}
	if n, sum := m.Histogram.GetSampleCount(), m.Histogram.GetSampleSum(); n != 1 || sum > 3600 {
		t.Errorf("%d observations, sum %v seconds; want only the first boot", n, sum)
	}
}
