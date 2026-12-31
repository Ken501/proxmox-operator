package ui

import (
	"cmp"
	"context"
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/Ken501/proxmox-operator/api/v1alpha1"
)

// newestEvents is how many events the page shows of a VMNodePool or HostConfig.
const newestEvents = 15

// Operator is what the operator does: its VMNodePools with their VMs, and its HostConfigs.
type Operator struct {
	Pools       []Pool       `json:"pools"`
	HostConfigs []HostConfig `json:"hostConfigs"`
}

// Object is what the page shows of every custom resource.
type Object struct {
	Name       string      `json:"name"`
	State      State       `json:"state"`
	Reason     string      `json:"reason,omitempty"`
	Conditions []Condition `json:"conditions"`
	Events     []Event     `json:"events"`
}

// Pool is a VMNodePool.
type Pool struct {
	Object
	Ready   int32 `json:"ready"`
	Desired int32 `json:"desired"`
	VMs     []VM  `json:"vms"`
}

// VM is a VM of a pool, with its Kubernetes node and what HostConfigs did on it.
type VM struct {
	Name        string     `json:"name"`
	ID          int32      `json:"id"`
	ProxmoxNode string     `json:"proxmoxNode"`
	Phase       string     `json:"phase"`
	State       State      `json:"state"`
	Reason      string     `json:"reason,omitempty"`
	Addresses   []string   `json:"addresses,omitempty"`
	Created     *time.Time `json:"created,omitempty"`
	Outdated    []string   `json:"outdated,omitempty"`
	// Named is whether someone asked for it to be replaced, which can be taken back.
	Named bool        `json:"named,omitempty"`
	Node  *KubeNode   `json:"node,omitempty"`
	Hosts []HostState `json:"hosts"`
}

// KubeNode is a VM's node in Kubernetes.
type KubeNode struct {
	Name     string `json:"name"`
	Ready    bool   `json:"ready"`
	Reason   string `json:"reason,omitempty"`
	Cordoned bool   `json:"cordoned"`
	Version  string `json:"version"`
}

// HostConfig is a HostConfig with its hosts.
type HostConfig struct {
	Object
	Summary string      `json:"summary,omitempty"`
	Job     string      `json:"job,omitempty"` // of the runs in progress, separated by commas
	Hosts   []HostState `json:"hosts"`
}

// HostState is how far a HostConfig is with a host.
type HostState struct {
	Config  string     `json:"config"`
	Host    string     `json:"host"`
	Step    string     `json:"step"`
	State   State      `json:"state"`
	Reason  string     `json:"reason,omitempty"`
	LastRun *time.Time `json:"lastRun,omitempty"`
}

// Condition is a condition of a custom resource.
type Condition struct {
	Type    string    `json:"type"`
	Status  string    `json:"status"`
	Reason  string    `json:"reason"`
	Message string    `json:"message"`
	Since   time.Time `json:"since"`
}

// Event is something that the operator did or noticed.
type Event struct {
	Time    time.Time `json:"time"`
	Warning bool      `json:"warning"`
	Reason  string    `json:"reason"`
	Message string    `json:"message"`
}

// Lister lists Kubernetes objects.
type Lister interface {
	List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error
}

// readOperator reads the operator's resources. It never passes on their specs, which may have
// something in them that isn't for everyone who sees the page.
func readOperator(ctx context.Context, kube Lister, now time.Time) (*Operator, error) {
	var pools v1alpha1.VMNodePoolList
	var configs v1alpha1.HostConfigList
	var nodes corev1.NodeList
	var events corev1.EventList
	// The API server answers from its memory with this version, which is new enough.
	cached := &client.ListOptions{Raw: &metav1.ListOptions{ResourceVersion: "0"}}
	for _, l := range []struct {
		list client.ObjectList
		opts []client.ListOption
	}{
		{&pools, []client.ListOption{cached}},
		{&configs, []client.ListOption{cached}},
		{&nodes, []client.ListOption{cached}},
		// Events of resources without a namespace are in this one.
		{&events, []client.ListOption{cached, client.InNamespace(metav1.NamespaceDefault),
			client.MatchingFieldsSelector{Selector: fields.OneTermEqualSelector("involvedObject.apiVersion", v1alpha1.GroupVersion.String())}}},
	} {
		if err := kube.List(ctx, l.list, l.opts...); err != nil {
			return nil, err
		}
	}
	return buildOperator(pools.Items, configs.Items, nodes.Items, events.Items, now), nil
}

func buildOperator(pools []v1alpha1.VMNodePool, configs []v1alpha1.HostConfig, nodes []corev1.Node, events []corev1.Event, now time.Time) *Operator {
	o := &Operator{Pools: []Pool{}, HostConfigs: []HostConfig{}}
	byName := map[string]*corev1.Node{} // a node has its VM's name
	for i := range nodes {
		byName[nodes[i].Name] = &nodes[i]
	}
	hosts := map[string][]HostState{} // by the host's name
	for _, hc := range configs {
		c := HostConfig{Object: object(hc.Name, "HostConfig", hc.DeletionTimestamp, hc.Status.Conditions, events), Summary: hc.Status.Summary, Hosts: []HostState{}}
		if hc.Status.CurrentRun != nil {
			c.Job = hc.Status.CurrentRun.JobName
			for _, run := range hc.Status.MoreRuns {
				c.Job += ", " + run.JobName
			}
		}
		for _, h := range hc.Status.Hosts {
			s := hostState(hc.Name, h)
			c.Hosts = append(c.Hosts, s)
			hosts[h.Name] = append(hosts[h.Name], s)
		}
		// Nodes need a moment after they joined. Only one that takes long is worth a warning.
		ready := meta.FindStatusCondition(hc.Status.Conditions, v1alpha1.ConditionReady)
		if c.State == Warning && ready.Reason == v1alpha1.ReasonNodesNotReady && !slices.ContainsFunc(hc.Status.Hosts, func(h v1alpha1.HostStatus) bool {
			n := byName[h.Name]
			return n == nil || !nodeReady(n) && !starting(n, now)
		}) {
			c.State = Busy
		}
		o.HostConfigs = append(o.HostConfigs, c)
	}
	for _, np := range pools {
		p := Pool{Object: object(np.Name, "VMNodePool", np.DeletionTimestamp, np.Status.Conditions, events), Ready: np.Status.ReadyReplicas, Desired: ptr.Deref(np.Spec.Replicas, 0), VMs: []VM{}}
		if np.Spec.Scaling != nil {
			p.Desired = np.Status.DesiredReplicas
		}
		if c := meta.FindStatusCondition(np.Status.Conditions, v1alpha1.ConditionOutOfRoom); p.State == Healthy && c != nil && c.Status == metav1.ConditionTrue {
			p.State, p.Reason = Warning, c.Message
		}
		for _, v := range np.Status.VMs {
			m := vm(v, byName[v.Name], hosts[v.Name], now)
			m.Named = toBeReplaced(&np, &v)
			p.VMs = append(p.VMs, m)
		}
		o.Pools = append(o.Pools, p)
	}
	slices.SortFunc(o.Pools, func(a, b Pool) int { return cmp.Compare(a.Name, b.Name) })
	slices.SortFunc(o.HostConfigs, func(a, b HostConfig) int { return cmp.Compare(a.Name, b.Name) })
	return o
}

func object(name, kind string, deleted *metav1.Time, conditions []metav1.Condition, events []corev1.Event) Object {
	o := Object{Name: name, State: Unknown, Reason: "the operator hasn't looked at it yet", Conditions: []Condition{}, Events: []Event{}}
	for _, c := range conditions {
		o.Conditions = append(o.Conditions, Condition{c.Type, string(c.Status), c.Reason, c.Message, c.LastTransitionTime.Time})
		if c.Type != v1alpha1.ConditionReady {
			continue
		}
		o.State, o.Reason = Failed, c.Message
		switch {
		case c.Status == metav1.ConditionTrue:
			o.State, o.Reason = Healthy, ""
		case c.Status == metav1.ConditionUnknown:
			o.State = Unknown
		case c.Reason == v1alpha1.ReasonPaused:
			o.State = Stopped
		case slices.Contains([]string{v1alpha1.ReasonProvisioning, v1alpha1.ReasonWaitingForHosts, v1alpha1.ReasonRunning, v1alpha1.ReasonDeleting}, c.Reason):
			o.State = Busy
		case slices.Contains([]string{v1alpha1.ReasonLimitReached, v1alpha1.ReasonNodesNotReady, v1alpha1.ReasonProxmoxNodeOffline, v1alpha1.ReasonCloudInitConfigNotReady}, c.Reason):
			o.State = Warning
		}
	}
	if deleted != nil && o.State != Failed {
		o.State = Busy
		if o.Reason == "" {
			o.Reason = "being deleted"
		}
	}
	for _, e := range events {
		if e.InvolvedObject.Kind == kind && e.InvolvedObject.Name == name {
			o.Events = append(o.Events, Event{eventTime(e), e.Type == corev1.EventTypeWarning, e.Reason, cmp.Or(e.Message, e.Reason)})
		}
	}
	slices.SortStableFunc(o.Events, func(a, b Event) int { return b.Time.Compare(a.Time) })
	o.Events = o.Events[:min(len(o.Events), newestEvents)]
	return o
}

// eventTime is when an event last happened. Which field has it depends on how it was recorded.
func eventTime(e corev1.Event) time.Time {
	switch {
	case e.Series != nil:
		return e.Series.LastObservedTime.Time
	case !e.LastTimestamp.IsZero():
		return e.LastTimestamp.Time
	case !e.EventTime.IsZero():
		return e.EventTime.Time
	}
	return e.CreationTimestamp.Time
}

func hostState(config string, h v1alpha1.HostStatus) HostState {
	s := HostState{Config: config, Host: h.Name, Step: string(h.State), State: Busy, Reason: h.Message, LastRun: when(h.LastRunTime)}
	switch h.State {
	case v1alpha1.HostConfigured:
		s.State = Healthy
	case v1alpha1.HostFailed:
		s.State = Failed
	}
	return s
}

// newNode is how long a node may take to become Ready after it joined, before that is a warning.
const newNode = 5 * time.Minute

func starting(n *corev1.Node, now time.Time) bool {
	return now.Sub(n.CreationTimestamp.Time) < newNode
}

func nodeReady(n *corev1.Node) bool {
	return slices.ContainsFunc(n.Status.Conditions, func(c corev1.NodeCondition) bool {
		return c.Type == corev1.NodeReady && c.Status == corev1.ConditionTrue
	})
}

func vm(v v1alpha1.VMStatus, n *corev1.Node, hosts []HostState, now time.Time) VM {
	m := VM{Name: v.Name, ID: v.VMID, ProxmoxNode: v.Node, Phase: string(v.Phase), State: Busy, Reason: v.Message, Addresses: v.Addresses,
		Created: when(v.CreatedAt), Hosts: hosts}
	if m.Hosts == nil {
		m.Hosts = []HostState{}
	}
	for _, o := range v.Outdated {
		m.Outdated = append(m.Outdated, string(o))
	}
	if n != nil {
		m.Node = &KubeNode{Name: n.Name, Cordoned: n.Spec.Unschedulable, Version: n.Status.NodeInfo.KubeletVersion, Reason: "it hasn't reported yet"}
		for _, c := range n.Status.Conditions {
			if c.Type == corev1.NodeReady {
				m.Node.Ready, m.Node.Reason = c.Status == corev1.ConditionTrue, c.Message
			}
		}
		if m.Node.Ready {
			m.Node.Reason = ""
		}
	}
	switch v.Phase {
	case v1alpha1.VMPhaseReady:
		m.State = Healthy
	case v1alpha1.VMPhaseFailed:
		m.State = Failed
	}
	if m.State != Healthy {
		return m
	}
	// The worst comes first: only one reason is shown on the map.
	failed := slices.IndexFunc(hosts, func(h HostState) bool { return h.State == Failed })
	switch {
	case v.LostSince != nil:
		m.State, m.Reason = Failed, "its Proxmox node is offline, and its Kubernetes node isn't Ready"
	case m.Node != nil && !m.Node.Ready && starting(n, now):
		m.State, m.Reason = Busy, "its Kubernetes node is starting"
	case m.Node != nil && !m.Node.Ready:
		m.State, m.Reason = Warning, "its Kubernetes node isn't Ready: "+m.Node.Reason
	case v.UnhealthySince != nil:
		m.State, m.Reason = Warning, cmp.Or(v.Message, "it has been unhealthy since "+v.UnhealthySince.UTC().Format("15:04 UTC"))
	case failed >= 0:
		m.State, m.Reason = Warning, "HostConfig "+hosts[failed].Config+" failed: "+hosts[failed].Reason
	}
	return m
}

func when(t *metav1.Time) *time.Time {
	if t == nil {
		return nil
	}
	return &t.Time
}
