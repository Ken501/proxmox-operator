package ui

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/Ken501/proxmox-operator/api/v1alpha1"
)

type fakeKube struct {
	pools   []v1alpha1.VMNodePool
	configs []v1alpha1.HostConfig
	nodes   []corev1.Node
	events  []corev1.Event
	err     error
	calls   int
}

func (f *fakeKube) List(_ context.Context, list client.ObjectList, opts ...client.ListOption) error {
	f.calls++
	switch l := list.(type) {
	case *v1alpha1.VMNodePoolList:
		// The API server gives everyone a copy.
		for i := range f.pools {
			l.Items = append(l.Items, *f.pools[i].DeepCopy())
		}
	case *v1alpha1.HostConfigList:
		for i := range f.configs {
			l.Items = append(l.Items, *f.configs[i].DeepCopy())
		}
	case *corev1.NodeList:
		l.Items = f.nodes
	case *corev1.EventList:
		o := (&client.ListOptions{}).ApplyOptions(opts)
		if o.Namespace != "default" || o.FieldSelector.String() != "involvedObject.apiVersion=pvekit.dev/v1alpha1" {
			return errors.New("this would read other events too")
		}
		l.Items = f.events
	}
	return f.err
}

var noon = time.Date(2030, 1, 2, 12, 0, 0, 0, time.UTC)

func ready(status metav1.ConditionStatus, reason, message string) []metav1.Condition {
	return []metav1.Condition{{Type: "Ready", Status: status, Reason: reason, Message: message, LastTransitionTime: metav1.NewTime(noon)}}
}

func kubeNode(name string, status corev1.ConditionStatus) corev1.Node {
	return corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name}, Status: corev1.NodeStatus{
		Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: status, Message: "about " + name}}, NodeInfo: corev1.NodeSystemInfo{KubeletVersion: "v1.36.8"}}}
}

func operatorExample() *fakeKube {
	at := ptr.To(metav1.NewTime(noon))
	event := func(kind, name, message string, minutes int) corev1.Event {
		return corev1.Event{InvolvedObject: corev1.ObjectReference{Kind: kind, Name: name}, Reason: "Did", Message: message, EventTime: metav1.NewMicroTime(noon.Add(time.Duration(minutes) * time.Minute))}
	}
	f := &fakeKube{
		pools: []v1alpha1.VMNodePool{{
			ObjectMeta: metav1.ObjectMeta{Name: "workers"},
			Spec:       v1alpha1.VMNodePoolSpec{Replicas: ptr.To(int32(1)), Scaling: &v1alpha1.Scaling{}},
			Status: v1alpha1.VMNodePoolStatus{ReadyReplicas: 6, DesiredReplicas: 9, Conditions: ready("False", "Provisioning", "6/9 VMs ready"), VMs: []v1alpha1.VMStatus{
				{Name: "good", VMID: 1, Phase: "Ready", HostKeys: []string{"a-host-key"}},
				{Name: "new", Phase: "Creating"},
				{Name: "bad", Phase: "Failed", Message: "no template"},
				{Name: "notready", Phase: "Ready"},
				{Name: "lost", Phase: "Ready", LostSince: at},
				{Name: "ill", Phase: "Ready", UnhealthySince: at},
				{Name: "misconfigured", Phase: "Ready"},
				{Name: "gone", Phase: "Ready"},
			}},
		}, {ObjectMeta: metav1.ObjectMeta{Name: "apps"}, Spec: v1alpha1.VMNodePoolSpec{Replicas: ptr.To(int32(2))}}},
		configs: []v1alpha1.HostConfig{{
			ObjectMeta: metav1.ObjectMeta{Name: "join"},
			Status: v1alpha1.HostConfigStatus{Conditions: ready("False", "HostFailed", "1 host failed"), CurrentRun: &v1alpha1.HostConfigRun{JobName: "join-3"}, MoreRuns: []v1alpha1.HostConfigRun{{JobName: "join-4"}}, Hosts: []v1alpha1.HostStatus{
				{Name: "good", State: "Configured", LastRunTime: at}, {Name: "misconfigured", State: "Failed", Message: "task x failed"}, {Name: "new", State: "Pending"}}},
		}},
		// A node has its VM's name. "gone" has none.
		nodes: []corev1.Node{kubeNode("good", "True"), kubeNode("notready", "False"), kubeNode("lost", "False"), kubeNode("ill", "True"), kubeNode("misconfigured", "True"), kubeNode("control-plane", "True")},
	}
	for i := range newestEvents + 5 {
		f.events = append(f.events, event("VMNodePool", "workers", "old", -i-1))
	}
	f.events = append(f.events, event("VMNodePool", "workers", "newest", 1), event("HostConfig", "workers", "of a HostConfig", 2), event("VMNodePool", "apps", "of another pool", 3))
	return f
}

func TestOperator(t *testing.T) {
	o, err := readOperator(context.Background(), operatorExample(), noon)
	if err != nil {
		t.Fatal(err)
	}
	if len(o.Pools) != 2 || o.Pools[0].Name != "apps" || o.Pools[0].State != Unknown || o.Pools[0].Desired != 2 {
		t.Fatalf("pools = %+v", o.Pools)
	}
	p := o.Pools[1]
	if p.State != Busy || p.Reason != "6/9 VMs ready" || p.Ready != 6 || p.Desired != 9 {
		t.Errorf("pool = %+v", p)
	}
	for i, want := range []struct {
		name   string
		state  State
		reason string
	}{{"good", Healthy, ""}, {"new", Busy, ""}, {"bad", Failed, "no template"}, {"notready", Warning, "about notready"}, {"lost", Failed, "offline"},
		{"ill", Warning, "since 12:00 UTC"}, {"misconfigured", Warning, "HostConfig join failed: task x failed"}, {"gone", Healthy, ""}} {
		v := p.VMs[i]
		if v.Name != want.name || v.State != want.state || !strings.Contains(v.Reason, want.reason) || (want.reason == "") != (v.Reason == "") {
			t.Errorf("VM %s = %s %q, want %s %q", v.Name, v.State, v.Reason, want.state, want.reason)
		}
	}
	if n := p.VMs[0].Node; n == nil || !n.Ready || n.Version != "v1.36.8" || n.Reason != "" || p.VMs[7].Node != nil {
		t.Errorf("node = %+v", n)
	}
	if h := p.VMs[0].Hosts; len(h) != 1 || h[0].Config != "join" || h[0].LastRun == nil {
		t.Errorf("hosts = %+v", h)
	}
	if len(p.Events) != newestEvents || p.Events[0].Message != "newest" || p.Events[1].Message != "old" {
		t.Errorf("events = %+v", p.Events)
	}
	if c := o.HostConfigs[0]; c.State != Failed || c.Job != "join-3, join-4" || c.Hosts[0].State != Healthy || c.Hosts[1].State != Failed || c.Hosts[2].State != Busy {
		t.Errorf("HostConfig = %+v", c)
	}
}

func TestObjectState(t *testing.T) {
	for _, c := range []struct {
		status metav1.ConditionStatus
		reason string
		want   State
	}{{"True", "Ready", Healthy}, {"False", "Provisioning", Busy}, {"False", "Paused", Stopped}, {"False", "LimitReached", Warning}, {"False", "ProxmoxError", Failed}, {"False", "SomethingNew", Failed}, {"Unknown", "x", Unknown}} {
		if o := object("x", "VMNodePool", nil, ready(c.status, c.reason, "m"), nil); o.State != c.want || (o.Reason == "") != (c.want == Healthy) {
			t.Errorf("%s: %s %q", c.reason, o.State, o.Reason)
		}
	}
	now := metav1.NewTime(noon)
	if o := object("x", "VMNodePool", &now, ready("True", "Ready", ""), nil); o.State != Busy || o.Reason != "being deleted" {
		t.Errorf("deleted = %+v", o)
	}
	pool := v1alpha1.VMNodePool{Status: v1alpha1.VMNodePoolStatus{Conditions: append(ready("True", "Ready", ""), metav1.Condition{Type: "OutOfRoom", Status: "True", Message: "no node has room"})}}
	if p := buildOperator([]v1alpha1.VMNodePool{pool}, nil, nil, nil, noon).Pools[0]; p.State != Warning || p.Reason != "no node has room" {
		t.Errorf("without room = %+v", p.Object)
	}
}

// A node isn't Ready at once after it joined. That isn't a problem yet.
func TestNewNode(t *testing.T) {
	old, young := kubeNode("a", "False"), kubeNode("b", "False")
	old.CreationTimestamp, young.CreationTimestamp = metav1.NewTime(noon.Add(-newNode)), metav1.NewTime(noon.Add(time.Second-newNode))
	pool := v1alpha1.VMNodePool{Status: v1alpha1.VMNodePoolStatus{VMs: []v1alpha1.VMStatus{{Name: "a", Phase: "Ready"}, {Name: "b", Phase: "Ready"}}}}
	config := func(reason string, hosts ...string) v1alpha1.HostConfig {
		hc := v1alpha1.HostConfig{Status: v1alpha1.HostConfigStatus{Conditions: ready("False", reason, "m")}}
		for _, h := range hosts {
			hc.Status.Hosts = append(hc.Status.Hosts, v1alpha1.HostStatus{Name: h, State: "Configured"})
		}
		return hc
	}
	configs := []v1alpha1.HostConfig{config("NodesNotReady", "b", "good"), config("NodesNotReady", "a", "b"), config("NodesNotReady", "b", "no-node"), config("ProxmoxNodeOffline", "b")}
	o := buildOperator([]v1alpha1.VMNodePool{pool}, configs, []corev1.Node{old, young, kubeNode("good", "True")}, nil, noon)
	if v := o.Pools[0].VMs; v[0].State != Warning || v[1].State != Busy || v[1].Reason != "its Kubernetes node is starting" {
		t.Errorf("VMs = %+v", v)
	}
	for i, want := range []State{Busy, Warning, Warning, Warning} {
		if o.HostConfigs[i].State != want {
			t.Errorf("HostConfig %d = %s, want %s", i, o.HostConfigs[i].State, want)
		}
	}
}

func TestEventTime(t *testing.T) {
	later := noon.Add(time.Hour)
	for name, e := range map[string]corev1.Event{
		"series":     {Series: &corev1.EventSeries{LastObservedTime: metav1.NewMicroTime(later)}, EventTime: metav1.NewMicroTime(noon)},
		"last":       {LastTimestamp: metav1.NewTime(later), EventTime: metav1.NewMicroTime(noon)},
		"event time": {EventTime: metav1.NewMicroTime(later), ObjectMeta: metav1.ObjectMeta{CreationTimestamp: metav1.NewTime(noon)}},
		"creation":   {ObjectMeta: metav1.ObjectMeta{CreationTimestamp: metav1.NewTime(later)}},
	} {
		if got := eventTime(e); !got.Equal(later) {
			t.Errorf("%s: %s", name, got)
		}
	}
}

// Proxmox and Kubernetes can fail apart from each other, and nothing of a spec is passed on.
func TestOperatorAPI(t *testing.T) {
	pve, kube := example(), operatorExample()
	kube.pools[0].Spec.VMNameTemplate = "from-the-spec"
	s := NewServer(pve, "", kube, nil, logr.Discard())
	now := noon
	s.now = func() time.Time { return now }
	ask := func() (a answer, body string) {
		t.Helper()
		now = now.Add(Refresh)
		w := get(s.Handler(), "localhost", "/api/map")
		if err := json.Unmarshal(w.Body.Bytes(), &a); err != nil || w.Code != http.StatusOK {
			t.Fatal(w.Code, err)
		}
		return a, w.Body.String()
	}
	a, body := ask()
	if a.Map == nil || a.Operator == nil || a.OperatorError != "" {
		t.Fatalf("= %s", body)
	}
	for _, secret := range []string{"from-the-spec", "a-host-key"} {
		if strings.Contains(body, secret) {
			t.Errorf("the page gets %q", secret)
		}
	}
	kube.err = errors.New("no route to 192.0.2.9")
	a, body = ask()
	if a.Error != "" || a.OperatorError == "" || a.Operator == nil || strings.Contains(body, "192.0.2.9") {
		t.Errorf("without Kubernetes = %s", body)
	}
	kube.err, pve.err = nil, errors.New("down")
	a, _ = ask()
	if a.Error == "" || a.Map == nil || a.OperatorError != "" || a.Operator == nil {
		t.Errorf("without Proxmox = %+v", a)
	}
	pve.err = nil
	if a, _ = ask(); a.Error != "" {
		t.Errorf("afterwards = %+v", a)
	}
	calls := kube.calls
	get(s.Handler(), "localhost", "/api/map")
	if kube.calls != calls {
		t.Error("Kubernetes was asked again at once")
	}
}
