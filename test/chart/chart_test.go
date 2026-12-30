// Package chart tests the Helm chart's pod against a real API server: it must pass
// the "restricted" Pod Security Standard with the default and with custom settings.
package chart

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
)

var (
	clientset *kubernetes.Clientset
	config    *rest.Config
)

func TestMain(m *testing.M) {
	if os.Getenv("KUBEBUILDER_ASSETS") == "" {
		fmt.Fprintln(os.Stderr, "KUBEBUILDER_ASSETS is not set: run the tests with `make test`")
		os.Exit(1)
	}
	if _, err := exec.LookPath("helm"); err != nil {
		fmt.Fprintln(os.Stderr, "helm is not installed; skipping the chart tests")
		os.Exit(0)
	}
	env := &envtest.Environment{CRDDirectoryPaths: []string{"../../charts/proxmox-operator/crds"}, ErrorIfCRDPathMissing: true}
	env.ControlPlane.GetAPIServer().Configure().Set("advertise-address", "127.0.0.1")
	cfg, err := env.Start()
	if err != nil {
		fmt.Fprintln(os.Stderr, "starting the test API server:", err)
		os.Exit(1)
	}
	clientset, config = kubernetes.NewForConfigOrDie(cfg), cfg
	code := m.Run()
	_ = env.Stop()
	os.Exit(code)
}

func TestPodMeetsRestrictedPodSecurity(t *testing.T) {
	tests := []struct {
		name    string
		set     []string
		wantErr string
		check   func(*testing.T, corev1.PodSpec)
	}{
		{
			name: "defaults",
			check: func(t *testing.T, spec corev1.PodSpec) {
				sc := spec.SecurityContext
				if *sc.RunAsUser != 65532 || *sc.RunAsGroup != 65532 || *sc.FSGroup != 65532 || !*sc.RunAsNonRoot {
					t.Errorf("pod security context = %+v", sc)
				}
				c := spec.Containers[0].SecurityContext
				if *c.AllowPrivilegeEscalation || *c.Privileged || !*c.ReadOnlyRootFilesystem || !*c.RunAsNonRoot ||
					len(c.Capabilities.Drop) != 1 || c.Capabilities.Drop[0] != "ALL" {
					t.Errorf("container security context = %+v", c)
				}
				if slices.ContainsFunc(spec.Containers[0].Args, func(a string) bool { return strings.HasPrefix(a, "--kubernetes-version") }) {
					t.Errorf("args = %v, want no request to the internet by default", spec.Containers[0].Args)
				}
				if slices.ContainsFunc(spec.Containers[0].Args, func(a string) bool { return strings.HasPrefix(a, "--kubernetes-packages") }) {
					t.Errorf("args = %v, want no package repository by default", spec.Containers[0].Args)
				}
				if slices.ContainsFunc(spec.Containers[0].Args, func(a string) bool { return strings.HasPrefix(a, "--proxy=") }) {
					t.Errorf("args = %v, want no proxy by default", spec.Containers[0].Args)
				}
				if slices.ContainsFunc(spec.Containers[0].Args, func(a string) bool { return strings.HasPrefix(a, "--images=") }) {
					t.Errorf("args = %v, want no mirrors by default", spec.Containers[0].Args)
				}
				if spec.HostNetwork || spec.HostPID || spec.HostIPC || *spec.EnableServiceLinks || !*spec.AutomountServiceAccountToken {
					t.Errorf("host access or token: %+v", spec)
				}
				if len(spec.TopologySpreadConstraints) != 1 || len(spec.Tolerations) != 1 {
					t.Errorf("spread constraints = %+v, tolerations = %+v", spec.TopologySpreadConstraints, spec.Tolerations)
				}
				for _, v := range spec.Volumes {
					if v.HostPath != nil {
						t.Errorf("volume %s is a hostPath", v.Name)
					}
				}
			},
		},
		{
			name: "custom UID and GIDs",
			set: []string{
				"podSecurityContext.runAsUser=1000", "podSecurityContext.runAsGroup=1000",
				"podSecurityContext.fsGroup=1000", "podSecurityContext.supplementalGroups={2000}",
			},
			check: func(t *testing.T, spec corev1.PodSpec) {
				sc := spec.SecurityContext
				if *sc.RunAsUser != 1000 || *sc.RunAsGroup != 1000 || *sc.FSGroup != 1000 || len(sc.SupplementalGroups) != 1 || sc.SupplementalGroups[0] != 2000 {
					t.Errorf("pod security context = %+v", sc)
				}
			},
		},
		{
			name: "IDs left to the platform",
			set:  []string{"podSecurityContext.runAsUser=null", "podSecurityContext.runAsGroup=null", "podSecurityContext.fsGroup=null"},
			check: func(t *testing.T, spec corev1.PodSpec) {
				if sc := spec.SecurityContext; sc.RunAsUser != nil || sc.RunAsGroup != nil || sc.FSGroup != nil || !*sc.RunAsNonRoot {
					t.Errorf("pod security context = %+v, want no IDs and runAsNonRoot", sc)
				}
			},
		},
		{
			name: "another package repository",
			set:  []string{"hostConfigs.kubernetesPackages.url=https://mirror.example.com/{minor}/deb", "hostConfigs.kubernetesPackages.key=one\ntwo"},
			check: func(t *testing.T, spec corev1.PodSpec) {
				if want := `--kubernetes-packages={"key":"one\ntwo","url":"https://mirror.example.com/{minor}/deb"}`; !slices.Contains(spec.Containers[0].Args, want) {
					t.Errorf("args = %v, want %s", spec.Containers[0].Args, want)
				}
			},
		},
		{
			name: "a proxy for the hosts",
			set:  []string{"hostConfigs.proxy.url=http://proxy.example.com:3128", "hostConfigs.proxy.noProxy={.example.com}", "hostConfigs.proxy.loginSecretName=login"},
			check: func(t *testing.T, spec corev1.PodSpec) {
				if want := `--proxy={"loginSecretRef":{"name":"login"},"noProxy":[".example.com"],"url":"http://proxy.example.com:3128"}`; !slices.Contains(spec.Containers[0].Args, want) {
					t.Errorf("args = %v, want %s", spec.Containers[0].Args, want)
				}
			},
		},
		{
			name: "mirrors for images",
			set:  []string{"hostConfigs.images.pause=a/pause:1", "hostConfigs.images.mirrors[0].registry=*", "hostConfigs.images.mirrors[0].url=https://mirror.example.com"},
			check: func(t *testing.T, spec corev1.PodSpec) {
				if want := `--images={"mirrors":[{"registry":"*","url":"https://mirror.example.com"}],"pause":"a/pause:1"}`; !slices.Contains(spec.Containers[0].Args, want) {
					t.Errorf("args = %v, want %s", spec.Containers[0].Args, want)
				}
			},
		},
		{
			name: "one replica",
			set:  []string{"replicaCount=1"},
			check: func(t *testing.T, spec corev1.PodSpec) {
				if len(spec.TopologySpreadConstraints) != 0 {
					t.Errorf("spread constraints = %+v", spec.TopologySpreadConstraints)
				}
			},
		},
		{
			name: "notifications",
			set:  []string{"notifications.enabled=true", "notifications.existingSecret=webhook"},
			check: func(t *testing.T, spec corev1.PodSpec) {
				c := spec.Containers[0]
				if !slices.Contains(c.Args, "--own-secrets=proxmox-credentials,webhook") || !slices.Contains(c.Args, "--notifications-events=failures") {
					t.Errorf("args = %v", c.Args)
				}
				if !slices.ContainsFunc(c.Env, func(e corev1.EnvVar) bool {
					return e.Name == "NOTIFICATIONS_WEBHOOK_URL" && e.ValueFrom.SecretKeyRef.Name == "webhook" && e.ValueFrom.SecretKeyRef.Key == "webhookURL"
				}) {
					t.Errorf("env = %+v", c.Env)
				}
			},
		},
		{
			name: "notifications in Slack",
			set:  []string{"notifications.enabled=true", "notifications.type=slack", "notifications.existingSecret=webhook"},
			check: func(t *testing.T, spec corev1.PodSpec) {
				if args := spec.Containers[0].Args; !slices.Contains(args, "--notifications-type=slack") {
					t.Errorf("args = %v", args)
				}
			},
		},
		{
			name: "several webhooks",
			set: []string{"notifications.enabled=true", "notifications.existingSecret=first",
				"notifications.webhooks[0].name=all", "notifications.webhooks[0].existingSecret=second", "notifications.webhooks[0].events=all",
				"notifications.webhooks[1].name=own", "notifications.webhooks[1].existingSecret=third", "notifications.webhooks[1].type=json"},
			check: func(t *testing.T, spec corev1.PodSpec) {
				c := spec.Containers[0]
				if !slices.Contains(c.Args, "--own-secrets=proxmox-credentials,first,second,third") ||
					!slices.Contains(c.Args, `--notifications-webhooks=[{"events":"all","name":"all"},{"name":"own","type":"json"}]`) {
					t.Errorf("args = %v", c.Args)
				}
				for name, secret := range map[string]string{"NOTIFICATIONS_WEBHOOK_URL": "first", "NOTIFICATIONS_WEBHOOK_URL_0": "second", "NOTIFICATIONS_WEBHOOK_URL_1": "third"} {
					if !slices.ContainsFunc(c.Env, func(e corev1.EnvVar) bool {
						return e.Name == name && e.ValueFrom != nil && e.ValueFrom.SecretKeyRef.Name == secret
					}) {
						t.Errorf("%s isn't from %s: %+v", name, secret, c.Env)
					}
				}
			},
		},
		{
			name: "only a list of webhooks",
			set:  []string{"notifications.enabled=true", "notifications.webhooks[0].name=all", "notifications.webhooks[0].existingSecret=second"},
			check: func(t *testing.T, spec corev1.PodSpec) {
				if slices.ContainsFunc(spec.Containers[0].Env, func(e corev1.EnvVar) bool { return e.Name == "NOTIFICATIONS_WEBHOOK_URL" }) {
					t.Errorf("env = %+v", spec.Containers[0].Env)
				}
			},
		},
		{
			name: "looking for Kubernetes versions",
			set:  []string{"kubernetesVersions.check=true", "kubernetesVersions.interval=12h"},
			check: func(t *testing.T, spec corev1.PodSpec) {
				if args := spec.Containers[0].Args; !slices.Contains(args, "--kubernetes-version-check-interval=12h") {
					t.Errorf("args = %v", args)
				}
			},
		},
		{
			// Proves the namespace really enforces the standard.
			name:    "privilege escalation is refused",
			set:     []string{"securityContext.allowPrivilegeEscalation=true"},
			wantErr: "allowPrivilegeEscalation != false",
		},
	}
	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ns := fmt.Sprintf("restricted-%d", i)
			spec := renderPodSpec(t, ns, tt.set...)
			if tt.check != nil {
				tt.check(t, spec)
			}
			err := createInRestrictedNamespace(t, ns, spec)
			switch {
			case tt.wantErr == "" && err != nil:
				t.Fatalf("the pod was refused: %v", err)
			case tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)):
				t.Fatalf("create error = %v, want one containing %q", err, tt.wantErr)
			}
		})
	}
}

// TestSignInPods checks the pods of the web page and of Dex, and that both read the Secret
// that the user creates.
func TestSignInPods(t *testing.T) {
	const ns = "sign-in"
	pods, secrets := map[string]corev1.PodSpec{}, map[string]bool{}
	dec := yaml.NewYAMLOrJSONDecoder(bytes.NewReader(render(t, ns, "-f", "sign-in.yaml")), 4096)
	for {
		var o struct {
			Kind     string            `json:"kind"`
			Metadata metav1.ObjectMeta `json:"metadata"`
			Spec     struct {
				Template corev1.PodTemplateSpec `json:"template"`
			} `json:"spec"`
		}
		if err := dec.Decode(&o); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		switch o.Kind {
		case "Deployment":
			pods[o.Metadata.Name] = o.Spec.Template.Spec
		case "Secret":
			secrets[o.Metadata.Name] = true
		}
	}
	dex, ok := pods["proxmox-operator-dex"]
	page, ok2 := pods["proxmox-operator-ui"]
	if !ok || !ok2 || len(pods) != 3 {
		t.Fatalf("%d Deployments, want the operator, the page and Dex: %v", len(pods), pods)
	}
	if page.ServiceAccountName != "proxmox-operator-ui" {
		t.Errorf("the page runs as %q, want a ServiceAccount of its own", page.ServiceAccountName)
	}
	if out := render(t, ns, "-f", "sign-in.yaml", "--set", "ui.operatorResources=false"); !bytes.Contains(out, []byte("automountServiceAccountToken: false")) || bytes.Contains(out, []byte("serviceAccountName: proxmox-operator-ui")) {
		t.Error("without operatorResources, the page still gets into Kubernetes")
	}
	users := dex.Containers[0].EnvFrom[1].SecretRef.Name
	if secrets[users] {
		t.Errorf("the chart creates the Secret %s, which is the user's", users)
	}
	if !slices.ContainsFunc(page.Containers[0].Env, func(e corev1.EnvVar) bool {
		return e.Name == "OIDC_CLIENT_SECRET" && e.ValueFrom.SecretKeyRef.Name == users
	}) {
		t.Errorf("the page doesn't read the client's secret from %s", users)
	}
	if !slices.Contains(page.Containers[0].Args, "--dex-address=http://proxmox-operator-dex:5556") {
		t.Errorf("args = %v", page.Containers[0].Args)
	}
	for name, spec := range map[string]corev1.PodSpec{ns + "-page": page, ns + "-dex": dex} {
		if err := createInRestrictedNamespace(t, name, spec); err != nil {
			t.Errorf("%s was refused: %v", name, err)
		}
	}
	if out := render(t, ns); bytes.Contains(bytes.ToLower(out), []byte("dex")) || bytes.Contains(out, []byte("operator-ui")) {
		t.Error("by default, something of the web page or Dex is deployed")
	}
}

// renderPodSpec renders the chart and returns its Deployment's pod spec.
func renderPodSpec(t *testing.T, namespace string, set ...string) corev1.PodSpec {
	t.Helper()
	var args []string
	for _, s := range set {
		args = append(args, "--set", s)
	}
	dec := yaml.NewYAMLOrJSONDecoder(bytes.NewReader(render(t, namespace, args...)), 4096)
	for {
		var d appsv1.Deployment
		if err := dec.Decode(&d); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		if d.Kind == "Deployment" {
			return d.Spec.Template.Spec
		}
	}
	t.Fatal("the chart rendered no Deployment")
	return corev1.PodSpec{}
}

// render returns what the chart renders with the smallest configuration and more arguments.
func render(t *testing.T, namespace string, more ...string) []byte {
	t.Helper()
	args := append([]string{"template", "proxmox-operator", "../../charts/proxmox-operator", "--namespace", namespace,
		"--set", "proxmox.url=https://pve.example.com:8006", "--set", "proxmox.existingSecret=proxmox-credentials"}, more...)
	var stderr bytes.Buffer
	cmd := exec.Command("helm", args...)
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("helm template: %v: %s", err, stderr.String())
	}
	return out
}

// createInRestrictedNamespace creates the pod in a namespace that enforces the
// restricted Pod Security Standard.
func createInRestrictedNamespace(t *testing.T, namespace string, spec corev1.PodSpec) error {
	t.Helper()
	ctx := context.Background()
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: namespace, Labels: map[string]string{
		"pod-security.kubernetes.io/enforce":         "restricted",
		"pod-security.kubernetes.io/enforce-version": "latest",
	}}}
	if _, err := clientset.CoreV1().Namespaces().Create(ctx, ns, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	account := spec.ServiceAccountName
	if account == "" {
		account = "default" // nothing creates it in the test's API server
	}
	sa := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: account}}
	if _, err := clientset.CoreV1().ServiceAccounts(namespace).Create(ctx, sa, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "operator"}, Spec: spec}
	_, err := clientset.CoreV1().Pods(namespace).Create(ctx, pod, metav1.CreateOptions{DryRun: []string{metav1.DryRunAll}})
	return err
}
