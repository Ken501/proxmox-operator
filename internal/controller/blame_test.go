package controller

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

// A node is only avoided after a failure that may be its own.
func TestFailedCloneBlamesNode(t *testing.T) {
	const locked = "clone failed: cfs-lock 'storage-shared' error: got lock request timeout"
	for name, tt := range map[string]struct {
		request  error  // of the clone request
		exit     string // of the clone's task
		takeover bool   // before the task's end was seen
		blamed   bool
	}{
		"locked-request":  {request: &proxmox.APIError{StatusCode: 500, Message: "can't lock file '/var/lock/qemu-server/lock-9001.conf' - got timeout"}},
		"locked-task":     {exit: locked},
		"locked-takeover": {exit: locked, takeover: true},
		"other-takeover":  {exit: "clone failed: no space left", takeover: true},
		"other-request":   {request: errors.New("storage isn't available on the node"), blamed: true},
		"other-task":      {exit: "clone failed: no space left", blamed: true},
		"slow-storage":    {exit: "clone failed: command 'qemu-img info' failed: got timeout", blamed: true},
	} {
		t.Run(name, func(t *testing.T) {
			pve := newFakeProxmox()
			pve.cloneErr = tt.request
			r := newNodePoolReconciler(pve)
			now := time.Now()
			r.Now = func() time.Time { return now }
			cic := readyConfig(t, pve, "blame-"+name+"-config", nil)
			np := validVMNodePool("blame-"+name, cic.Name)
			np.Spec.Replicas = ptr(int32(1))
			create(t, np)
			mustReconcile(t, r, np.Name)
			if tt.request == nil {
				vms := getNodePool(t, np.Name).Status.VMs
				if len(vms) != 1 || vms[0].Node != "pve2" {
					t.Fatalf("VMs = %+v, want one on pve2", vms)
				}
				id := int(vms[0].VMID)
				pve.mu.Lock()
				pve.tasks[pve.vms[id].cloneTask] = proxmox.TaskStatus{Status: "stopped", ExitStatus: tt.exit}
				delete(pve.vms, id)
				pve.mu.Unlock()
				if tt.takeover {
					r = newNodePoolReconciler(pve)
					r.Now = func() time.Time { return now }
				}
				now = now.Add(2 * cloneGrace)
				mustReconcile(t, r, np.Name)
			}
			if e := drainEvents(r); !strings.Contains(e, "CreateFailed") {
				t.Fatalf("no CreateFailed event: %s", e)
			}
			pve.cloneErr = nil
			now = now.Add(10 * time.Minute) // past the backoff, within nodeAvoidance
			mustReconcile(t, r, np.Name)
			want := "pve2" // most free memory
			if tt.blamed {
				want = "pve1"
			}
			if vms := getNodePool(t, np.Name).Status.VMs; len(vms) != 1 || vms[0].Node != want {
				t.Errorf("VMs = %+v, want one on %s", vms, want)
			}
		})
	}
}
