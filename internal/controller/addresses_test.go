package controller

import (
	"bytes"
	"context"
	"net/netip"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

func ipv4(addresses ...string) *v1alpha1.IPv4Spec {
	return &v1alpha1.IPv4Spec{Addresses: addresses, Prefix: 24, Gateway: "203.0.113.1", Nameservers: []string{"203.0.113.53"}}
}

func TestParseIPv4Spec(t *testing.T) {
	for name, tt := range map[string]struct {
		change func(*v1alpha1.IPv4Spec)
		err    string
	}{
		"fine":              {func(*v1alpha1.IPv4Spec) {}, ""},
		"other network":     {func(s *v1alpha1.IPv4Spec) { s.Addresses = []string{"203.0.112.5"} }, "isn't within 203.0.113.0/24"},
		"runs out of it":    {func(s *v1alpha1.IPv4Spec) { s.Addresses = []string{"203.0.113.250-203.0.114.3"} }, "isn't within"},
		"backwards":         {func(s *v1alpha1.IPv4Spec) { s.Addresses = []string{"203.0.113.9-203.0.113.2"} }, "ends before it begins"},
		"not an address":    {func(s *v1alpha1.IPv4Spec) { s.Addresses = []string{"203.0.113.300"} }, `"203.0.113.300" isn't an IPv4 address`},
		"bad end":           {func(s *v1alpha1.IPv4Spec) { s.Addresses = []string{"203.0.113.3-203.0.113.300"} }, "isn't an IPv4 address"},
		"wrong gateway":     {func(s *v1alpha1.IPv4Spec) { s.Gateway = "203.0.113.999" }, "gateway: "},
		"wrong nameserver":  {func(s *v1alpha1.IPv4Spec) { s.Nameservers = []string{"1.2.3.999"} }, "nameservers: "},
		"distant DNS":       {func(s *v1alpha1.IPv4Spec) { s.Nameservers = []string{"198.51.100.1"} }, ""},
		"impossible prefix": {func(s *v1alpha1.IPv4Spec) { s.Prefix = 40 }, "prefix: "},
	} {
		s := ipv4("203.0.113.5-203.0.113.9", "203.0.113.20")
		tt.change(s)
		if _, err := parseIPv4Spec(s); (err == nil) != (tt.err == "") || err != nil && !strings.Contains(err.Error(), tt.err) {
			t.Errorf("%s: error %v, want %q", name, err, tt.err)
		}
	}
}

func TestFreeAddress(t *testing.T) {
	for _, tt := range []struct {
		addresses, used []string
		want            string
	}{
		{[]string{"203.0.113.5-203.0.113.7"}, nil, "203.0.113.5"},
		{[]string{"203.0.113.5-203.0.113.7"}, []string{"203.0.113.5", "203.0.113.6"}, "203.0.113.7"},
		{[]string{"203.0.113.5", "203.0.113.9"}, []string{"203.0.113.5"}, "203.0.113.9"},
		{[]string{"203.0.113.5"}, []string{"203.0.113.5"}, ""},
		{[]string{"203.0.113.0-203.0.113.2"}, nil, "203.0.113.2"}, // neither the network nor the gateway
		{[]string{"203.0.113.53-203.0.113.54"}, nil, "203.0.113.54"},
		{[]string{"203.0.113.255"}, nil, ""},
	} {
		r, err := parseIPv4Spec(ipv4(tt.addresses...))
		if err != nil {
			t.Fatal(err)
		}
		used := map[netip.Addr]bool{}
		for _, u := range tt.used {
			used[netip.MustParseAddr(u)] = true
		}
		got := ""
		if ip, ok := r.free(used); ok {
			got = ip.String()
		}
		if got != tt.want {
			t.Errorf("%v without %v: %q, want %q", tt.addresses, tt.used, got, tt.want)
		}
	}
	end, err := parseIPv4Spec(&v1alpha1.IPv4Spec{Addresses: []string{"255.255.255.254-255.255.255.255"}, Prefix: 24, Gateway: "255.255.255.1"})
	if err != nil {
		t.Fatal(err)
	}
	if ip, ok := end.free(map[netip.Addr]bool{netip.MustParseAddr("255.255.255.254"): true}); ok {
		t.Errorf("got %s at the end of all addresses", ip)
	}
}

// staticPool creates a CloudInitConfig with static addresses and a pool that uses it.
func staticPool(t *testing.T, pve *fakeProxmox, name string, replicas int32, addresses ...string) {
	t.Helper()
	cic := readyConfig(t, pve, name+"-config", func(s *v1alpha1.CloudInitConfigSpec) { s.Network.IPv4 = ipv4(addresses...) })
	np := validVMNodePool(name, cic.Name)
	np.Spec.Replicas = ptr(replicas)
	create(t, np)
}

func nodePoolNow(t *testing.T, name string) *v1alpha1.VMNodePool {
	t.Helper()
	np := getNodePool(t, name)
	return &np
}

func assigned(np *v1alpha1.VMNodePool) []string {
	var out []string
	for _, e := range np.Status.VMs {
		out = append(out, e.AssignedAddress)
	}
	slices.Sort(out)
	return out
}

func wantAssigned(t *testing.T, np *v1alpha1.VMNodePool, want ...string) {
	t.Helper()
	if got := assigned(np); !slices.Equal(got, want) {
		t.Fatalf("%s: addresses %q, want %q; %s", np.Name, got, want, condition(t, np.Status.Conditions, "Ready").Message)
	}
}

func TestStaticAddresses(t *testing.T) {
	pve := newFakeProxmox()
	pve.instantClone = true
	r := newNodePoolReconciler(pve)
	r.CheckAddresses = true
	nodeWith(t, "static-other", "203.0.113.11", corev1.ConditionFalse) // may come back
	serviceWith(t, "static", "203.0.113.12")
	staticPool(t, pve, "static-a", 2, "203.0.113.10-203.0.113.15")
	mustReconcile(t, r, "static-a")
	a := nodePoolNow(t, "static-a")
	wantAssigned(t, a, "203.0.113.10", "203.0.113.13")
	for _, e := range a.Status.VMs {
		if got := recordedAddress(pve.vms[int(e.VMID)].cfg); got != e.AssignedAddress {
			t.Errorf("the description of %s has the address %q, want %q", e.Name, got, e.AssignedAddress)
		}
	}
	for range 3 {
		mustReconcile(t, r, "static-a")
	}
	found := 0
	for name, iso := range pve.isos {
		for _, e := range a.Status.VMs {
			if strings.Contains(name, e.Name) {
				found++
				if !bytes.Contains(iso, []byte("address: "+e.AssignedAddress+"/24\n        gateway: 203.0.113.1\n")) || !bytes.Contains(iso, []byte(strings.ToLower(macOf(pve.vms[int(e.VMID)].cfg["net0"])))) {
					t.Errorf("the ISO of %s doesn't give it %s", e.Name, e.AssignedAddress)
				}
			}
		}
	}
	if found != 2 {
		t.Fatalf("%d ISOs, want 2", found)
	}

	// Another CloudInitConfig with the same range never gives them again.
	staticPool(t, pve, "static-b", 3, "203.0.113.10-203.0.113.15")
	mustReconcile(t, r, "static-b")
	b := nodePoolNow(t, "static-b")
	wantAssigned(t, b, "203.0.113.14", "203.0.113.15")
	if c := condition(t, b.Status.Conditions, "Ready"); c.Reason != v1alpha1.ReasonLimitReached || !strings.Contains(c.Message, "all addresses of CloudInitConfig static-b-config") {
		t.Errorf("Ready = %+v", c)
	}
	// A VM goes, and its address can be used again.
	a = nodePoolNow(t, "static-a")
	a.Spec.Replicas = ptr(int32(0))
	if err := k8sClient.Update(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	for range 6 {
		mustReconcile(t, r, "static-a")
	}
	wantAssigned(t, nodePoolNow(t, "static-a"))
	mustReconcile(t, r, "static-b")
	wantAssigned(t, nodePoolNow(t, "static-b"), "203.0.113.10", "203.0.113.14", "203.0.113.15")
}

// Proxmox doesn't list a clone in the pool until it's done. Until then only the status has its address.
func TestStaticAddressesOfClones(t *testing.T) {
	pve := newFakeProxmox()
	r := newNodePoolReconciler(pve)
	staticPool(t, pve, "static-clone", 1, "203.0.113.90-203.0.113.95")
	staticPool(t, pve, "static-after", 1, "203.0.113.90-203.0.113.95")
	mustReconcile(t, r, "static-clone")
	mustReconcile(t, r, "static-after")
	wantAssigned(t, nodePoolNow(t, "static-clone"), "203.0.113.90")
	wantAssigned(t, nodePoolNow(t, "static-after"), "203.0.113.91")
}

// The status of a pool is lost, as after restoring it from a backup.
func TestStaticAddressesWithoutStatus(t *testing.T) {
	pve := newFakeProxmox()
	pve.instantClone = true
	r := newNodePoolReconciler(pve)
	staticPool(t, pve, "static-lost", 1, "203.0.113.30-203.0.113.35")
	mustReconcile(t, r, "static-lost")
	lost := nodePoolNow(t, "static-lost")
	wantAssigned(t, lost, "203.0.113.30")
	vm := pve.vms[int(lost.Status.VMs[0].VMID)]
	lost.Status = v1alpha1.VMNodePoolStatus{}
	if err := k8sClient.Status().Update(context.Background(), lost); err != nil {
		t.Fatal(err)
	}
	// Another pool still lists a VM that is gone, whose VMID the lost one has now.
	old := validVMNodePool("static-old", "none")
	create(t, old)
	old.Status.VMs = []v1alpha1.VMStatus{{Name: "gone", VMID: int32(vm.vmid), Node: "pve1", Phase: v1alpha1.VMPhaseReady}}
	if err := k8sClient.Status().Update(context.Background(), old); err != nil {
		t.Fatal(err)
	}
	staticPool(t, pve, "static-next", 1, "203.0.113.30-203.0.113.35")

	// As long as the VM can't be read, its address could be any.
	setNode := func(status string) {
		for i := range pve.nodes {
			if pve.nodes[i].Node == vm.node {
				pve.nodes[i].Status = status
			}
		}
	}
	setNode("offline")
	mustReconcile(t, r, "static-next")
	next := nodePoolNow(t, "static-next")
	wantAssigned(t, next)
	if c := condition(t, next.Status.Conditions, "Ready"); !strings.Contains(c.Message, "can't tell which addresses are free") {
		t.Errorf("Ready = %+v", c)
	}
	setNode("online")
	mustReconcile(t, r, "static-next")
	wantAssigned(t, nodePoolNow(t, "static-next"), "203.0.113.31")
	mustReconcile(t, r, "static-lost") // finds its VM, with its address
	wantAssigned(t, nodePoolNow(t, "static-lost"), "203.0.113.30")
}

// The range changes after a VM got its address and before it first starts.
func TestStaticAddressesChangeEarly(t *testing.T) {
	for name, change := range map[string]struct {
		first, want string
		spec        *v1alpha1.IPv4Spec
	}{
		"other": {"203.0.113.40", "203.0.113.60", ipv4("203.0.113.60-203.0.113.65")},
		"dhcp":  {"203.0.113.41", "", nil},
		"grown": {"203.0.113.42", "203.0.113.42", ipv4("203.0.113.42-203.0.113.49")},
	} {
		t.Run(name, func(t *testing.T) {
			pve := newFakeProxmox()
			r := newNodePoolReconciler(pve)
			staticPool(t, pve, "static-"+name, 1, change.first)
			mustReconcile(t, r, "static-"+name)
			first := nodePoolNow(t, "static-"+name)
			wantAssigned(t, first, change.first)
			var cic v1alpha1.CloudInitConfig
			if err := k8sClient.Get(context.Background(), client.ObjectKey{Name: "static-" + name + "-config"}, &cic); err != nil {
				t.Fatal(err)
			}
			cic.Spec.Network.IPv4 = change.spec
			if err := k8sClient.Update(context.Background(), &cic); err != nil {
				t.Fatal(err)
			}
			if err := reconcileOnce(t, &CloudInitConfigReconciler{Client: k8sClient, Proxmox: pve}, cic.Name); err != nil {
				t.Fatal(err)
			}
			pve.instantClone = true
			pve.completeClones()
			for range 8 {
				mustReconcile(t, r, "static-"+name)
			}
			got := nodePoolNow(t, "static-"+name)
			wantAssigned(t, got, change.want)
			if same := got.Status.VMs[0].Name == first.Status.VMs[0].Name; same != (name == "grown") {
				t.Errorf("the same VM: %v", same)
			}
			if got.Status.VMs[0].Phase != v1alpha1.VMPhaseReady {
				t.Errorf("VM = %+v", got.Status.VMs[0])
			}
		})
	}
}

// The API server drops the address when the CRD of VMNodePools doesn't have it.
func TestStaticAddressesWithOldCRD(t *testing.T) {
	pve := newFakeProxmox()
	pve.instantClone = true
	r := newNodePoolReconciler(pve)
	watching, err := client.NewWithWatch(restConfig, client.Options{Scheme: k8sClient.Scheme()})
	if err != nil {
		t.Fatal(err)
	}
	drop := func(obj client.Object) {
		if np, ok := obj.(*v1alpha1.VMNodePool); ok {
			for i := range np.Status.VMs {
				np.Status.VMs[i].AssignedAddress = ""
			}
		}
	}
	r.Client = interceptor.NewClient(watching, interceptor.Funcs{
		SubResourceUpdate: func(ctx context.Context, c client.Client, sub string, obj client.Object, opts ...client.SubResourceUpdateOption) error {
			drop(obj)
			return c.SubResource(sub).Update(ctx, obj, opts...)
		},
		SubResourcePatch: func(ctx context.Context, c client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			drop(obj)
			return c.SubResource(sub).Patch(ctx, obj, patch, opts...)
		},
	})
	staticPool(t, pve, "static-crd", 1, "203.0.113.80-203.0.113.85")
	_ = reconcileOnce(t, r, "static-crd")
	if n := pve.clones(); n != 0 {
		t.Errorf("%d clones, want none", n)
	}
	np := nodePoolNow(t, "static-crd")
	if c := condition(t, np.Status.Conditions, "Ready"); len(np.Status.VMs) != 0 || !strings.Contains(c.Message, "apply the chart's CRDs") {
		t.Errorf("VMs = %+v, Ready = %+v", np.Status.VMs, c)
	}
}

// A VM of the operator that someone moved out of its pool still counts.
func TestStaticAddressesOutsidePool(t *testing.T) {
	pve := newFakeProxmox()
	pve.instantClone = true
	pve.vms[555] = &fakeVM{vmid: 555, node: "pve1", pool: "elsewhere", cfg: proxmox.VMConfig{"name": "moved", "tags": managedTag, "description": addressLine("203.0.113.70")}}
	staticPool(t, pve, "static-moved", 1, "203.0.113.70-203.0.113.75")
	mustReconcile(t, newNodePoolReconciler(pve), "static-moved")
	wantAssigned(t, nodePoolNow(t, "static-moved"), "203.0.113.71")
}

func TestStaticAddressSpec(t *testing.T) {
	pve := newFakeProxmox()
	cic := validCloudInitConfig("static-wrong")
	cic.Spec.Network.IPv4 = ipv4("203.0.112.5")
	create(t, cic)
	if err := reconcileOnce(t, &CloudInitConfigReconciler{Client: k8sClient, Proxmox: pve}, cic.Name); err != nil {
		t.Fatal(err)
	}
	if err := k8sClient.Get(context.Background(), client.ObjectKeyFromObject(cic), cic); err != nil {
		t.Fatal(err)
	}
	if c := condition(t, cic.Status.Conditions, "Ready"); c.Status != metav1.ConditionFalse || c.Reason != v1alpha1.ReasonInvalidSpec || !strings.Contains(c.Message, "isn't within 203.0.113.0/24") {
		t.Errorf("Ready = %+v", c)
	}
	for name, spec := range map[string]*v1alpha1.IPv4Spec{
		"no addresses": {Prefix: 24, Gateway: "203.0.113.1"},
		"a script":     ipv4("203.0.113.5; reboot"),
		"IPv6":         ipv4("2001:db8::1"),
	} {
		bad := validCloudInitConfig("static-bad")
		bad.Spec.Network.IPv4 = spec
		if err := k8sClient.Create(context.Background(), bad); err == nil {
			t.Errorf("%s: accepted", name)
			_ = k8sClient.Delete(context.Background(), bad)
		}
	}
}
