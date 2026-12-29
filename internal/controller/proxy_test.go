package controller

import (
	"context"
	"encoding/json"
	"net/url"
	"reflect"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
)

// The login reaches the hosts escaped, and comes out as it went in.
func TestEscapeLogin(t *testing.T) {
	const password = "p@ss:w/rd \"x\"%41$HOME\\;\n{{ 1 }} é"
	got := escapeLogin(password)
	if strings.ContainsAny(got, "@:/ \"$\\;\n{}") {
		t.Errorf("escaped: %s", got)
	}
	if back, err := url.PathUnescape(got); err != nil || back != password {
		t.Errorf("got back %q, %v", back, err)
	}
}

// The proxy of the operator, and the HostConfig's own, reach the files of the Job. A login is only
// used for the proxy it was given for.
func TestHostConfigProxy(t *testing.T) {
	createClusterInfo(t)
	create(t, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: testNamespace, Name: "proxy-login"},
		StringData: map[string]string{"username": "me\n", "password": "a b@c\r\n"},
	})
	r := hostConfigReconciler()
	r.Proxy = &v1alpha1.Proxy{
		URL: "http://a.example.com:3128/", NoProxy: []string{"mirror.example.com", ".corp.example.com", "192.0.2.0/24", "192.0.2.9", "localhost"},
		LoginSecretRef: &v1alpha1.ProxyLoginReference{Name: "proxy-login"},
	}
	own := func(p *v1alpha1.Proxy) func(*v1alpha1.HostConfigSpec) {
		return func(s *v1alpha1.HostConfigSpec) { s.KubeadmJoin = &v1alpha1.KubeadmJoin{Proxy: p} }
	}
	const always = "localhost,127.0.0.1,::1,k8s.example.com"
	for name, tt := range map[string]struct {
		mutate    func(*v1alpha1.HostConfigSpec)
		url, not  string
		aptDirect []any
	}{
		"proxy-operator": {own(nil), "http://me:a%20b%40c@a.example.com:3128", always + ",mirror.example.com,.corp.example.com,192.0.2.0/24,192.0.2.9",
			[]any{"localhost", "127.0.0.1", "k8s.example.com", "mirror.example.com", "192.0.2.9"}},
		"proxy-own":    {own(&v1alpha1.Proxy{URL: "https://b.example.com"}), "https://b.example.com", always, []any{"localhost", "127.0.0.1", "k8s.example.com"}},
		"proxy-unused": {func(s *v1alpha1.HostConfigSpec) { s.KubeadmJoin = &v1alpha1.KubeadmJoin{InstallPackages: ptr(false)} }, "", "", []any{}},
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
		var got map[string]any
		if err := json.Unmarshal(files.Data["join.json"], &got); err != nil {
			t.Fatal(err)
		}
		if got["pvekit_proxy"] != tt.url || got["pvekit_no_proxy"] != tt.not || !reflect.DeepEqual(got["pvekit_apt_direct"], tt.aptDirect) {
			t.Errorf("%s: proxy %v, not for %v, apt %v", name, got["pvekit_proxy"], got["pvekit_no_proxy"], got["pvekit_apt_direct"])
		}
	}

	// Without the login, nothing runs, and the condition names the Secret
	hc := newHostConfig("proxy-no-login", own(&v1alpha1.Proxy{URL: "http://a.example.com", LoginSecretRef: &v1alpha1.ProxyLoginReference{Name: "missing-login"}}))
	create(t, hc)
	createSSHSecret(t, hc)
	got := runHostConfig(t, r, hc.Name)
	if c := condition(t, got.Status.Conditions, "Ready"); got.Status.CurrentRun != nil || !strings.Contains(c.Message, "missing-login") {
		t.Errorf("run = %+v, condition = %+v", got.Status.CurrentRun, c)
	}
	// Nor can it be one that the operator itself runs with
	r.OwnSecrets = []string{"proxy-login"}
	hc = newHostConfig("proxy-own-secret", own(nil))
	create(t, hc)
	createSSHSecret(t, hc)
	if got := runHostConfig(t, r, hc.Name); got.Status.CurrentRun != nil {
		t.Errorf("run = %+v, with a Secret of the operator", got.Status.CurrentRun)
	}
}

// The operator's setting has the rules that the API has for a HostConfig's.
func TestParseProxy(t *testing.T) {
	for in, wantErr := range map[string]string{
		`{}`: "",
		`{"url":"","noProxy":[],"loginSecretRef":{"name":""}}`:                         "",
		`{"url":"http://p.example.com:3128/","noProxy":["192.0.2.0/24",".a.b","::1"]}`: "",
		`{"url":"http://me:secret@p.example.com"}`:                                     "without a login",
		`{"url":"p.example.com:3128"}`:                                                 "without a login",
		`{"noProxy":["a"]}`:                                                            "without a login",
		`{"loginSecretRef":{"name":"a"}}`:                                              "without a login",
		`{"url":"http://p.example.com","noProxy":["a b"]}`:                             "noProxy",
		`{"url":"http://p.example.com","noProxy":["a\";"]}`:                            "noProxy",
		`{"uri":"http://p.example.com"}`:                                               "unknown field",
	} {
		got, err := ParseProxy(in)
		if wantErr == "" && err != nil || wantErr != "" && (err == nil || !strings.Contains(err.Error(), wantErr)) {
			t.Errorf("%s: error %v, want %q", in, err, wantErr)
		}
		if err == nil && (got != nil) != strings.Contains(in, "3128") {
			t.Errorf("%s: %+v", in, got)
		}
		if got != nil && got.LoginSecretRef != nil {
			t.Errorf("%s: login %+v", in, got.LoginSecretRef)
		}
		if err != nil && strings.Contains(err.Error(), "secret") {
			t.Errorf("the error shows the login: %v", err)
		}
	}
}
