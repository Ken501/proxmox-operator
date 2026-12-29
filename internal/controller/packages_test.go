package controller

import (
	"encoding/json"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/util/version"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
)

const testPackagesKey = "-----BEGIN PGP PUBLIC KEY BLOCK-----\n\nabcd\n-----END PGP PUBLIC KEY BLOCK-----"

func packagesFrom(url, key string) func(*v1alpha1.HostConfigSpec) {
	return func(s *v1alpha1.HostConfigSpec) {
		s.KubeadmJoin = &v1alpha1.KubeadmJoin{KubernetesPackages: &v1alpha1.KubernetesPackages{URL: url, Key: key}}
	}
}

// Where hosts get Kubernetes from: the HostConfig decides, then the operator. A key is only used
// for the repository it was given for.
func TestPackages(t *testing.T) {
	server := version.MustParseSemantic("v1.36.2+x")
	from := func(url, key string) *v1alpha1.KubernetesPackages {
		return &v1alpha1.KubernetesPackages{URL: url, Key: key}
	}
	for name, tt := range map[string]struct {
		own, operator    *v1alpha1.KubernetesPackages
		wantURL, wantKey string
	}{
		"default":     {wantURL: "https://pkgs.k8s.io/core:/stable:/v1.36/deb"},
		"operator":    {operator: from("https://a.example.com/{minor}/deb/", " "+testPackagesKey), wantURL: "https://a.example.com/v1.36/deb", wantKey: testPackagesKey + "\n"},
		"host config": {own: from("https://b.example.com/fixed", ""), operator: from("https://a.example.com", testPackagesKey), wantURL: "https://b.example.com/fixed"},
	} {
		if url, key := packages(tt.own, tt.operator, server); url != tt.wantURL || key != tt.wantKey {
			t.Errorf("%s: %q with the key %q, want %q and %q", name, url, key, tt.wantURL, tt.wantKey)
		}
	}
}

// The operator's setting has the rules that the API has for a HostConfig's.
func TestParsePackages(t *testing.T) {
	for name, tt := range map[string]struct{ url, key, wantErr string }{
		"none":      {},
		"https":     {url: "https://mirror.example.com:8443/k8s/{minor}/deb/"},
		"http":      {url: "http://192.0.2.1/v1.36", key: testPackagesKey},
		"no key":    {url: "http://192.0.2.1/v1.36", wantErr: "needs the key"},
		"only key":  {key: testPackagesKey, wantErr: "needs a url"},
		"login":     {url: "https://me:secret@mirror.example.com/deb", wantErr: "isn't the http(s) URL"},
		"options":   {url: "https://mirror.example.com/deb /\ndeb [trusted=yes] http://x", wantErr: "isn't the http(s) URL"},
		"template":  {url: "https://mirror.example.com/{{ x }}", wantErr: "isn't the http(s) URL"},
		"not a key": {url: "https://mirror.example.com/deb", key: "https://mirror.example.com/key", wantErr: "public key"},
	} {
		b, err := json.Marshal(v1alpha1.KubernetesPackages{URL: tt.url, Key: tt.key})
		if err != nil {
			t.Fatal(err)
		}
		got, err := ParsePackages(string(b))
		switch {
		case tt.wantErr != "":
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("%s: error %v, want %q", name, err, tt.wantErr)
			}
		case err != nil:
			t.Errorf("%s: %v", name, err)
		case tt.url == "" && got != nil, tt.url != "" && (got == nil || got.URL != tt.url || got.Key != tt.key):
			t.Errorf("%s: got %+v", name, got)
		}
	}
	if _, err := ParsePackages(`{"uri":"https://mirror.example.com"}`); err == nil {
		t.Error("an unknown field was accepted")
	}
}
