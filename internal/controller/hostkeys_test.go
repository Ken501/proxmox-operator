package controller

import (
	"bytes"
	"encoding/base64"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

func TestPublicKey(t *testing.T) {
	good := testHostKey(1)
	blob := strings.Fields(good)[1]
	for name, tc := range map[string]struct{ text, want string }{
		"with a comment":     {good + " root@vm\n", good},
		"without":            {good, good},
		"a second line":      {good + "\n* " + good + "\n", good},
		"empty":              {"", ""},
		"type only":          {"ssh-ed25519", ""},
		"another type":       {"ssh-rsa " + blob, ""},
		"unknown type":       {"ssh-dss " + blob, ""},
		"marker":             {"@cert-authority * " + good, ""},
		"not base64":         {"ssh-ed25519 AAAA*", ""},
		"too short":          {"ssh-ed25519 " + base64.StdEncoding.EncodeToString([]byte{0, 0, 0, 11}), ""},
		"longer than a key":  {good + strings.Repeat(" ", maxHostKey), ""},
		"a private key":      {"-----BEGIN OPENSSH PRIVATE KEY-----\nAAAA\n", ""},
		"type length is off": {"ssh-ed25519 " + base64.StdEncoding.EncodeToString(append([]byte{0, 0, 0, 12}, "ssh-ed25519 and more"...)), ""},
	} {
		if got := publicKey(tc.text); got != tc.want {
			t.Errorf("%s: publicKey = %q, want %q", name, got, tc.want)
		}
	}
}

func TestVMHostKeys(t *testing.T) {
	pve := newFakeProxmox()
	pve.instantClone = true
	r := newNodePoolReconciler(pve)
	now := time.Now()
	r.Now = func() time.Time { return now }
	cic := readyConfig(t, pve, "hostkeys-config", nil)
	nodePool := validVMNodePool("hostkeys", cic.Name)
	nodePool.Spec.Replicas = ptr(int32(1))
	create(t, nodePool)
	vm := func() v1alpha1.VMStatus { t.Helper(); return getNodePool(t, nodePool.Name).Status.VMs[0] }
	answer := func(marker error, keys map[string]string) {
		pve.guestFile = func(_ int, path string) (string, error) {
			if strings.HasSuffix(path, "/sem/config_ssh") {
				return "", marker
			}
			if key, ok := keys[path]; ok {
				return key, nil
			}
			return "", missingFile(path)
		}
	}

	// cloud-init hasn't replaced the template's keys: they must not be taken for the VM's.
	template := map[string]string{hostKeyFiles[0]: testHostKey(1)}
	answer(missingFile("config_ssh"), template)
	for range 4 {
		mustReconcile(t, r, nodePool.Name)
	}
	if e := vm(); e.Phase != v1alpha1.VMPhaseReady || len(e.HostKeys) != 0 || e.HostKeysMessage != "" {
		t.Fatalf("VM = %s, keys %q (%s); want Ready and still waiting for its keys", e.Phase, e.HostKeys, e.HostKeysMessage)
	}

	// Its own keys, one of them unusable.
	own := map[string]string{hostKeyFiles[0]: testHostKey(2) + " root@vm\n", hostKeyFiles[2]: "ssh-rsa nonsense\n"}
	answer(nil, own)
	mustReconcile(t, r, nodePool.Name)
	if e := vm(); !slices.Equal(e.HostKeys, []string{testHostKey(2)}) {
		t.Fatalf("keys = %q, want its own", e.HostKeys)
	}

	// Known keys aren't asked for again, until the VM has been off.
	pve.calls = nil
	mustReconcile(t, r, nodePool.Name)
	if slices.ContainsFunc(pve.calls, func(c string) bool { return strings.HasPrefix(c, "GuestFile") }) {
		t.Errorf("calls = %q, want no files read", pve.calls)
	}
	own[hostKeyFiles[0]] = testHostKey(3)
	pve.vms[int(vm().VMID)].running = false
	for range 3 {
		mustReconcile(t, r, nodePool.Name)
	}
	if e := vm(); !slices.Equal(e.HostKeys, []string{testHostKey(3)}) {
		t.Errorf("keys after a restart = %q, want the new one", e.HostKeys)
	}
}

func TestVMHostKeysUnknown(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		late bool // only after vmReadyTimeout
		want string
	}{
		"forbidden": {&proxmox.APIError{StatusCode: http.StatusForbidden, Message: "Permission check failed (/vms/100, VM.GuestAgent.FileRead)"}, false, "grant VM.GuestAgent.FileRead"},
		"disabled":  {&proxmox.APIError{StatusCode: http.StatusInternalServerError, Message: "Agent error: Command guest-file-open has been disabled"}, true, "may not read files"},
		"denied":    {&proxmox.APIError{StatusCode: http.StatusInternalServerError, Message: "Agent error: failed to open file '/var/lib/cloud/instances/x/sem/config_ssh' (mode: 'r'): Permission denied"}, true, "may not read files"},
		"no marker": {missingFile("config_ssh"), true, "cloud-init hasn't made"},
	} {
		t.Run(name, func(t *testing.T) {
			pve := newFakeProxmox()
			pve.instantClone = true
			r := newNodePoolReconciler(pve)
			now := time.Now()
			r.Now = func() time.Time { return now }
			id := "nokeys-" + strings.ReplaceAll(name, " ", "-")
			cic := readyConfig(t, pve, id, nil)
			nodePool := validVMNodePool(id, cic.Name)
			nodePool.Spec.Replicas = ptr(int32(1))
			create(t, nodePool)
			pve.guestFile = func(int, string) (string, error) { return "", tc.err }
			for range 4 {
				mustReconcile(t, r, id)
			}
			if tc.late {
				if e := getNodePool(t, id).Status.VMs[0]; e.HostKeysMessage != "" {
					t.Fatalf("message = %q before the timeout", e.HostKeysMessage)
				}
				now = now.Add(DefaultVMReadyTimeout + time.Minute)
				mustReconcile(t, r, id)
			}
			if e := getNodePool(t, id).Status.VMs[0]; e.Phase != v1alpha1.VMPhaseReady || !strings.Contains(e.HostKeysMessage, tc.want) {
				t.Fatalf("VM = %s, message %q; want Ready and %q", e.Phase, e.HostKeysMessage, tc.want)
			}
			// A restart doesn't make HostConfigs wait again.
			np := getNodePool(t, id)
			np.Status.VMs[0].Phase, np.Status.VMs[0].StartedAt = v1alpha1.VMPhaseStarting, ptr(metav1.NewTime(now))
			if err := k8sClient.Status().Update(t.Context(), &np); err != nil {
				t.Fatal(err)
			}
			mustReconcile(t, r, id)
			if e := getNodePool(t, id).Status.VMs[0]; e.Phase != v1alpha1.VMPhaseReady || !strings.Contains(e.HostKeysMessage, tc.want) {
				t.Fatalf("after a restart: VM = %s, message %q; want Ready and %q", e.Phase, e.HostKeysMessage, tc.want)
			}
			// It keeps trying: the permission may be granted later.
			pve.guestFile = nil
			mustReconcile(t, r, id)
			if e := getNodePool(t, id).Status.VMs[0]; len(e.HostKeys) != 1 || e.HostKeysMessage != "" {
				t.Errorf("keys = %q (%s), want one", e.HostKeys, e.HostKeysMessage)
			}
		})
	}
}

// Where the guest agent may not read files, a VM announces its key with a mount point.
func TestVMHostKeysAnnounced(t *testing.T) {
	pve := newFakeProxmox()
	pve.instantClone = true
	r := newNodePoolReconciler(pve)
	id := "announced"
	cic := readyConfig(t, pve, id, nil)
	nodePool := validVMNodePool(id, cic.Name)
	nodePool.Spec.Replicas = ptr(int32(1))
	create(t, nodePool)
	pve.guestFile = func(int, string) (string, error) {
		return "", &proxmox.APIError{StatusCode: http.StatusInternalServerError, Message: "Agent error: Command guest-file-open has been disabled"}
	}
	key := testHostKey(1)
	mount := strings.ReplaceAll(strings.Fields(key)[1], "/", "_")
	pve.mountPoints = []string{"/", "/run/pvekit/another-vm/" + mount}
	for range 4 {
		mustReconcile(t, r, id)
	}
	e := getNodePool(t, id).Status.VMs[0]
	if e.Phase != v1alpha1.VMPhaseReady || len(e.HostKeys) != 0 || e.HostKeysMessage != "" {
		t.Fatalf("VM = %s, keys %q (%s); want it to wait for the key", e.Phase, e.HostKeys, e.HostKeysMessage)
	}
	for _, wrong := range []string{"bm90IGEga2V5", "x\ny", ""} {
		pve.mountPoints = []string{"/run/pvekit/" + e.Name + "/" + wrong}
		mustReconcile(t, r, id)
		if e := getNodePool(t, id).Status.VMs[0]; len(e.HostKeys) != 0 {
			t.Fatalf("took %q as the key %q", wrong, e.HostKeys)
		}
	}
	iso := pve.isos[e.Node+"/"+isoVolume(cic.Spec.ISOStorage, e.Name)]
	if !bytes.Contains(iso, []byte("/run/pvekit/"+e.Name+"/$key")) {
		t.Error("the VM's cloud-init data doesn't announce the key")
	}
	pve.mountPoints = []string{"/run/pvekit/" + e.Name + "/" + mount, "/"}
	mustReconcile(t, r, id)
	if e := getNodePool(t, id).Status.VMs[0]; !slices.Equal(e.HostKeys, []string{key}) || e.HostKeysMessage != "" {
		t.Errorf("keys = %q (%s), want %q", e.HostKeys, e.HostKeysMessage, key)
	}
}

// VMs that were Ready before the operator knew about host keys must not hold up their HostConfig.
func TestVMHostKeysOfOldVMs(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(*fakeProxmox, *v1alpha1.VMNodePool, *v1alpha1.CloudInitConfig)
		keys   bool
	}{
		"up": {func(*fakeProxmox, *v1alpha1.VMNodePool, *v1alpha1.CloudInitConfig) {}, true},
		"agent-quiet": {func(pve *fakeProxmox, _ *v1alpha1.VMNodePool, _ *v1alpha1.CloudInitConfig) {
			pve.agentDown = true
		}, false},
		"paused": {func(_ *fakeProxmox, np *v1alpha1.VMNodePool, _ *v1alpha1.CloudInitConfig) {
			np.Annotations = map[string]string{v1alpha1.PausedAnnotation: "true"}
			if err := k8sClient.Update(t.Context(), np); err != nil {
				t.Fatal(err)
			}
		}, true},
		"paused-agent-quiet": {func(pve *fakeProxmox, np *v1alpha1.VMNodePool, _ *v1alpha1.CloudInitConfig) {
			pve.agentDown = true
			np.Annotations = map[string]string{v1alpha1.PausedAnnotation: "true"}
			if err := k8sClient.Update(t.Context(), np); err != nil {
				t.Fatal(err)
			}
		}, false},
		"config-gone": {func(_ *fakeProxmox, _ *v1alpha1.VMNodePool, cic *v1alpha1.CloudInitConfig) {
			cic.Finalizers = nil
			if err := k8sClient.Update(t.Context(), cic); err != nil {
				t.Fatal(err)
			}
			if err := k8sClient.Delete(t.Context(), cic); err != nil {
				t.Fatal(err)
			}
		}, true},
	} {
		t.Run(name, func(t *testing.T) {
			pve := newFakeProxmox()
			pve.instantClone = true
			r := newNodePoolReconciler(pve)
			now := time.Now()
			r.Now = func() time.Time { return now }
			id := "oldvms-" + name
			cic := readyConfig(t, pve, id, nil)
			nodePool := validVMNodePool(id, cic.Name)
			nodePool.Spec.Replicas = ptr(int32(1))
			create(t, nodePool)
			for range 4 {
				mustReconcile(t, r, id)
			}
			// As an older operator left it
			np := getNodePool(t, id)
			if np.Status.VMs[0].Phase != v1alpha1.VMPhaseReady {
				t.Fatalf("VM = %+v", np.Status.VMs[0])
			}
			np.Status.VMs[0].HostKeys = nil
			if err := k8sClient.Status().Update(t.Context(), &np); err != nil {
				t.Fatal(err)
			}
			if err := k8sClient.Get(t.Context(), client.ObjectKeyFromObject(cic), cic); err != nil {
				t.Fatal(err)
			}
			tc.change(pve, &np, cic)
			now = now.Add(DefaultVMReadyTimeout + time.Minute)
			for range 2 {
				_ = reconcileOnce(t, r, id)
			}
			e := getNodePool(t, id).Status.VMs[0]
			if got := len(e.HostKeys) > 0; got != tc.keys || !got && e.HostKeysMessage == "" {
				t.Errorf("VM = %s, keys %q, message %q", e.Phase, e.HostKeys, e.HostKeysMessage)
			}
		})
	}
}
