package controller

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
)

func imagesFrom(pause string, mirrors ...v1alpha1.RegistryMirror) func(*v1alpha1.HostConfigSpec) {
	return func(s *v1alpha1.HostConfigSpec) {
		s.KubeadmJoin = &v1alpha1.KubeadmJoin{Images: &v1alpha1.ImageSources{Pause: pause, Mirrors: mirrors}}
	}
}

// The setting of the operator, or the HostConfig's own in its place, reaches the files of the Job.
func TestHostConfigImages(t *testing.T) {
	createClusterInfo(t)
	r := hostConfigReconciler()
	r.Images = &v1alpha1.ImageSources{Pause: "a.example.com/pause:1", Mirrors: []v1alpha1.RegistryMirror{{Registry: "docker.io", URL: "https://a.example.com", CA: "pem"}}}
	for name, tt := range map[string]struct {
		mutate            func(*v1alpha1.HostConfigSpec)
		pause, dir, hosts string
	}{
		"images-operator": {func(s *v1alpha1.HostConfigSpec) { s.KubeadmJoin = &v1alpha1.KubeadmJoin{} }, "a.example.com/pause:1", "docker.io", "https://a.example.com"},
		"images-own":      {imagesFrom("", v1alpha1.RegistryMirror{Registry: "*", URL: "https://b.example.com"}), "", "_default", "https://b.example.com"},
	} {
		hc := newHostConfig(name, tt.mutate)
		create(t, hc)
		createSSHSecret(t, hc)
		run := runHostConfig(t, r, name).Status.CurrentRun
		if run == nil {
			t.Fatalf("%s: no run", name)
		}
		var files corev1.Secret
		if err := k8sClient.Get(context.Background(), types.NamespacedName{Namespace: testNamespace, Name: run.JobName}, &files); err != nil {
			t.Fatal(err)
		}
		var got struct {
			Pause   string              `json:"pvekit_pause"`
			Mirrors []map[string]string `json:"pvekit_mirrors"`
		}
		if err := json.Unmarshal(files.Data["join.json"], &got); err != nil {
			t.Fatal(err)
		}
		if got.Pause != tt.pause || len(got.Mirrors) != 1 || !strings.HasSuffix(got.Mirrors[0]["dir"], "/"+tt.dir) || !strings.Contains(got.Mirrors[0]["hosts"], tt.hosts) {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

// The operator's setting has the rules that the API has for a HostConfig's.
func TestParseImages(t *testing.T) {
	for in, wantErr := range map[string]string{
		`{}`:                        "",
		`{"pause":"","mirrors":[]}`: "",
		`{"pause":"registry.example.com:5000/k8s/pause:3.10@sha256:ab"}`: "",
		`{"mirrors":[{"registry":"*","url":"https://m.example.com:5000/v2/all/"},{"registry":"localhost:5000","url":"http://192.0.2.1","ca":"-----BEGIN CERTIFICATE-----"}]}`: "",
		`{"pause":"a b"}`:                                        "isn't the name of an image",
		`{"pause":"a\"\nx"}`:                                     "isn't the name of an image",
		`{"mirrors":[{"url":"https://a"}]}`:                      "isn't a registry",
		`{"mirrors":[{"registry":"../../x","url":"https://a"}]}`: "isn't a registry",
		`{"mirrors":[{"registry":"a","url":"https://a"},{"registry":"a","url":"https://b"}]}`: "twice",
		`{"mirrors":[{"registry":"a","url":"https://me:secret@a"}]}`:                          "without a login",
		`{"mirrors":[{"registry":"a","url":"mirror.example.com"}]}`:                           "without a login",
		`{"mirrors":[{"registry":"a","url":"https://a","ca":"/etc/ca.crt"}]}`:                 "PEM",
		`{"mirror":[]}`: "unknown field",
	} {
		got, err := ParseImages(in)
		if wantErr == "" && err != nil || wantErr != "" && (err == nil || !strings.Contains(err.Error(), wantErr)) {
			t.Errorf("%s: error %v, want %q", in, err, wantErr)
		}
		if err == nil && (got != nil) != strings.Contains(in, "5000") {
			t.Errorf("%s: %+v", in, got)
		}
		if err != nil && strings.Contains(err.Error(), "secret") {
			t.Errorf("the error shows the login: %v", err)
		}
	}
}
