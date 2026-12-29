package controller

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"testing"
	"time"

	authorizationv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// The other tests may do everything in the cluster. operatorClient may only do what the chart
// allows the operator with these values, so that a missing permission fails a test.
func operatorClient(t *testing.T, release string, set ...string) client.Client {
	t.Helper()
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("helm is not installed")
	}
	args := []string{"template", release, "../../charts/proxmox-operator", "--namespace", testNamespace,
		"--set", "proxmox.url=https://pve.example.com:8006", "--set", "proxmox.existingSecret=proxmox-credentials"}
	for _, s := range set {
		args = append(args, "--set", s)
	}
	var stderr bytes.Buffer
	cmd := exec.Command("helm", args...)
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("helm template: %v: %s", err, stderr.String())
	}
	account := ""
	dec := yaml.NewYAMLOrJSONDecoder(bytes.NewReader(out), 4096)
	for {
		var obj unstructured.Unstructured
		if err := dec.Decode(&obj); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		switch obj.GetKind() {
		case "ServiceAccount":
			account = obj.GetName()
		case "Role", "ClusterRole", "RoleBinding", "ClusterRoleBinding":
			create(t, &obj)
		}
	}
	cfg := rest.CopyConfig(restConfig)
	cfg.Impersonate = rest.ImpersonationConfig{
		UserName: fmt.Sprintf("system:serviceaccount:%s:%s", testNamespace, account),
		Groups:   []string{"system:serviceaccounts", "system:serviceaccounts:" + testNamespace, "system:authenticated"},
	}
	c, err := client.New(cfg, client.Options{Scheme: k8sClient.Scheme()})
	if err != nil {
		t.Fatal(err)
	}
	// The API server needs a moment until new permissions count.
	may := func(namespace, group, resource, verb string) bool {
		review := &authorizationv1.SelfSubjectAccessReview{Spec: authorizationv1.SelfSubjectAccessReviewSpec{
			ResourceAttributes: &authorizationv1.ResourceAttributes{Namespace: namespace, Group: group, Resource: resource, Verb: verb},
		}}
		if err := c.Create(context.Background(), review); err != nil {
			t.Fatal(err)
		}
		return review.Status.Allowed
	}
	for end := time.Now().Add(20 * time.Second); !may("", "pvekit.dev", "vmnodepools", "update") || !may(testNamespace, "", "secrets", "get"); {
		if time.Now().After(end) {
			t.Fatal("the chart's permissions don't count")
		}
		time.Sleep(50 * time.Millisecond)
	}
	return c
}

// What isn't granted is refused: otherwise the tests with these permissions prove nothing.
func TestOperatorClient(t *testing.T) {
	c := operatorClient(t, "nothing-else")
	if err := c.List(context.Background(), &corev1.SecretList{}); err == nil || !strings.Contains(err.Error(), "forbidden") {
		t.Errorf("listing all Secrets: %v, want it forbidden", err)
	}
	if err := c.Create(context.Background(), &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "permissions"}}); err == nil {
		t.Error("the operator may create namespaces")
	}
}

// Outdated VMs of a pool with a fixed number of VMs are replaced with the chart's defaults.
func TestReplaceWithChartPermissions(t *testing.T) {
	s := startReplacing(t, "replace-rights", 2, nil)
	for _, name := range s.first {
		podOn(t, name, s.name+"-on-"+name, owned("500m", nil))
	}
	c := operatorClient(t, "replace-rights")
	s.r.Client, s.r.Reader, s.r.LabelNodes = c, c, true
	s.change()
	s.until("replaced", s.finished)
	if s.most != 3 || s.fewest < 2 {
		t.Errorf("at most %d VMs, at least %d usable; want 3 and 2", s.most, s.fewest)
	}
}
