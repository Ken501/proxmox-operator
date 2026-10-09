package controller

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

// k8sClient talks to the API server envtest starts, with the operator's CRDs
// installed.
var k8sClient client.Client

func TestMain(m *testing.M) {
	if os.Getenv("KUBEBUILDER_ASSETS") == "" {
		fmt.Fprintln(os.Stderr, "KUBEBUILDER_ASSETS is not set: run the tests with `make test`, which downloads the API server they need")
		os.Exit(1)
	}
	testEnv := &envtest.Environment{
		CRDDirectoryPaths:     []string{filepath.Join("..", "..", "charts", "proxmox-operator", "crds")},
		ErrorIfCRDPathMissing: true,
	}
	// Machines without a default route (containers, sandboxes) can't guess it.
	testEnv.ControlPlane.GetAPIServer().Configure().Set("advertise-address", "127.0.0.1")
	cfg, err := testEnv.Start()
	if err != nil {
		fmt.Fprintln(os.Stderr, "starting the test API server:", err)
		os.Exit(1)
	}
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		panic(err)
	}
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		panic(err)
	}
	k8sClient, err = client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		panic(err)
	}

	code := m.Run()
	if err := testEnv.Stop(); err != nil {
		fmt.Fprintln(os.Stderr, "stopping the test API server:", err)
	}
	os.Exit(code)
}

// fakeProxmox serves fixed cluster resources and storages.
type fakeProxmox struct {
	resources map[proxmox.ResourceType][]proxmox.Resource
	storages  []proxmox.Storage
	err       error
}

func (f *fakeProxmox) Resources(_ context.Context, typ proxmox.ResourceType) ([]proxmox.Resource, error) {
	return f.resources[typ], f.err
}

func (f *fakeProxmox) Storages(context.Context) ([]proxmox.Storage, error) {
	return f.storages, f.err
}

// newFakeProxmox returns a three-node cluster with a template named ubuntu-24.04 on
// pve1 and pve2, and the storages local (iso) and local-lvm (images).
func newFakeProxmox() *fakeProxmox {
	return &fakeProxmox{
		resources: map[proxmox.ResourceType][]proxmox.Resource{
			proxmox.ResourceVM: {
				{ID: "qemu/9001", Type: "qemu", Node: "pve2", VMID: 9001, Name: "ubuntu-24.04", Template: 1},
				{ID: "qemu/9000", Type: "qemu", Node: "pve1", VMID: 9000, Name: "ubuntu-24.04", Template: 1},
				{ID: "qemu/100", Type: "qemu", Node: "pve1", VMID: 100, Name: "ubuntu-24.04"},
				{ID: "lxc/101", Type: "lxc", Node: "pve3", VMID: 101, Name: "other"},
			},
			proxmox.ResourceNode: {
				{ID: "node/pve1", Type: "node", Node: "pve1"},
				{ID: "node/pve2", Type: "node", Node: "pve2"},
				{ID: "node/pve3", Type: "node", Node: "pve3"},
			},
		},
		storages: []proxmox.Storage{
			{Storage: "local", Type: "dir", Content: "iso,vztmpl,backup"},
			{Storage: "local-lvm", Type: "lvmthin", Content: "images,rootdir"},
		},
	}
}

var errProxmoxDown = errors.New("connection refused")

func reconcileOnce(t *testing.T, r interface {
	Reconcile(context.Context, ctrl.Request) (ctrl.Result, error)
}, name string) error {
	t.Helper()
	_, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: name}})
	return err
}

// condition returns the condition of type typ, failing the test when it's missing.
func condition(t *testing.T, conds []metav1.Condition, typ string) metav1.Condition {
	t.Helper()
	c := meta.FindStatusCondition(conds, typ)
	if c == nil {
		t.Fatalf("condition %s is missing; conditions: %+v", typ, conds)
	}
	return *c
}

func create(t *testing.T, obj client.Object) {
	t.Helper()
	if err := k8sClient.Create(context.Background(), obj); err != nil {
		t.Fatalf("creating %s: %v", obj.GetName(), err)
	}
	t.Cleanup(func() { _ = k8sClient.Delete(context.Background(), obj) })
}

func ptr[T any](v T) *T { return &v }
