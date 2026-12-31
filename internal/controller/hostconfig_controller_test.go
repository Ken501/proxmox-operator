package controller

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"math/big"
	"strings"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/ansible"
)

const testNamespace = "default"

func hostConfigReconciler() *HostConfigReconciler {
	return &HostConfigReconciler{
		Client: k8sClient, Reader: k8sClient, Namespace: testNamespace, Image: "ansible:test",
		ServerVersion: func() (string, error) { return "v1.36.1+test", nil },
		ResyncPeriod:  5 * time.Minute,
	}
}

// No field of a HostConfig can name a Secret that the operator itself runs with.
func TestHostConfigOwnSecrets(t *testing.T) {
	const own = "proxmox-token"
	for name, mutate := range map[string]func(*v1alpha1.HostConfigSpec){
		"own-key": func(s *v1alpha1.HostConfigSpec) {
			s.SSH.PrivateKeySecretRef = v1alpha1.SSHKeyReference{Name: own, Key: "tokenSecret"}
		},
		"own-variables": func(s *v1alpha1.HostConfigSpec) {
			s.VariablesSecretRef = &v1alpha1.KeyReference{Name: own, Key: "tokenSecret"}
		},
		"own-file": func(s *v1alpha1.HostConfigSpec) {
			s.Files = []v1alpha1.HostFile{{Path: "/tmp/x", SecretRef: &v1alpha1.KeyReference{Name: own, Key: "tokenSecret"}}}
		},
		"own-hash-key": func(s *v1alpha1.HostConfigSpec) {
			s.VariablesSecretRef = &v1alpha1.KeyReference{Name: hashKeySecret, Key: hashKeyField}
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := hostConfigReconciler()
			r.OwnSecrets = []string{"webhook", own}
			create(t, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: testNamespace, Name: own}, StringData: map[string]string{"tokenSecret": "x"}})
			hc := newHostConfig(name, mutate)
			if hc.Spec.SSH.PrivateKeySecretRef.Name != own {
				createSSHSecret(t, hc)
			}
			create(t, hc)
			got := runHostConfig(t, r, name)
			if c := condition(t, got.Status.Conditions, "Ready"); c.Reason != v1alpha1.ReasonSecretNotAllowed || got.Status.CurrentRun != nil {
				t.Errorf("Ready = %s: %s, run %v; want %s and no run", c.Reason, c.Message, got.Status.CurrentRun, v1alpha1.ReasonSecretNotAllowed)
			}
		})
	}
}

func newHostConfig(name string, mutate func(*v1alpha1.HostConfigSpec)) *v1alpha1.HostConfig {
	hc := &v1alpha1.HostConfig{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: v1alpha1.HostConfigSpec{
			Hosts:     []v1alpha1.Host{{Name: "a", Address: "192.0.2.1"}, {Name: "b", Address: "192.0.2.2"}},
			SSH:       v1alpha1.SSHSpec{User: "ubuntu", PrivateKeySecretRef: v1alpha1.SSHKeyReference{Name: name + "-ssh"}},
			Playbooks: []v1alpha1.Playbook{{Inline: "- hosts: all\n  tasks: []\n"}},
		},
	}
	if mutate != nil {
		mutate(&hc.Spec)
	}
	return hc
}

func createSSHSecret(t *testing.T, hc *v1alpha1.HostConfig) {
	t.Helper()
	create(t, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: testNamespace, Name: hc.Name + "-ssh"},
		StringData: map[string]string{"ssh-privatekey": "key"},
	})
}

func getHostConfig(t *testing.T, name string) *v1alpha1.HostConfig {
	t.Helper()
	var hc v1alpha1.HostConfig
	if err := k8sClient.Get(context.Background(), types.NamespacedName{Name: name}, &hc); err != nil {
		t.Fatal(err)
	}
	return &hc
}

func runHostConfig(t *testing.T, r *HostConfigReconciler, name string) *v1alpha1.HostConfig {
	t.Helper()
	if err := reconcileOnce(t, r, name); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	return getHostConfig(t, name)
}

// finishJob ends a Job as the Job controller would, with a pod that left message.
func finishJob(t *testing.T, name, message string, ok bool) {
	t.Helper()
	ctx := context.Background()
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: testNamespace, Name: name + "-pod", Labels: map[string]string{batchv1.JobNameLabel: name}},
		Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "ansible", Image: "x"}}},
	}
	create(t, pod)
	pod.Status.ContainerStatuses = []corev1.ContainerStatus{{
		Name: "ansible", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Message: message}},
	}}
	if err := k8sClient.Status().Update(ctx, pod); err != nil {
		t.Fatal(err)
	}
	var job batchv1.Job
	if err := k8sClient.Get(ctx, types.NamespacedName{Namespace: testNamespace, Name: name}, &job); err != nil {
		t.Fatal(err)
	}
	now := metav1.Now()
	job.Status.StartTime = &now
	if ok {
		job.Status.CompletionTime = &now
		job.Status.Succeeded = 1
		job.Status.Conditions = []batchv1.JobCondition{
			{Type: batchv1.JobSuccessCriteriaMet, Status: corev1.ConditionTrue},
			{Type: batchv1.JobComplete, Status: corev1.ConditionTrue},
		}
	} else {
		job.Status.Failed = 1
		job.Status.Conditions = []batchv1.JobCondition{
			{Type: batchv1.JobFailureTarget, Status: corev1.ConditionTrue, Reason: "BackoffLimitExceeded"},
			{Type: batchv1.JobFailed, Status: corev1.ConditionTrue, Reason: "BackoffLimitExceeded"},
		}
	}
	if err := k8sClient.Status().Update(ctx, &job); err != nil {
		t.Fatalf("finishing Job %s: %v", name, err)
	}
}

func hostStates(hc *v1alpha1.HostConfig) string {
	var out []string
	for _, h := range hc.Status.Hosts {
		out = append(out, h.Name+"="+string(h.State))
	}
	return strings.Join(out, " ")
}

func secretExists(t *testing.T, namespace, name string) bool {
	t.Helper()
	err := k8sClient.Get(context.Background(), types.NamespacedName{Namespace: namespace, Name: name}, &corev1.Secret{})
	if err != nil && !apierrors.IsNotFound(err) {
		t.Fatal(err)
	}
	return err == nil
}

func TestHostConfigLifecycle(t *testing.T) {
	r := hostConfigReconciler()
	hc := newHostConfig("life", nil)
	create(t, hc)

	// Without its key, nothing runs.
	got := runHostConfig(t, r, "life")
	if c := condition(t, got.Status.Conditions, "Ready"); c.Reason != v1alpha1.ReasonSecretNotFound {
		t.Fatalf("condition = %+v", c)
	}
	createSSHSecret(t, hc)

	got = runHostConfig(t, r, "life")
	if hostStates(got) != "a=Running b=Running" || got.Status.CurrentRun == nil || got.Status.CurrentRun.JobName != "hostconfig-life-1" {
		t.Fatalf("status = %+v", got.Status)
	}
	if !secretExists(t, testNamespace, "hostconfig-life-1") {
		t.Fatal("the run's files are missing")
	}
	// A second pass doesn't start another run.
	if got = runHostConfig(t, r, "life"); got.Status.Runs != 1 {
		t.Fatalf("runs = %d", got.Status.Runs)
	}

	if c := condition(t, got.Status.Conditions, "Ready"); !strings.Contains(c.Message, "hasn't started yet: it has no pod yet") {
		t.Errorf("message without a pod = %q", c.Message)
	}

	// b fails: a is done, b waits before it's retried.
	finishJob(t, "hostconfig-life-1", "a ok\nb unreachable\n", false)
	got = runHostConfig(t, r, "life")
	if hostStates(got) != "a=Configured b=Failed" || got.Status.Summary != "1/2" || got.Status.CurrentRun != nil {
		t.Fatalf("status = %+v", got.Status)
	}
	if !strings.Contains(got.Status.Hosts[1].Message, "SSH") {
		t.Errorf("message = %q", got.Status.Hosts[1].Message)
	}
	if c := condition(t, got.Status.Conditions, "Ready"); c.Reason != v1alpha1.ReasonHostFailed {
		t.Errorf("condition = %+v", c)
	}
	if secretExists(t, testNamespace, "hostconfig-life-1") {
		t.Error("the run's files were kept")
	}

	// After the wait only b runs again.
	r.Now = func() time.Time { return time.Now().Add(hostRetry + time.Second) }
	got = runHostConfig(t, r, "life")
	if run := got.Status.CurrentRun; run == nil || run.JobName != "hostconfig-life-2" || strings.Join(run.Hosts, ",") != "b" {
		t.Fatalf("run = %+v", run)
	}
	finishJob(t, "hostconfig-life-2", "b ok\n", true)
	got = runHostConfig(t, r, "life")
	if c := condition(t, got.Status.Conditions, "Ready"); c.Status != metav1.ConditionTrue || got.Status.Summary != "2/2" {
		t.Fatalf("status = %+v", got.Status)
	}

	// A listed host at another address may be another machine.
	got.Spec.Hosts[1].Address = "192.0.2.3"
	if err := k8sClient.Update(context.Background(), got); err != nil {
		t.Fatal(err)
	}
	got = runHostConfig(t, r, "life")
	if run := got.Status.CurrentRun; run == nil || strings.Join(run.Hosts, ",") != "b" {
		t.Fatalf("run = %+v", run)
	}
	finishJob(t, "hostconfig-life-3", "b failed Install a package\n", false)
	got = runHostConfig(t, r, "life")
	if m := got.Status.Hosts[1].Message; !strings.Contains(m, `the task "Install a package" failed; see: kubectl`) {
		t.Errorf("message = %q, want the task that failed", m)
	}

	// Another playbook configures every host again.
	got.Spec.Playbooks[0].Inline = "- hosts: all\n  tasks: [{debug: {}}]\n"
	if err := k8sClient.Update(context.Background(), got); err != nil {
		t.Fatal(err)
	}
	got = runHostConfig(t, r, "life")
	if run := got.Status.CurrentRun; run == nil || strings.Join(run.Hosts, ",") != "a,b" {
		t.Fatalf("run = %+v", run)
	}

	// Another machine answers for b.
	finishJob(t, "hostconfig-life-4", "a ok\nb failed "+ansible.HostKeyTask+"\n", false)
	got = runHostConfig(t, r, "life")
	if m := got.Status.Hosts[1].Message; hostStates(got) != "a=Configured b=Failed" || !strings.Contains(m, "its SSH host key isn't a known one") || !strings.Contains(m, "logs job/hostconfig-life-4") {
		t.Errorf("states = %s, message = %q, want b refused for its key", hostStates(got), m)
	}
}

func TestHostConfigImage(t *testing.T) {
	const own = "example.com/ansible/network:1"
	r := hostConfigReconciler()
	hc := newHostConfig("own-image", func(s *v1alpha1.HostConfigSpec) { s.Job = &v1alpha1.JobSpec{Image: own} })
	createSSHSecret(t, hc)
	create(t, hc)
	refused := func(when string) {
		t.Helper()
		got := runHostConfig(t, r, hc.Name)
		if c := condition(t, got.Status.Conditions, "Ready"); c.Reason != v1alpha1.ReasonImageNotAllowed || !strings.Contains(c.Message, own) || got.Status.CurrentRun != nil {
			t.Fatalf("%s: Ready = %s: %s, run %v; want %s and no run", when, c.Reason, c.Message, got.Status.CurrentRun, v1alpha1.ReasonImageNotAllowed)
		}
	}
	image := func(job string) string {
		t.Helper()
		var j batchv1.Job
		if err := k8sClient.Get(context.Background(), types.NamespacedName{Namespace: testNamespace, Name: job}, &j); err != nil {
			t.Fatal(err)
		}
		return j.Spec.Template.Spec.Containers[0].Image
	}
	refused("nothing allowed")
	r.JobPod.AllowedImages = []string{"example.com/ansible/*"}
	got := runHostConfig(t, r, hc.Name)
	if got.Status.CurrentRun == nil {
		t.Fatalf("no run with an allowed image: %+v", got.Status.Conditions)
	}
	if i := image(got.Status.CurrentRun.JobName); i != own {
		t.Errorf("the Job has the image %s, want %s", i, own)
	}
	finishJob(t, got.Status.CurrentRun.JobName, "a ok\nb ok\n", true)
	if got = runHostConfig(t, r, hc.Name); hostStates(got) != "a=Configured b=Configured" {
		t.Fatalf("hosts: %s", hostStates(got))
	}

	// No longer allowed
	r.JobPod.AllowedImages = nil
	refused("taken from the list")

	// The operator's image is always allowed, and another image configures nobody again
	got = getHostConfig(t, hc.Name)
	got.Spec.Job.Image = r.Image
	if err := k8sClient.Update(context.Background(), got); err != nil {
		t.Fatal(err)
	}
	got = runHostConfig(t, r, hc.Name)
	if c := condition(t, got.Status.Conditions, "Ready"); c.Status != metav1.ConditionTrue || got.Status.Runs != 1 {
		t.Errorf("Ready = %s: %s after %d runs, want True after 1", c.Reason, c.Message, got.Status.Runs)
	}
}

func TestHostConfigRecreatesMissingJob(t *testing.T) {
	r := hostConfigReconciler()
	hc := newHostConfig("missing", nil)
	create(t, hc)
	createSSHSecret(t, hc)
	runHostConfig(t, r, "missing")
	job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Namespace: testNamespace, Name: "hostconfig-missing-1"}}
	if err := k8sClient.Delete(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	got := runHostConfig(t, r, "missing")
	if got.Status.Runs != 1 {
		t.Errorf("runs = %d, want the same run", got.Status.Runs)
	}
	if err := k8sClient.Get(context.Background(), types.NamespacedName{Namespace: testNamespace, Name: job.Name}, job); err != nil {
		t.Errorf("the Job wasn't created again: %v", err)
	}
}

// A HostConfig that is deleted and created again runs its own Job: the finished one of the
// earlier HostConfig, which has the same name, says nothing about it.
func TestHostConfigRecreated(t *testing.T) {
	ctx := context.Background()
	r := hostConfigReconciler()
	hc := newHostConfig("recreated", nil)
	createSSHSecret(t, hc)
	create(t, hc)
	hc = runHostConfig(t, r, hc.Name)
	job := hc.Status.CurrentRun.JobName
	finishJob(t, job, "a ok\nb ok\n", true)
	if hc = runHostConfig(t, r, hc.Name); hostStates(hc) != "a=Configured b=Configured" {
		t.Fatalf("hosts = %s", hostStates(hc))
	}
	if err := k8sClient.Delete(ctx, hc); err != nil {
		t.Fatal(err)
	}

	hc = newHostConfig("recreated", nil)
	create(t, hc)
	for range 3 {
		hc = runHostConfig(t, r, hc.Name)
		if s := hostStates(hc); s != "a=Running b=Running" {
			t.Fatalf("hosts = %s before their Job ran", s)
		}
	}
	// Nothing collects garbage in this test, so finish what the operator started.
	var old batchv1.Job
	key := types.NamespacedName{Namespace: testNamespace, Name: job}
	if err := k8sClient.Get(ctx, key, &old); err != nil {
		t.Fatal(err)
	}
	if old.DeletionTimestamp.IsZero() {
		t.Fatal("the Job of the earlier HostConfig isn't being deleted")
	}
	old.Finalizers = nil
	if err := k8sClient.Update(ctx, &old); err != nil {
		t.Fatal(err)
	}
	hc = runHostConfig(t, r, hc.Name)
	var current batchv1.Job
	if err := k8sClient.Get(ctx, key, &current); err != nil {
		t.Fatal(err)
	}
	if !metav1.IsControlledBy(&current, hc) {
		t.Error("the Job doesn't belong to the new HostConfig")
	}
}

// goneClient still finds a HostConfig that was deleted, as a cache that is behind does.
type goneClient struct {
	client.Client
	hc *v1alpha1.HostConfig
}

func (c goneClient) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if hc, ok := obj.(*v1alpha1.HostConfig); ok {
		c.hc.DeepCopyInto(hc)
		return nil
	}
	return c.Client.Get(ctx, key, obj, opts...)
}

// Deleting a HostConfig during a pass isn't an error, whether or not a run starts.
func TestHostConfigDeletedMeanwhile(t *testing.T) {
	r := hostConfigReconciler()
	hc := newHostConfig("gone", nil)
	createSSHSecret(t, hc)
	create(t, hc)
	fresh := getHostConfig(t, hc.Name)
	running := runHostConfig(t, r, hc.Name)
	if err := k8sClient.Delete(context.Background(), running); err != nil {
		t.Fatal(err)
	}
	for _, stale := range []*v1alpha1.HostConfig{fresh, running} {
		r.Client = goneClient{k8sClient, stale}
		if err := reconcileOnce(t, r, hc.Name); err != nil {
			t.Errorf("with %d runs: %v", stale.Status.Runs, err)
		}
	}
}

func TestHostConfigJobIsRestricted(t *testing.T) {
	ctx := context.Background()
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "restricted-jobs", Labels: map[string]string{"pod-security.kubernetes.io/enforce": "restricted"}}}
	create(t, ns)
	r := hostConfigReconciler()
	r.Namespace = ns.Name
	hc := newHostConfig("psa", func(s *v1alpha1.HostConfigSpec) {
		s.VariablesSecretRef = &v1alpha1.KeyReference{Name: "vars", Key: "vars.yaml"}
		s.Files = []v1alpha1.HostFile{
			{Path: "/etc/a", SecretRef: &v1alpha1.KeyReference{Name: "a", Key: "a"}},
			{Path: "/etc/b", ConfigMapRef: &v1alpha1.KeyReference{Name: "b", Key: "b"}},
		}
	})
	hc.UID = "uid"
	hc.Status.CurrentRun = &v1alpha1.HostConfigRun{JobName: "psa", Hosts: []string{"a", "b"}}
	job := r.job(hc, *hc.Status.CurrentRun, time.Minute)
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: ns.Name, Name: "psa"}, Spec: job.Spec.Template.Spec}
	if err := k8sClient.Create(ctx, pod); err != nil {
		t.Fatalf("the pod was refused: %v", err)
	}
	if *job.Spec.Template.Spec.AutomountServiceAccountToken {
		t.Error("the pod mounts an API token")
	}
}

func TestCheckRegistration(t *testing.T) {
	taint := func(key, value string, effect corev1.TaintEffect) []corev1.Taint {
		return []corev1.Taint{{Key: key, Value: value, Effect: effect}}
	}
	for name, tc := range map[string]struct {
		labels map[string]string
		taints []corev1.Taint
		ok     bool
	}{
		"nothing":        {ok: true},
		"valid":          {labels: map[string]string{"example.com/tier": "batch", "empty": ""}, taints: taint("batch", "", corev1.TaintEffectNoExecute), ok: true},
		"label value":    {labels: map[string]string{"a": "{{ 7 * 7 }}"}},
		"label key":      {labels: map[string]string{"{{ 7 * 7 }}": "a"}},
		"another label":  {labels: map[string]string{"a": "b,c=d"}},
		"taint value":    {taints: taint("a", "{{ 7 * 7 }}", corev1.TaintEffectNoSchedule)},
		"taint key":      {taints: taint("{{ 7 * 7 }}", "", corev1.TaintEffectNoSchedule)},
		"taint effect":   {taints: taint("a", "", "{{ 7 * 7 }}")},
		"missing effect": {taints: taint("a", "", "")},
	} {
		if err := checkRegistration(tc.labels, tc.taints); (err == nil) != tc.ok {
			t.Errorf("%s: error = %v, want ok: %v", name, err, tc.ok)
		}
	}
}

// createClusterInfo creates what kubeadm leaves in a cluster, and returns its CA.
func createClusterInfo(t *testing.T) []byte {
	t.Helper()
	ca := testCA(t)
	create(t, &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Namespace: "kube-public", Name: "cluster-info"},
		Data: map[string]string{"kubeconfig": fmt.Sprintf(`apiVersion: v1
kind: Config
clusters:
- name: ""
  cluster:
    server: https://k8s.example.com:6443
    certificate-authority-data: %s
`, base64.StdEncoding.EncodeToString(ca))},
	})
	return ca
}

func TestHostConfigJoinsNodePool(t *testing.T) {
	ctx := context.Background()
	ca := createClusterInfo(t)
	pool := &v1alpha1.VMNodePool{
		ObjectMeta: metav1.ObjectMeta{Name: "workers"},
		Spec:       validVMNodePool("workers", "any").Spec,
	}
	pool.Spec.Kubernetes = &v1alpha1.KubernetesNode{
		Labels: map[string]string{"tier": "batch"},
		Taints: []corev1.Taint{{Key: "batch", Effect: corev1.TaintEffectNoSchedule}},
	}
	create(t, pool)
	hc := newHostConfig("join", func(s *v1alpha1.HostConfigSpec) {
		s.Hosts, s.Playbooks = nil, nil
		s.VMNodePoolRef = &v1alpha1.VMNodePoolReference{Name: "workers"}
		s.KubeadmJoin = &v1alpha1.KubeadmJoin{}
	})
	create(t, hc)
	createSSHSecret(t, hc)
	r := hostConfigReconciler()

	got := runHostConfig(t, r, "join")
	if c := condition(t, got.Status.Conditions, "Ready"); c.Reason != v1alpha1.ReasonWaitingForHosts {
		t.Fatalf("condition = %+v", c)
	}

	pool.Status.VMs = []v1alpha1.VMStatus{
		{Name: "workers-aaaaa", VMID: 100, Node: "pve1", Phase: v1alpha1.VMPhaseReady, Addresses: []string{"192.0.2.10"}},
		{Name: "workers-bbbbb", VMID: 101, Node: "pve1", Phase: v1alpha1.VMPhaseStarting},
	}
	if err := k8sClient.Status().Update(ctx, pool); err != nil {
		t.Fatal(err)
	}
	// The VM's SSH host keys aren't known yet
	got = runHostConfig(t, r, "join")
	if h := got.Status.Hosts[0]; got.Status.CurrentRun != nil || h.State != v1alpha1.HostPending || h.Message != waitingForKeys {
		t.Fatalf("run = %+v, host = %+v; want none before the host keys are known", got.Status.CurrentRun, h)
	}
	if c := condition(t, got.Status.Conditions, "Ready"); !strings.Contains(c.Message, "SSH host keys of these VMs: workers-aaaaa") {
		t.Fatalf("condition = %+v", c)
	}
	if err := k8sClient.Get(ctx, client.ObjectKeyFromObject(pool), pool); err != nil {
		t.Fatal(err)
	}
	pool.Status.VMs[0].HostKeys = []string{testHostKey(100)}
	if err := k8sClient.Status().Update(ctx, pool); err != nil {
		t.Fatal(err)
	}
	// Labels that Kubernetes doesn't allow never reach a run
	setTier := func(value string) {
		t.Helper()
		if err := k8sClient.Get(ctx, client.ObjectKeyFromObject(pool), pool); err != nil {
			t.Fatal(err)
		}
		pool.Spec.Kubernetes.Labels["tier"] = value
		if err := k8sClient.Update(ctx, pool); err != nil {
			t.Fatal(err)
		}
	}
	setTier("{{ 7 * 7 }}")
	got = runHostConfig(t, r, "join")
	if c := condition(t, got.Status.Conditions, "Ready"); c.Reason != v1alpha1.ReasonJoinNotPossible || !strings.Contains(c.Message, "tier") {
		t.Fatalf("condition = %+v, want the invalid label", c)
	}
	setTier("batch")
	got = runHostConfig(t, r, "join")
	run := got.Status.CurrentRun
	if run == nil || strings.Join(run.Hosts, ",") != "workers-aaaaa" {
		t.Fatalf("run = %+v, want only the Ready VM", run)
	}
	tokenName := "bootstrap-token-" + run.BootstrapTokenID
	var token, files corev1.Secret
	if err := k8sClient.Get(ctx, types.NamespacedName{Namespace: "kube-system", Name: tokenName}, &token); err != nil {
		t.Fatal(err)
	}
	if token.Type != corev1.SecretTypeBootstrapToken || len(token.Data["token-secret"]) != 16 || len(token.Data["expiration"]) == 0 {
		t.Errorf("token = %+v", token)
	}
	if err := k8sClient.Get(ctx, types.NamespacedName{Namespace: testNamespace, Name: run.JobName}, &files); err != nil {
		t.Fatal(err)
	}
	hashes, err := caHashes(ca)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"apiServerEndpoint":"k8s.example.com:6443"`, hashes[0], `"pvekit_packages_url":"https://pkgs.k8s.io/core:/stable:/v1.36/{type}"`, `"pvekit_packages_key":""`,
		`"pvekit_node_labels":"tier=batch"`, `"effect":"NoSchedule"`,
		string(token.Data["token-id"]) + "." + string(token.Data["token-secret"]),
	} {
		if !bytes.Contains(files.Data["join.json"], []byte(want)) {
			t.Errorf("join.json lacks %s: %s", want, files.Data["join.json"])
		}
	}

	if want := "pvekit.dev/proxmox-node=pve1,pvekit.dev/vmid=100,pvekit.dev/vmnodepool=workers"; !bytes.Contains(files.Data["inventory.json"], []byte(want)) {
		t.Errorf("inventory.json lacks %s: %s", want, files.Data["inventory.json"])
	}
	if want := `"pvekit_instance_id":"workers-aaaaa"`; !bytes.Contains(files.Data["inventory.json"], []byte(want)) {
		t.Errorf("inventory.json lacks %s: %s", want, files.Data["inventory.json"])
	}

	// Joined, but the node isn't Ready until the kubelet says so.
	finishJob(t, run.JobName, "workers-aaaaa ok\n", true)
	got = runHostConfig(t, r, "join")
	if c := condition(t, got.Status.Conditions, "Ready"); c.Reason != v1alpha1.ReasonNodesNotReady {
		t.Fatalf("condition = %+v", c)
	}
	if secretExists(t, "kube-system", tokenName) {
		t.Error("the bootstrap token was kept")
	}
	node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "workers-aaaaa"}}
	create(t, node)
	node.Status.Conditions = []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}
	if err := k8sClient.Status().Update(ctx, node); err != nil {
		t.Fatal(err)
	}
	got = runHostConfig(t, r, "join")
	if c := condition(t, got.Status.Conditions, "Ready"); c.Status != metav1.ConditionTrue || !*got.Status.Hosts[0].NodeReady {
		t.Fatalf("status = %+v", got.Status)
	}

	// A new lease isn't a reason to configure the VM again; an extra address isn't either.
	for _, addresses := range [][]string{{"192.0.2.99"}, {"192.0.2.50", "192.0.2.99"}} {
		if err := k8sClient.Get(ctx, types.NamespacedName{Name: "workers"}, pool); err != nil {
			t.Fatal(err)
		}
		pool.Status.VMs[0].Addresses = addresses
		if err := k8sClient.Status().Update(ctx, pool); err != nil {
			t.Fatal(err)
		}
		got = runHostConfig(t, r, "join")
		if h := got.Status.Hosts[0]; got.Status.Runs != 1 || h.State != v1alpha1.HostConfigured || h.Address != "192.0.2.99" {
			t.Fatalf("addresses %v: runs = %d, host = %+v", addresses, got.Status.Runs, h)
		}
	}

	// Neither is a restart of the VM.
	for _, phase := range []v1alpha1.VMPhase{v1alpha1.VMPhaseStarting, v1alpha1.VMPhaseFailed, v1alpha1.VMPhaseReady} {
		if err := k8sClient.Get(ctx, types.NamespacedName{Name: "workers"}, pool); err != nil {
			t.Fatal(err)
		}
		pool.Status.VMs[0].Phase = phase
		if err := k8sClient.Status().Update(ctx, pool); err != nil {
			t.Fatal(err)
		}
		got = runHostConfig(t, r, "join")
		if len(got.Status.Hosts) != 1 || got.Status.Runs != 1 || got.Status.Hosts[0].State != v1alpha1.HostConfigured {
			t.Fatalf("VM %s: runs = %d, hosts = %+v; want it still configured", phase, got.Status.Runs, got.Status.Hosts)
		}
	}

	// A new configuration waits until a VM that restarts is back.
	setPhase := func(phase v1alpha1.VMPhase) {
		t.Helper()
		if err := k8sClient.Get(ctx, types.NamespacedName{Name: "workers"}, pool); err != nil {
			t.Fatal(err)
		}
		pool.Status.VMs[0].Phase = phase
		if err := k8sClient.Status().Update(ctx, pool); err != nil {
			t.Fatal(err)
		}
	}
	setPhase(v1alpha1.VMPhaseStarting)
	got.Annotations = map[string]string{v1alpha1.RerunAnnotation: "1"}
	if err := k8sClient.Update(ctx, got); err != nil {
		t.Fatal(err)
	}
	got = runHostConfig(t, r, "join")
	if c := condition(t, got.Status.Conditions, "Ready"); got.Status.Runs != 1 || c.Reason != v1alpha1.ReasonWaitingForHosts {
		t.Fatalf("runs = %d, condition = %+v while the VM restarts", got.Status.Runs, c)
	}
	setPhase(v1alpha1.VMPhaseReady)
	got = runHostConfig(t, r, "join")
	if got.Status.Runs != 2 {
		t.Fatalf("runs = %d once the VM is back, want 2", got.Status.Runs)
	}
	finishJob(t, got.Status.CurrentRun.JobName, "workers-aaaaa ok\n", true)
	runHostConfig(t, r, "join")

	// The second VM is configured when it's Ready; the first isn't touched again.
	if err := k8sClient.Get(ctx, types.NamespacedName{Name: "workers"}, pool); err != nil {
		t.Fatal(err)
	}
	pool.Status.VMs[1].Phase, pool.Status.VMs[1].Addresses = v1alpha1.VMPhaseReady, []string{"192.0.2.11"}
	pool.Status.VMs[1].HostKeysMessage = "the token may not read them"
	if err := k8sClient.Status().Update(ctx, pool); err != nil {
		t.Fatal(err)
	}
	got = runHostConfig(t, r, "join")
	if run := got.Status.CurrentRun; run == nil || strings.Join(run.Hosts, ",") != "workers-bbbbb" {
		t.Fatalf("run = %+v", run)
	}
}

// Files alone are enough, are mounted from their Secret, and configure the hosts again
// when they change.
func TestHostConfigFiles(t *testing.T) {
	ctx := context.Background()
	r := hostConfigReconciler()
	hc := newHostConfig("files", func(s *v1alpha1.HostConfigSpec) {
		s.Playbooks = nil
		s.Files = []v1alpha1.HostFile{{Path: "/etc/etcd/ca.crt", SecretRef: &v1alpha1.KeyReference{Name: "files-etcd", Key: "ca.crt"}}}
	})
	createSSHSecret(t, hc)
	create(t, hc)
	got := runHostConfig(t, r, "files")
	if c := condition(t, got.Status.Conditions, "Ready"); c.Reason != v1alpha1.ReasonSecretNotFound {
		t.Fatalf("condition without the Secret = %+v", c)
	}
	certs := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: testNamespace, Name: "files-etcd"}, StringData: map[string]string{"ca.crt": "one"}}
	create(t, certs)
	got = runHostConfig(t, r, "files")
	if got.Status.CurrentRun == nil {
		t.Fatalf("no run: %+v", got.Status)
	}
	name := got.Status.CurrentRun.JobName
	var job batchv1.Job
	if err := k8sClient.Get(ctx, types.NamespacedName{Namespace: testNamespace, Name: name}, &job); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, v := range job.Spec.Template.Spec.Volumes {
		found = found || (v.Projected != nil && v.Projected.Sources[0].Secret.Name == "files-etcd")
	}
	if !found {
		t.Errorf("volumes = %+v", job.Spec.Template.Spec.Volumes)
	}
	finishJob(t, name, "a ok\nb ok\n", true)
	if got = runHostConfig(t, r, "files"); hostStates(got) != "a=Configured b=Configured" {
		t.Fatalf("hosts = %s", hostStates(got))
	}

	certs.StringData = map[string]string{"ca.crt": "two"}
	if err := k8sClient.Update(ctx, certs); err != nil {
		t.Fatal(err)
	}
	if got = runHostConfig(t, r, "files"); got.Status.Runs != 2 {
		t.Errorf("runs = %d after the certificate changed, want 2", got.Status.Runs)
	}
}

func TestHostConfigValidation(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*v1alpha1.HostConfigSpec)
		want   string
	}{
		{"valid", func(*v1alpha1.HostConfigSpec) {}, ""},
		{"hosts and pool", func(s *v1alpha1.HostConfigSpec) { s.VMNodePoolRef = &v1alpha1.VMNodePoolReference{Name: "x"} }, "exactly one of hosts or vmNodePoolRef"},
		{"nothing to do", func(s *v1alpha1.HostConfigSpec) { s.Playbooks = nil }, "set at least one of files, playbooks, kubeadmJoin, k3sJoin and rke2Join"},
		{"relative file", func(s *v1alpha1.HostConfigSpec) {
			s.Files = []v1alpha1.HostFile{{Path: "etc/a", SecretRef: &v1alpha1.KeyReference{Name: "a", Key: "a"}}}
		}, "path"},
		{"template in a file's path", func(s *v1alpha1.HostConfigSpec) {
			s.Files = []v1alpha1.HostFile{{Path: "/etc/{{ x }}", SecretRef: &v1alpha1.KeyReference{Name: "a", Key: "a"}}}
		}, "path"},
		{"file without content", func(s *v1alpha1.HostConfigSpec) { s.Files = []v1alpha1.HostFile{{Path: "/etc/a"}} }, "exactly one of secretRef or configMapRef"},
		{"empty playbook", func(s *v1alpha1.HostConfigSpec) { s.Playbooks[0] = v1alpha1.Playbook{} }, "exactly one of inline or configMapRef"},
		{"address with options", func(s *v1alpha1.HostConfigSpec) { s.Hosts[0].Address = "-oProxyCommand=x" }, "address"},
		{"packages without a key", packagesFrom("https://mirror.example.com:8443/k8s/{minor}/deb/", ""), ""},
		{"packages with a key", packagesFrom("http://192.0.2.1/v1.36", testPackagesKey), ""},
		{"packages without https and key", packagesFrom("http://mirror.example.com/deb", ""), "a url without https needs the key"},
		{"packages with a login", packagesFrom("https://me:secret@mirror.example.com/deb", ""), "kubernetesPackages.url"},
		{"packages with apt options", packagesFrom("https://mirror.example.com/deb /\ndeb [trusted=yes] http://x", ""), "kubernetesPackages.url"},
		{"template in the packages", packagesFrom("https://mirror.example.com/{{ x }}/deb", ""), "kubernetesPackages.url"},
		{"packages with a private key", packagesFrom("https://mirror.example.com/deb", "-----BEGIN PGP PRIVATE KEY BLOCK-----"), "kubernetesPackages.key"},
		{"packages that aren't installed", func(s *v1alpha1.HostConfigSpec) {
			packagesFrom("https://mirror.example.com/deb", "")(s)
			s.KubeadmJoin.InstallPackages = ptr(false)
		}, "kubernetesPackages needs installPackages"},
		{"proxy", proxied("http://proxy.example.com:3128", "192.0.2.0/24", ".example.com", "::1"), ""},
		{"proxy with a login", proxied("http://me:secret@proxy.example.com"), "proxy.url"},
		{"template in the proxy", proxied("http://{{ x }}"), "proxy.url"},
		{"no proxy for a second line", proxied("http://proxy.example.com", "a\nb"), "proxy.noProxy"},
		{"proxy without packages", func(s *v1alpha1.HostConfigSpec) {
			proxied("http://proxy.example.com")(s)
			s.KubeadmJoin.InstallPackages = ptr(false)
		}, "proxy needs installPackages"},
		{"images", imagesFrom("registry.example.com:5000/pause:3.10", v1alpha1.RegistryMirror{Registry: "*", URL: "https://mirror.example.com/v2/all"}, v1alpha1.RegistryMirror{Registry: "docker.io", URL: "http://192.0.2.1:5000/"}), ""},
		{"pause image with a second line", imagesFrom("a\nb"), "images.pause"},
		{"registry with a path", imagesFrom("", v1alpha1.RegistryMirror{Registry: "../x", URL: "https://a"}), "registry"},
		{"mirror with a login", imagesFrom("", v1alpha1.RegistryMirror{Registry: "a", URL: "https://me:secret@a"}), "url"},
		{"two mirrors of a registry", imagesFrom("", v1alpha1.RegistryMirror{Registry: "a", URL: "https://a"}, v1alpha1.RegistryMirror{Registry: "a", URL: "https://b"}), "Duplicate value"},
		{"a mirror's CA as a path", imagesFrom("", v1alpha1.RegistryMirror{Registry: "a", URL: "https://a", CA: "/etc/ca.crt"}), "ca"},
		{"images without packages", func(s *v1alpha1.HostConfigSpec) {
			imagesFrom("a")(s)
			s.KubeadmJoin.InstallPackages = ptr(false)
		}, "images needs installPackages"},
		{"image with a space", func(s *v1alpha1.HostConfigSpec) { s.Job = &v1alpha1.JobSpec{Image: "example.com/a b"} }, "image"},
		{"template in address", func(s *v1alpha1.HostConfigSpec) { s.Hosts[0].Address = "{{ x }}" }, "address"},
	}
	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			hc := newHostConfig(fmt.Sprintf("valid-%d", i), tt.mutate)
			err := k8sClient.Create(context.Background(), hc)
			if tt.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = k8sClient.Delete(context.Background(), hc) })
				got := getHostConfig(t, hc.Name)
				if got.Spec.Hosts[0].Port != 22 || got.Spec.SSH.PrivateKeySecretRef.Key != "ssh-privatekey" || got.Spec.Timeout.Duration != 30*time.Minute {
					t.Errorf("defaults: %+v", got.Spec)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want one containing %q", err, tt.want)
			}
		})
	}
}

func testCA(t *testing.T) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), IsCA: true}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

// While the Job's pod can't start, the condition says why.
func TestHostConfigWaitingPod(t *testing.T) {
	ctx := context.Background()
	r := hostConfigReconciler()
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: testNamespace, Name: "waiting-pod", Labels: map[string]string{batchv1.JobNameLabel: "waiting-job"}},
		Spec:       corev1.PodSpec{NodeName: "node-1", Containers: []corev1.Container{{Name: "ansible", Image: "x"}}},
	}
	create(t, pod)
	for want, status := range map[string]corev1.PodStatus{
		"pod waiting-pod can't be scheduled: 0/3 nodes are available": {Phase: corev1.PodPending, Conditions: []corev1.PodCondition{
			{Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: "Unschedulable", Message: "0/3 nodes are available"},
		}},
		"pod waiting-pod on node node-1 is waiting: ImagePullBackOff: no such image": {Phase: corev1.PodPending, ContainerStatuses: []corev1.ContainerStatus{
			{Name: "ansible", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff", Message: "no such image"}}},
		}},
		"pod waiting-pod on node node-1 is waiting: ContainerCreating": {Phase: corev1.PodPending, ContainerStatuses: []corev1.ContainerStatus{
			{Name: "ansible", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ContainerCreating"}}},
		}},
		"": {Phase: corev1.PodRunning},
	} {
		pod.Status = status
		if err := k8sClient.Status().Update(ctx, pod); err != nil {
			t.Fatal(err)
		}
		if got, err := r.waiting(ctx, "waiting-job"); err != nil || got != want {
			t.Errorf("waiting = %q, %v; want %q", got, err, want)
		}
	}
}

// The hash in the status can't be computed without the operator's key, and a release that
// recorded it without one doesn't make hosts run again.
func TestHostConfigHashKey(t *testing.T) {
	r := hostConfigReconciler()
	hc := newHostConfig("hash", nil)
	createSSHSecret(t, hc)
	create(t, hc)
	ctx := context.Background()
	in, err := r.resolve(ctx, hc)
	if err != nil {
		t.Fatal(err)
	}
	// What v0.10.3 recorded for this HostConfig.
	if in.oldHash != "e1c28be21b0c" || in.hash == in.oldHash {
		t.Fatalf("hash = %s, old hash = %s", in.hash, in.oldHash)
	}

	// The update happens during a run whose Job wasn't created yet.
	got := runHostConfig(t, r, "hash")
	got.Status.CurrentRun.ConfigHash = in.oldHash
	if err := k8sClient.Status().Update(ctx, got); err != nil {
		t.Fatal(err)
	}
	job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Namespace: testNamespace, Name: "hostconfig-hash-1"}}
	if err := k8sClient.Delete(ctx, job, client.PropagationPolicy(metav1.DeletePropagationBackground)); err != nil {
		t.Fatal(err)
	}
	if got = runHostConfig(t, r, "hash"); got.Status.Runs != 1 || got.Status.CurrentRun == nil {
		t.Fatalf("status = %+v, want the same run", got.Status)
	}

	// Its hosts end up with the new hash, without another run.
	finishJob(t, "hostconfig-hash-1", "a ok\nb ok\n", true)
	for range 3 {
		got = runHostConfig(t, r, "hash")
	}
	if hostStates(got) != "a=Configured b=Configured" || got.Status.Runs != 1 {
		t.Fatalf("status = %+v", got.Status)
	}
	for _, h := range got.Status.Hosts {
		if h.ConfigHash != in.hash {
			t.Errorf("host %s has the hash %s, want %s", h.Name, h.ConfigHash, in.hash)
		}
	}

	// A real change still runs.
	got.Spec.Variables = map[string]string{"x": "1"}
	if err := k8sClient.Update(ctx, got); err != nil {
		t.Fatal(err)
	}
	if got = runHostConfig(t, r, "hash"); got.Status.Runs != 2 {
		t.Errorf("runs = %d after a change, want 2", got.Status.Runs)
	}
}

// A damaged key is reported. It isn't replaced, since that would configure every host again.
func TestHostConfigDamagedHashKey(t *testing.T) {
	r := hostConfigReconciler()
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "damaged-key"}}
	create(t, ns)
	r.Namespace = ns.Name
	key := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns.Name, Name: hashKeySecret}, StringData: map[string]string{hashKeyField: "short"}}
	create(t, key)
	if _, err := hashKey(context.Background(), r.Reader, r.Client, r.Namespace); err == nil || !strings.Contains(err.Error(), "restore it") {
		t.Errorf("err = %v", err)
	}
}

func proxied(url string, noProxy ...string) func(*v1alpha1.HostConfigSpec) {
	return func(s *v1alpha1.HostConfigSpec) {
		s.KubeadmJoin = &v1alpha1.KubeadmJoin{Proxy: &v1alpha1.Proxy{URL: url, NoProxy: noProxy}}
	}
}
