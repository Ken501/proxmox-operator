package ansible

import (
	"reflect"
	"testing"
)

func TestMirrorFiles(t *testing.T) {
	got := mirrorFiles([]Mirror{
		{Registry: "registry.k8s.io", URL: "https://mirror.example.com:5000/", CA: "pem"},
		{Registry: "*", URL: "http://192.0.2.1/v2/all/"},
	})
	want := []map[string]string{
		{"dir": "/etc/containerd/certs.d/registry.k8s.io", "ca": "pem", "hosts": `[host."https://mirror.example.com:5000"]
  capabilities = ["pull", "resolve"]
  ca = "/etc/containerd/certs.d/registry.k8s.io/ca.crt"
`},
		{"dir": "/etc/containerd/certs.d/_default", "ca": "", "hosts": `[host."http://192.0.2.1/v2/all"]
  capabilities = ["pull", "resolve"]
  override_path = true
`},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %q\nwant %q", got, want)
	}
}
