package controller

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

var (
	sumA = "sha256:" + strings.Repeat("a", 64)
	sumB = "sha256:" + strings.Repeat("b", 64)
)

type templateTest struct {
	t    *testing.T
	pve  *fakeProxmox
	r    *VMTemplateReconciler
	name string
	now  time.Time
}

func newTemplateTest(t *testing.T, name string, mutate func(*v1alpha1.VMTemplateSpec)) *templateTest {
	t.Helper()
	pve := newFakeProxmox()
	pve.storages = append(pve.storages, proxmox.Storage{Storage: "images", Type: "dir", Content: "import"})
	tt := &templateTest{t: t, pve: pve, name: name, now: time.Now()}
	tt.r = &VMTemplateReconciler{
		Client: k8sClient, Reader: k8sClient, Proxmox: pve, Recorder: events.NewFakeRecorder(100), ResyncPeriod: 10 * time.Minute,
		Pool: testPool, ClusterID: testCluster, Enabled: true, Now: func() time.Time { return tt.now },
	}
	vmt := &v1alpha1.VMTemplate{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: v1alpha1.VMTemplateSpec{
		Image:   v1alpha1.TemplateImage{URL: "https://images.example.com/a.img", Checksum: sumA},
		Storage: "local-lvm", ImageStorage: "images", Nodes: []string{"pve1"},
	}}
	if mutate != nil {
		mutate(&vmt.Spec)
	}
	create(t, vmt)
	return tt
}

func (tt *templateTest) get() *v1alpha1.VMTemplate {
	tt.t.Helper()
	var vmt v1alpha1.VMTemplate
	if err := k8sClient.Get(context.Background(), types.NamespacedName{Name: tt.name}, &vmt); err != nil {
		tt.t.Fatal(err)
	}
	return &vmt
}

func (tt *templateTest) pass(n int) *v1alpha1.VMTemplate {
	tt.t.Helper()
	for range n {
		if _, err := tt.r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: tt.name}}); err != nil {
			tt.t.Fatal(err)
		}
		tt.now = tt.now.Add(5 * time.Second)
	}
	var vmt v1alpha1.VMTemplate
	if err := k8sClient.Get(context.Background(), types.NamespacedName{Name: tt.name}, &vmt); client.IgnoreNotFound(err) != nil {
		tt.t.Fatal(err)
	}
	return &vmt
}

func (tt *templateTest) update(change func(*v1alpha1.VMTemplate)) {
	tt.t.Helper()
	vmt := tt.get()
	change(vmt)
	if err := k8sClient.Update(context.Background(), vmt); err != nil {
		tt.t.Fatal(err)
	}
}

func (tt *templateTest) want(vmt *v1alpha1.VMTemplate, reason string) {
	tt.t.Helper()
	if c := condition(tt.t, vmt.Status.Conditions, "Ready"); c.Reason != reason {
		tt.t.Fatalf("condition = %+v, want %s; templates = %+v", c, reason, vmt.Status.Templates)
	}
}

func (tt *templateTest) count(call string) int {
	n := 0
	for _, c := range tt.pve.calls {
		if strings.HasPrefix(c, call) {
			n++
		}
	}
	return n
}

// built returns the templates in Proxmox with the tag, by name.
func (tt *templateTest) built() (names []string) {
	for _, v := range tt.pve.vms {
		if strings.Contains(v.cfg["tags"], templateTag) {
			names = append(names, v.cfg["name"]+"@"+v.node)
		}
	}
	slices.Sort(names)
	return names
}

func TestTemplateBuild(t *testing.T) {
	tt := newTemplateTest(t, "tpl-build", func(s *v1alpha1.VMTemplateSpec) { s.Nodes = nil })
	vmt := tt.pass(1)
	tt.want(vmt, v1alpha1.ReasonBuilding)
	vmt = tt.pass(30)
	tt.want(vmt, v1alpha1.ReasonReady)
	if got := tt.built(); !slices.Equal(got, []string{"tpl-build@pve1", "tpl-build@pve2", "tpl-build@pve3"}) {
		t.Fatalf("templates = %q, want one on each node, since the storage isn't shared", got)
	}
	if len(tt.pve.isos) != 0 {
		t.Errorf("images left behind: %d", len(tt.pve.isos))
	}
	for _, e := range vmt.Status.Templates {
		if v := tt.pve.vms[int(e.VMID)]; v == nil || !v.template || v.pool != testPool {
			t.Errorf("VMID %d = %+v, want a template in the pool", e.VMID, v)
		}
	}
	// A CloudInitConfig finds them by name, without knowing about VMTemplates.
	cic := readyConfig(t, tt.pve, "tpl-build-config", func(s *v1alpha1.CloudInitConfigSpec) {
		s.Template = v1alpha1.TemplateSelector{Name: "tpl-build"}
	})
	if len(cic.Status.Templates) != 3 {
		t.Errorf("the CloudInitConfig found %+v", cic.Status.Templates)
	}
	// A clone inherits the template's tags and hardware, and still gets the pool's settings.
	pool := validVMNodePool("tpl-build-pool", cic.Name)
	pool.Spec.Replicas = ptr(int32(1))
	create(t, pool)
	pools := newNodePoolReconciler(tt.pve)
	for range 6 {
		mustReconcile(t, pools, pool.Name)
		tt.pve.completeClones()
	}
	vms := getNodePool(t, pool.Name).Status.VMs
	if len(vms) != 1 {
		t.Fatalf("VMs = %+v, want one", vms)
	}
	if cfg := tt.pve.vms[int(vms[0].VMID)].cfg; cfg["cores"] != "2" || cfg["memory"] != "2048" || !strings.HasPrefix(cfg["net0"], "virtio") || strings.Contains(cfg["tags"], templateTag) {
		t.Errorf("the VM's configuration = %v, want the pool's", cfg)
	}
	// Nothing more to do
	tt.pve.calls = nil
	tt.pass(3)
	if n := tt.count("DownloadImage") + tt.count("CreateVM") + tt.count("DeleteVM"); n != 0 {
		t.Errorf("calls = %q", tt.pve.calls)
	}
}

func TestTemplateSharedStorage(t *testing.T) {
	tt := newTemplateTest(t, "tpl-shared", func(s *v1alpha1.VMTemplateSpec) { s.Nodes, s.Storage = nil, "ceph" })
	tt.pve.storages = append(tt.pve.storages, proxmox.Storage{Storage: "ceph", Type: "rbd", Content: "images", Shared: 1})
	tt.pve.nodes[0].Status = "offline"
	tt.want(tt.pass(10), v1alpha1.ReasonReady)
	if got := tt.built(); !slices.Equal(got, []string{"tpl-shared@pve2"}) {
		t.Fatalf("templates = %q, want one on the first node that is online", got)
	}
	tt.pve.nodes[0].Status = "online"
	tt.want(tt.pass(10), v1alpha1.ReasonReady)
	if got := tt.built(); len(got) != 1 {
		t.Errorf("templates = %q, want still one", got)
	}
}

// On a storage with other things, the token shouldn't be allowed to delete. The image then stays.
func TestTemplateKeepsImage(t *testing.T) {
	tt := newTemplateTest(t, "tpl-keep", nil)
	tt.pve.keepImages = true
	tt.want(tt.pass(8), v1alpha1.ReasonReady)
	if len(tt.pve.isos) != 1 {
		t.Errorf("%d images, want the one that can't be deleted", len(tt.pve.isos))
	}
	if err := k8sClient.Delete(context.Background(), tt.get()); err != nil {
		t.Fatal(err)
	}
	if vmt := tt.pass(5); vmt.Name != "" || len(tt.built()) != 0 {
		t.Errorf("still there: %+v, %q", vmt.Status, tt.built())
	}
}

// Nodes that share the storage for images need one download, which goes after the last build.
func TestTemplateSharedImage(t *testing.T) {
	tt := newTemplateTest(t, "tpl-shared-image", func(s *v1alpha1.VMTemplateSpec) { s.Nodes = []string{"pve1", "pve2"} })
	for i, s := range tt.pve.storages {
		if s.Storage == "images" {
			tt.pve.storages[i].Shared = 1
		}
	}
	tt.pass(5)
	if n := tt.count("DeleteVolume"); n != 0 {
		t.Errorf("%d deletes before the second node has its template", n)
	}
	tt.want(tt.pass(12), v1alpha1.ReasonReady)
	if n := tt.count("DeleteVolume"); n != 1 {
		t.Errorf("%d deletes, want one at the end", n)
	}
}

func TestTemplateNewImage(t *testing.T) {
	tt := newTemplateTest(t, "tpl-new", nil)
	old := tt.pass(8).Status.Templates[0].VMID
	tt.pve.badImage = true
	tt.update(func(v *v1alpha1.VMTemplate) { v.Spec.Image.Checksum = sumB })
	vmt := tt.pass(5)
	tt.want(vmt, v1alpha1.ReasonBuildFailed)
	if got := tt.built(); !slices.Equal(got, []string{"tpl-new@pve1"}) {
		t.Fatalf("templates = %q: the old one must stay usable while the new image fails", got)
	}
	if n := tt.count("DownloadImage"); n != 2 {
		t.Errorf("%d downloads, want no quick retries", n)
	}
	tt.pve.badImage = false
	tt.now = tt.now.Add(buildRetry)
	tt.want(tt.pass(12), v1alpha1.ReasonReady)
	if got := tt.built(); !slices.Equal(got, []string{"tpl-new" + oldSuffix + "@pve1", "tpl-new@pve1"}) {
		t.Fatalf("templates = %q, want the new one, and the old one renamed", got)
	}

	// After an hour the old one goes, but not while a VM is being cloned.
	cic := validCloudInitConfig("tpl-new-config")
	cic.Spec.Template = v1alpha1.TemplateSelector{Name: "tpl-new"}
	create(t, cic)
	pool := validVMNodePool("tpl-new-pool", cic.Name)
	create(t, pool)
	started := metav1.NewTime(tt.now.Add(supersededFor))
	pool.Status.VMs = []v1alpha1.VMStatus{{Name: "x", VMID: 5000, Phase: v1alpha1.VMPhaseCreating, CreatedAt: &started}}
	// Other pools don't matter, whatever they do.
	other := validVMNodePool("tpl-new-other", "any")
	create(t, other)
	other.Status.VMs = []v1alpha1.VMStatus{{Name: "y", VMID: 5001, Phase: v1alpha1.VMPhaseCreating, CreatedAt: &started}}
	if err := k8sClient.Status().Update(context.Background(), other); err != nil {
		t.Fatal(err)
	}
	if err := k8sClient.Status().Update(context.Background(), pool); err != nil {
		t.Fatal(err)
	}
	tt.now = tt.now.Add(supersededFor)
	tt.pass(3)
	if tt.pve.vms[int(old)] == nil {
		t.Fatal("the old template is gone while a VM is being cloned")
	}
	// That clone ended long ago; the pool just didn't get to say so.
	tt.now = tt.now.Add(createTimeout)
	vmt = tt.pass(4)
	tt.want(vmt, v1alpha1.ReasonReady)
	if tt.pve.vms[int(old)] != nil || len(vmt.Status.Templates) != 1 || len(tt.built()) != 1 {
		t.Errorf("templates = %q, status %+v; want only the new one", tt.built(), vmt.Status.Templates)
	}
}

// Whenever the operator stops, the next one goes on: nothing is built twice or left behind.
func TestTemplateInterrupted(t *testing.T) {
	for _, call := range []string{"DownloadImage", "CreateVMFromImage", "UpdateVMConfig", "ConvertToTemplate", "DeleteVolume"} {
		for _, after := range []bool{false, true} {
			name := "tpl-stop-" + strings.ToLower(call)
			if after {
				name += "-after"
			}
			t.Run(name, func(t *testing.T) {
				tt := newTemplateTest(t, name, nil)
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				stopped := false
				tt.pve.before = func(c string) {
					if !stopped && strings.HasPrefix(c, call) {
						stopped = true
						cancel() // the status can't be written any more
						if !after {
							tt.pve.err = errors.New("the operator is gone")
						}
					}
				}
				for range 20 {
					_, _ = tt.r.Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Name: name}})
					if stopped {
						break
					}
				}
				if !stopped {
					t.Fatalf("%s was never called", call)
				}
				tt.pve.err = nil
				tt.now = tt.now.Add(cloneGrace + time.Second)
				tt.want(tt.pass(20), v1alpha1.ReasonReady)
				if got := tt.built(); !slices.Equal(got, []string{name + "@pve1"}) || len(tt.pve.isos) != 0 {
					t.Errorf("templates = %q, %d images; want one template and no image", got, len(tt.pve.isos))
				}
			})
		}
	}
}

func TestTemplateStatusLost(t *testing.T) {
	tt := newTemplateTest(t, "tpl-lost", nil)
	was := tt.pass(8).Status.Templates[0]
	vmt := tt.get()
	vmt.Status = v1alpha1.VMTemplateStatus{}
	if err := k8sClient.Status().Update(context.Background(), vmt); err != nil {
		t.Fatal(err)
	}
	vmt = tt.pass(5)
	tt.want(vmt, v1alpha1.ReasonReady)
	if len(vmt.Status.Templates) != 1 || vmt.Status.Templates[0].VMID != was.VMID || tt.count("DownloadImage") != 1 {
		t.Errorf("templates = %+v, want the one that was there", vmt.Status.Templates)
	}
	// Someone deletes it by hand
	delete(tt.pve.vms, int(was.VMID))
	tt.want(tt.pass(8), v1alpha1.ReasonReady)
	if len(tt.built()) != 1 {
		t.Errorf("templates = %q, want a new one", tt.built())
	}
}

func TestTemplateDelete(t *testing.T) {
	tt := newTemplateTest(t, "tpl-del", nil)
	tt.pass(8)
	foreign := len(tt.pve.vms) - 1
	cic := validCloudInitConfig("tpl-del-config")
	cic.Spec.Template = v1alpha1.TemplateSelector{Name: "tpl-del"}
	create(t, cic)
	if err := k8sClient.Delete(context.Background(), tt.get()); err != nil {
		t.Fatal(err)
	}
	tt.want(tt.pass(3), v1alpha1.ReasonInUse)
	if len(tt.built()) != 1 {
		t.Fatal("deleted while a CloudInitConfig uses it")
	}
	if err := k8sClient.Delete(context.Background(), cic); err != nil {
		t.Fatal(err)
	}
	tt.r.Enabled = false // turned off since: what it built still goes
	if vmt := tt.pass(5); vmt.Name != "" {
		t.Errorf("still there: %+v", vmt.Status)
	}
	if len(tt.built()) != 0 || len(tt.pve.vms) != foreign {
		t.Errorf("templates = %q, %d other VMs, want %d", tt.built(), len(tt.pve.vms), foreign)
	}
}

func TestTemplateProblems(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(*templateTest)
		spec   func(*v1alpha1.VMTemplateSpec)
		reason string
	}{
		"off":        {func(tt *templateTest) { tt.r.Enabled = false }, nil, v1alpha1.ReasonNotAllowed},
		"no-storage": {nil, func(s *v1alpha1.VMTemplateSpec) { s.Storage = "nope" }, v1alpha1.ReasonStorageNotFound},
		"no-import":  {nil, func(s *v1alpha1.VMTemplateSpec) { s.ImageStorage = "local" }, v1alpha1.ReasonStorageContentMissing},
		"no-node":    {nil, func(s *v1alpha1.VMTemplateSpec) { s.Nodes = []string{"pve9"} }, v1alpha1.ReasonNodeNotFound},
		"offline":    {func(tt *templateTest) { tt.pve.nodes[0].Status = "offline" }, nil, v1alpha1.ReasonProxmoxNodeOffline},
		"name-pool": {func(tt *templateTest) {
			tt.pve.vms[9000].cfg["name"], tt.pve.vms[9000].pool = tt.name, testPool
		}, nil, v1alpha1.ReasonNameTaken},
		"name-cluster": {func(tt *templateTest) { // built by the operator of another Kubernetes cluster
			vm := tt.pve.vms[9000]
			vm.cfg["name"], vm.pool, vm.cfg["tags"] = tt.name, testPool, templateTag
			vm.cfg["description"] = descCluster + ": another\n" + descVMTemplate + ": " + tt.name + "\n"
		}, nil, v1alpha1.ReasonNameTaken},
		"name-taken": {func(tt *templateTest) { tt.pve.vms[9000].cfg["name"] = tt.name }, nil, v1alpha1.ReasonNameTaken},
		"forbidden": {func(tt *templateTest) {
			tt.pve.downloadErr = &proxmox.APIError{StatusCode: http.StatusForbidden, Message: "Permission check failed (/nodes/pve1, Sys.AccessNetwork)"}
		}, nil, v1alpha1.ReasonBuildFailed},
	} {
		t.Run(name, func(t *testing.T) {
			tt := newTemplateTest(t, "tpl-bad-"+name, tc.spec)
			if tc.change != nil {
				tc.change(tt)
			}
			before := len(tt.built())
			tt.want(tt.pass(3), tc.reason)
			if n := tt.count("CreateVM") + tt.count("DeleteVM"); n != 0 || len(tt.built()) != before {
				t.Errorf("calls = %q", tt.pve.calls)
			}
		})
	}
}

// Templates with other names don't matter, whoever made them, also while Proxmox lists them without one.
func TestTemplatesOfOthers(t *testing.T) {
	tt := newTemplateTest(t, "tpl-others", nil)
	for vmid, of := range map[int]string{9000: "another", 9001: testCluster} {
		vm := tt.pve.vms[vmid]
		vm.cfg["name"], vm.pool, vm.cfg["tags"] = "tpl-else", testPool, templateTag
		vm.cfg["description"] = descCluster + ": " + of + "\n" + descVMTemplate + ": tpl-else\n"
	}
	tt.pve.vms[9000].cfg["tags"], tt.pve.vms[9000].nameless = "", 99
	tt.want(tt.pass(20), v1alpha1.ReasonReady)
}

func TestTemplateValidation(t *testing.T) {
	for name, tc := range map[string]struct {
		mutate func(*v1alpha1.VMTemplate)
		ok     bool
	}{
		"valid":            {func(*v1alpha1.VMTemplate) {}, true},
		"sha512":           {func(v *v1alpha1.VMTemplate) { v.Spec.Image.Checksum = "sha512:" + strings.Repeat("0", 128) }, true},
		"http":             {func(v *v1alpha1.VMTemplate) { v.Spec.Image.URL = "http://images.example.com/a.img" }, false},
		"file":             {func(v *v1alpha1.VMTemplate) { v.Spec.Image.URL = "file:///etc/passwd" }, false},
		"password in URL":  {func(v *v1alpha1.VMTemplate) { v.Spec.Image.URL = "https://u:p@images.example.com/a.img" }, false},
		"no checksum":      {func(v *v1alpha1.VMTemplate) { v.Spec.Image.Checksum = "" }, false},
		"md5":              {func(v *v1alpha1.VMTemplate) { v.Spec.Image.Checksum = "md5:" + strings.Repeat("0", 32) }, false},
		"short checksum":   {func(v *v1alpha1.VMTemplate) { v.Spec.Image.Checksum = "sha256:abc" }, false},
		"options smuggled": {func(v *v1alpha1.VMTemplate) { v.Spec.Storage = "local-lvm:0,backup=0" }, false},
		"long name":        {func(v *v1alpha1.VMTemplate) { v.Name = strings.Repeat("a", 51) }, false},
	} {
		vmt := &v1alpha1.VMTemplate{ObjectMeta: metav1.ObjectMeta{Name: "tpl-valid-" + strings.ReplaceAll(strings.ToLower(name), " ", "-")}, Spec: v1alpha1.VMTemplateSpec{
			Image: v1alpha1.TemplateImage{URL: "https://images.example.com/a.img", Checksum: sumA}, Storage: "local-lvm", ImageStorage: "images",
		}}
		tc.mutate(vmt)
		err := k8sClient.Create(context.Background(), vmt)
		if (err == nil) != tc.ok {
			t.Errorf("%s: err = %v, want ok = %v", name, err, tc.ok)
		}
		if err == nil {
			vmt.Spec.Storage = "other"
			if err := k8sClient.Update(context.Background(), vmt); err == nil {
				t.Errorf("%s: the storage could be changed", name)
			}
			_ = k8sClient.Delete(context.Background(), vmt)
		}
	}
}

// A lock that another task held for too long passes soon. Other failures don't.
func TestTemplateRetry(t *testing.T) {
	for name, tc := range map[string]struct {
		exit string
		wait time.Duration
	}{
		"lock":  {"unable to create VM 122 - cannot import from 'images:import/a.qcow2' - cfs-lock 'storage-images' error: got lock request timeout", lockRetry},
		"space": {"unable to create VM 122 - cannot import from 'images:import/a.qcow2' - no space left on device", buildRetry},
	} {
		t.Run(name, func(t *testing.T) {
			tt := newTemplateTest(t, "tpl-retry-"+name, nil)
			tt.pve.importExit = tc.exit
			vmt := tt.pass(5)
			tt.want(vmt, v1alpha1.ReasonBuildFailed)
			if c := condition(t, vmt.Status.Conditions, "Ready"); !strings.Contains(c.Message, "the next try is "+tc.wait.String()) {
				t.Errorf("message = %q, want %s until the next try", c.Message, tc.wait)
			}
			failed := vmt.Status.Templates[0].Since.Time
			tt.pve.importExit = ""
			tt.now = failed.Add(tc.wait - 10*time.Second)
			tt.want(tt.pass(1), v1alpha1.ReasonBuildFailed)
			if n := tt.count("CreateVMFromImage"); n != 1 {
				t.Errorf("%d imports before the time, want 1", n)
			}
			tt.now = failed.Add(tc.wait + time.Second)
			tt.want(tt.pass(20), v1alpha1.ReasonReady)
			if got := tt.built(); !slices.Equal(got, []string{"tpl-retry-" + name + "@pve1"}) || len(tt.pve.isos) != 0 {
				t.Errorf("templates = %q, %d images; want one template and no image", got, len(tt.pve.isos))
			}
		})
	}
}

// Proxmox lists a new VM without its name for some seconds. Its import may take longer than the
// operator waits for a VM to appear.
func TestTemplateBuiltOnce(t *testing.T) {
	tt := newTemplateTest(t, "tpl-once", nil)
	before := len(tt.pve.vms)
	tt.pve.before = func(call string) {
		if strings.HasPrefix(call, "CreateVMFromImage") {
			tt.now = tt.now.Add(cloneGrace)
		}
	}
	tt.want(tt.pass(20), v1alpha1.ReasonReady)
	if n := tt.count("CreateVMFromImage"); n != 1 || len(tt.pve.vms) != before+1 {
		t.Errorf("%d VMs made, %d in Proxmox; want one more than the %d before", n, len(tt.pve.vms), before)
	}

	// v0.78.1 could leave unfinished VMs behind. A status that was lost brings back all of them.
	first := tt.get().Status.Templates[0].VMID
	for i, ready := range []bool{false, true} {
		v := *tt.pve.vms[int(first)]
		// Higher than the first, which has a high one itself when other tests left many pools.
		v.vmid, v.cfg, v.template = int(first)+1+i, maps.Clone(v.cfg), ready
		if !ready {
			delete(v.cfg, "tags")
			delete(v.cfg, "template")
		}
		tt.pve.vms[v.vmid] = &v
	}
	tt.pass(20)
	tt.now = tt.now.Add(supersededFor)
	vmt := tt.pass(20)
	tt.want(vmt, v1alpha1.ReasonReady)
	if len(vmt.Status.Templates) != 1 || vmt.Status.Templates[0].VMID != first || len(tt.pve.vms) != before+1 {
		t.Errorf("templates = %+v, %d VMs; want only the first", vmt.Status.Templates, len(tt.pve.vms))
	}
}
