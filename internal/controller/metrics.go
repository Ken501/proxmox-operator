package controller

import (
	"context"
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
)

// Label names avoid the ones Prometheus gives a scraped pod: namespace, pod, job, node…
var (
	vmReadySeconds = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "proxmox_operator_vm_ready_seconds",
		Help:    "Time from a VM's creation until it was Ready.",
		Buckets: []float64{30, 60, 90, 120, 180, 300, 600, 900, 1800, 3600},
	}, []string{"vmnodepool"})
	vmCreateFailures = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "proxmox_operator_vm_create_failures_total",
		Help: "VMs that couldn't be cloned.",
	}, []string{"vmnodepool"})
	vmRepairs = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "proxmox_operator_vm_repairs_total",
		Help: "Unhealthy VMs that were repaired, by action: restart, replace, or failover for VMs of an offline Proxmox node.",
	}, []string{"vmnodepool", "action"})
	hostRuns = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "proxmox_operator_host_runs_total",
		Help: "Hosts configured by runs of a HostConfig, by result: ok, failed, unreachable or none.",
	}, []string{"hostconfig", "result"})
	notifications = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "proxmox_operator_notifications_total",
		Help: "Notifications by webhook and result: sent, failed or dropped.",
	}, []string{"webhook", "result"})
	proxmoxRequests = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "proxmox_operator_proxmox_request_duration_seconds",
		Help:    "Duration of Proxmox VE API requests, by method and HTTP status code; the code is \"none\" without an answer.",
		Buckets: []float64{.01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10, 30},
	}, []string{"method", "code"})
)

// ObserveProxmoxRequest records a request in the metrics.
func ObserveProxmoxRequest(method string, status int, d time.Duration) {
	code := "none"
	if status > 0 {
		code = strconv.Itoa(status)
	}
	proxmoxRequests.WithLabelValues(method, code).Observe(d.Seconds())
}

// ObserveNotifications counts notifications in the metrics.
func ObserveNotifications(webhook, result string, n int) {
	notifications.WithLabelValues(webhook, result).Add(float64(n))
}

// RegisterMetrics registers the operator's own metrics. elected is closed once this
// replica leads; the others don't report the resources, which would count them twice.
func RegisterMetrics(reg prometheus.Registerer, c client.Reader, elected <-chan struct{}, version string) error {
	info := prometheus.NewGauge(prometheus.GaugeOpts{
		Name:        "proxmox_operator_build_info",
		Help:        "Always 1; the label has the operator's version.",
		ConstLabels: prometheus.Labels{"version": version},
	})
	info.Set(1)
	for _, m := range []prometheus.Collector{vmReadySeconds, vmCreateFailures, vmRepairs, hostRuns, notifications, proxmoxRequests, info, &resourceCollector{c, elected}} {
		if err := reg.Register(m); err != nil {
			return err
		}
	}
	return nil
}

// resourceCollector reports the resources' status as it is when Prometheus scrapes, so
// that nothing is left of deleted ones.
type resourceCollector struct {
	client  client.Reader
	elected <-chan struct{}
}

var (
	readyDesc = prometheus.NewDesc("proxmox_operator_resource_ready",
		"1 when a resource's Ready condition is True, otherwise 0; the label reason says why.", []string{"kind", "name", "reason"}, nil)
	vmsDesc = prometheus.NewDesc("proxmox_operator_vms",
		"VMs of a VMNodePool, by phase.", []string{"vmnodepool", "phase"}, nil)
	desiredDesc = prometheus.NewDesc("proxmox_operator_vms_desired",
		"VMs a VMNodePool should have (spec.replicas).", []string{"vmnodepool"}, nil)
	outdatedDesc = prometheus.NewDesc("proxmox_operator_vms_outdated",
		"VMs of a VMNodePool that were built from an older configuration or template.", []string{"vmnodepool"}, nil)
	coresDesc = prometheus.NewDesc("proxmox_operator_vms_cpu_cores",
		"CPU cores of a VMNodePool's VMs in total.", []string{"vmnodepool"}, nil)
	memoryDesc = prometheus.NewDesc("proxmox_operator_vms_memory_bytes",
		"Memory of a VMNodePool's VMs in total.", []string{"vmnodepool"}, nil)
	vmCreatedDesc = prometheus.NewDesc("proxmox_operator_vm_created_timestamp_seconds",
		"When a VM was created, as a Unix time; the labels say what and where it is.", []string{"vmnodepool", "vm", "vmid", "proxmox_node", "phase"}, nil)
	hostsDesc = prometheus.NewDesc("proxmox_operator_hosts",
		"Hosts of a HostConfig, by state.", []string{"hostconfig", "state"}, nil)
)

func (c *resourceCollector) Describe(ch chan<- *prometheus.Desc) {
	for _, d := range []*prometheus.Desc{readyDesc, vmsDesc, desiredDesc, outdatedDesc, coresDesc, memoryDesc, vmCreatedDesc, hostsDesc} {
		ch <- d
	}
}

func (c *resourceCollector) Collect(ch chan<- prometheus.Metric) {
	select {
	case <-c.elected:
	default:
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	gauge := func(d *prometheus.Desc, v float64, labels ...string) {
		ch <- prometheus.MustNewConstMetric(d, prometheus.GaugeValue, v, labels...)
	}
	ready := func(kind, name string, conditions []metav1.Condition) {
		v, reason := 0.0, "Unknown"
		if cond := meta.FindStatusCondition(conditions, v1alpha1.ConditionReady); cond != nil {
			reason = cond.Reason
			if cond.Status == metav1.ConditionTrue {
				v = 1
			}
		}
		gauge(readyDesc, v, kind, name, reason)
	}
	log := ctrl.Log.WithName("metrics")

	var configs v1alpha1.CloudInitConfigList
	if err := c.client.List(ctx, &configs); err != nil {
		log.Error(err, "listing CloudInitConfigs")
	}
	for _, o := range configs.Items {
		ready("CloudInitConfig", o.Name, o.Status.Conditions)
	}

	var pools v1alpha1.VMNodePoolList
	if err := c.client.List(ctx, &pools); err != nil {
		log.Error(err, "listing VMNodePools")
	}
	for _, o := range pools.Items {
		ready("VMNodePool", o.Name, o.Status.Conditions)
		gauge(desiredDesc, float64(wanted(&o)), o.Name)
		gauge(outdatedDesc, float64(o.Status.OutdatedVMs), o.Name)
		phases := map[v1alpha1.VMPhase]int{
			v1alpha1.VMPhaseCreating: 0, v1alpha1.VMPhaseStarting: 0, v1alpha1.VMPhaseReady: 0,
			v1alpha1.VMPhaseFailed: 0, v1alpha1.VMPhaseDeleting: 0,
		}
		for _, e := range o.Status.VMs {
			phases[e.Phase]++
			if e.CreatedAt != nil {
				gauge(vmCreatedDesc, float64(e.CreatedAt.Unix()), o.Name, e.Name, strconv.Itoa(int(e.VMID)), e.Node, string(e.Phase))
			}
		}
		for phase, n := range phases {
			gauge(vmsDesc, float64(n), o.Name, string(phase))
		}
		if res := o.Status.Resources; res != nil {
			gauge(coresDesc, float64(res.Cores), o.Name)
			gauge(memoryDesc, float64(res.Memory.Value()), o.Name)
		}
	}

	var hostConfigs v1alpha1.HostConfigList
	if err := c.client.List(ctx, &hostConfigs); err != nil {
		log.Error(err, "listing HostConfigs")
	}
	for _, o := range hostConfigs.Items {
		ready("HostConfig", o.Name, o.Status.Conditions)
		states := map[v1alpha1.HostState]int{
			v1alpha1.HostPending: 0, v1alpha1.HostRunning: 0, v1alpha1.HostConfigured: 0, v1alpha1.HostFailed: 0,
		}
		for _, h := range o.Status.Hosts {
			states[h.State]++
		}
		for state, n := range states {
			gauge(hostsDesc, float64(n), o.Name, string(state))
		}
	}
}
