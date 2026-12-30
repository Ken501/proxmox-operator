package chart

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// The page's pod must not be able to do more than its actions need, whatever happens to it:
// whoever may change a HostConfig's playbooks is root on its hosts.
func TestActionsMayOnlySetTheirAnnotations(t *testing.T) {
	const ns = "actions"
	ctx := t.Context()
	admin, err := client.New(config, client.Options{})
	if err != nil {
		t.Fatal(err)
	}
	create := func(o client.Object) {
		t.Helper()
		if err := admin.Create(ctx, o); err != nil {
			t.Fatalf("%s %s: %v", o.GetObjectKind().GroupVersionKind().Kind, o.GetName(), err)
		}
	}
	create(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}})
	// The chart's rights and policy, as they are.
	created := 0
	dec := yaml.NewYAMLOrJSONDecoder(bytes.NewReader(render(t, ns, "-f", "sign-in.yaml", "--set", "ui.actions.groups={operators}")), 4096)
	for {
		var o unstructured.Unstructured
		if err := dec.Decode(&o.Object); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(o.GetName(), "proxmox-operator-ui") && slices.Contains([]string{"ServiceAccount", "ClusterRole", "ClusterRoleBinding", "Role", "RoleBinding",
			"ValidatingAdmissionPolicy", "ValidatingAdmissionPolicyBinding"}, o.GetKind()) {
			create(&o)
			created++
		}
	}
	if created != 7 {
		t.Fatalf("%d objects for the page's rights, want 7", created)
	}
	object := func(kind, name string, spec map[string]any) *unstructured.Unstructured {
		o := &unstructured.Unstructured{Object: map[string]any{"spec": spec}}
		o.SetAPIVersion("pvekit.dev/v1alpha1")
		o.SetKind(kind)
		o.SetName(name)
		return o
	}
	pool := object("VMNodePool", "workers", map[string]any{"replicas": int64(1), "cloudInitConfigRef": map[string]any{"name": "ubuntu"}, "vm": map[string]any{"cores": int64(2), "memory": "4Gi"}})
	hosts := object("HostConfig", "base", map[string]any{"vmNodePoolRef": map[string]any{"name": "workers"}, "ssh": map[string]any{"user": "ubuntu", "privateKeySecretRef": map[string]any{"name": "key", "key": "id"}},
		"playbooks": []any{map[string]any{"name": "a", "inline": "- hosts: all"}}})
	for _, o := range []*unstructured.Unstructured{pool, hosts} {
		o.SetAnnotations(map[string]string{"example.com/mine": "1"})
		o.SetLabels(map[string]string{"team": "a"})
		create(o)
	}

	as := rest.CopyConfig(config)
	as.Impersonate = rest.ImpersonationConfig{UserName: "system:serviceaccount:" + ns + ":proxmox-operator-ui",
		Groups: []string{"system:serviceaccounts", "system:serviceaccounts:" + ns, "system:authenticated"}}
	page, err := client.New(as, client.Options{})
	if err != nil {
		t.Fatal(err)
	}
	patch := func(o *unstructured.Unstructured, body string) error {
		return page.Patch(ctx, o.DeepCopy(), client.RawPatch(types.MergePatchType, []byte(body)))
	}
	// The API server needs a moment to pick up a new policy.
	const forbidden = `{"metadata":{"annotations":{"example.com/probe":"1"}}}`
	for end := time.Now().Add(30 * time.Second); patch(pool, forbidden) == nil; time.Sleep(200 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the policy doesn't work")
		}
	}

	for name, tt := range map[string]struct {
		on   *unstructured.Unstructured
		body string
		why  string // empty when it is allowed
	}{
		"replace a VM":                       {pool, `{"metadata":{"annotations":{"pvekit.dev/replace":"workers-a"}}}`, ""},
		"take that back":                     {pool, `{"metadata":{"annotations":{"pvekit.dev/replace":null}}}`, ""},
		"run a HostConfig again":             {hosts, `{"metadata":{"annotations":{"pvekit.dev/rerun":"1"}}}`, ""},
		"change a pool's size":               {pool, `{"spec":{"replicas":9}}`, "may not change the spec"},
		"change a playbook":                  {hosts, `{"spec":{"playbooks":[{"name":"a","inline":"- hosts: localhost"}]}}`, "may not change the spec"},
		"both at once":                       {hosts, `{"metadata":{"annotations":{"pvekit.dev/rerun":"2"}},"spec":{"playbooks":[{"name":"a","inline":"- hosts: localhost"}]}}`, "may not change the spec"},
		"pause a pool":                       {pool, `{"metadata":{"annotations":{"pvekit.dev/paused":"true"}}}`, "only change the annotation pvekit.dev/replace"},
		"change another annotation":          {pool, `{"metadata":{"annotations":{"example.com/mine":"2"}}}`, "only change the annotation"},
		"remove another annotation":          {pool, `{"metadata":{"annotations":{"example.com/mine":null}}}`, "only change the annotation"},
		"remove all annotations":             {hosts, `{"metadata":{"annotations":null}}`, "only change the annotation"},
		"the pool's annotation on the other": {hosts, `{"metadata":{"annotations":{"pvekit.dev/replace":"x"}}}`, "only change the annotation pvekit.dev/rerun"},
		"change a label":                     {pool, `{"metadata":{"labels":{"team":"b"}}}`, "may not change labels"},
		"remove the labels":                  {pool, `{"metadata":{"labels":null}}`, "may not change labels"},
		"add a finalizer":                    {pool, `{"metadata":{"finalizers":["example.com/stay"]}}`, "may not change labels"},
		"add an owner":                       {pool, `{"metadata":{"ownerReferences":[{"apiVersion":"v1","kind":"Node","name":"x","uid":"1"}]}}`, "may not change labels"},
	} {
		err := patch(tt.on, tt.body)
		if tt.why == "" && err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if tt.why != "" && (err == nil || !strings.Contains(err.Error(), tt.why)) {
			t.Errorf("%s: %v, want it refused: %s", name, err, tt.why)
		}
	}

	refused := func(what string, err error) {
		t.Helper()
		if !apierrors.IsForbidden(err) {
			t.Errorf("%s: %v, want it forbidden", what, err)
		}
	}
	refused("delete a pool", page.Delete(ctx, pool.DeepCopy()))
	refused("create a HostConfig", page.Create(ctx, object("HostConfig", "mine", hosts.Object["spec"].(map[string]any))))
	// With a valid spec, so that nothing but the rights can refuse it.
	mine, err := json.Marshal(object("HostConfig", "mine", hosts.Object["spec"].(map[string]any)))
	if err != nil {
		t.Fatal(err)
	}
	refused("create one with apply", page.Patch(ctx, object("HostConfig", "mine", nil), client.RawPatch(types.ApplyPatchType, mine), client.FieldOwner("x")))
	refused("change a status", page.Status().Patch(ctx, pool.DeepCopy(), client.RawPatch(types.MergePatchType, []byte(`{"status":{"readyReplicas":5}}`))))
	refused("list Secrets", page.List(ctx, &corev1.SecretList{}, client.InNamespace(ns)))
	refused("change a node", page.Patch(ctx, &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "x"}}, client.RawPatch(types.MergePatchType, []byte(`{"spec":{"unschedulable":true}}`))))

	// The events, and everyone else, aren't affected.
	at := metav1.Now()
	if err := page.Create(ctx, &corev1.Event{ObjectMeta: metav1.ObjectMeta{GenerateName: "web-page-", Namespace: "default"}, FirstTimestamp: at, LastTimestamp: at,
		InvolvedObject: corev1.ObjectReference{APIVersion: "pvekit.dev/v1alpha1", Kind: "VMNodePool", Name: "workers"}, Reason: "ReplaceRequested", Message: "x"}); err != nil {
		t.Errorf("record an event: %v", err)
	}
	if err := admin.Patch(context.WithoutCancel(ctx), pool.DeepCopy(), client.RawPatch(types.MergePatchType, []byte(`{"spec":{"replicas":2},"metadata":{"labels":{"team":"b"}}}`))); err != nil {
		t.Errorf("someone else changes a pool: %v", err)
	}
}

// Starting and stopping guests needs a token of its own, so that the page's other one only reads.
func TestActionsToken(t *testing.T) {
	base := []string{"template", "x", "../../charts/proxmox-operator", "-f", "sign-in.yaml"}
	for name, tt := range map[string]struct {
		set  []string
		want string
	}{
		"its own":            {[]string{"ui.actions.groups={a}", "ui.actions.existingSecret=power"}, "PROXMOX_ACTIONS_TOKEN_SECRET"},
		"only guests":        {[]string{"ui.actions.groups={a}", "ui.actions.existingSecret=power", "ui.operatorResources=false"}, "PROXMOX_ACTIONS_TOKEN_SECRET"},
		"the page's":         {[]string{"ui.actions.groups={a}", "ui.actions.existingSecret=proxmox-ui"}, "must be a Secret of its own"},
		"the operator's":     {[]string{"ui.actions.groups={a}", "ui.actions.existingSecret=proxmox-credentials"}, "must be a Secret of its own"},
		"for nobody":         {[]string{"ui.actions.existingSecret=power"}, "needs ui.actions.groups"},
		"nothing to do":      {[]string{"ui.actions.groups={a}", "ui.operatorResources=false"}, "there are no actions"},
		"without signing in": {[]string{"ui.actions.groups={a}", "ui.actions.existingSecret=power", "ui.signIn.enabled=false", "dex.enabled=false", "ui.ingress.enabled=false"}, "ui.actions needs ui.signIn"},
	} {
		args := slices.Clone(base)
		for _, s := range tt.set {
			args = append(args, "--set", s)
		}
		if out, _ := exec.Command("helm", args...).CombinedOutput(); !strings.Contains(string(out), tt.want) {
			t.Errorf("%s: want %q in\n%.600s", name, tt.want, out)
		}
	}
}

// By default, the page can't change anything.
func TestNoActionsByDefault(t *testing.T) {
	out := string(render(t, "no-actions", "-f", "sign-in.yaml"))
	i := strings.Index(out, "kind: ClusterRole\nmetadata:\n  name: proxmox-operator-ui")
	if i < 0 || strings.Contains(out[i:], `"patch"`) || strings.Contains(out, "ValidatingAdmissionPolicy") || strings.Contains(out, "--action-groups") {
		t.Error("the page may change something without ui.actions.groups")
	}
}
