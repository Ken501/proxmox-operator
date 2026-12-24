package proxmox

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestNewClientValidatesConfig(t *testing.T) {
	tests := []struct {
		name    string
		cfg     Config
		wantErr string
	}{
		{"no URL", Config{TokenID: "u@pam!t", TokenSecret: "s"}, "URL is required"},
		{"bad scheme", Config{URL: "pve.example.com", TokenID: "u@pam!t", TokenSecret: "s"}, "must start with https://"},
		{"bad token ID", Config{URL: "https://pve.example.com", TokenID: "u@pam", TokenSecret: "s"}, "user@realm!token"},
		{"no secret", Config{URL: "https://pve.example.com", TokenID: "u@pam!t"}, "secret is required"},
		{"missing CA file", Config{URL: "https://pve.example.com", TokenID: "u@pam!t", TokenSecret: "s", CAFile: "/nonexistent"}, "read CA file"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := NewClient(tt.cfg)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("NewClient error = %v, want it to contain %q", err, tt.wantErr)
			}
		})
	}
}

// newTestClient returns a client for a server that answers with handler.
func newTestClient(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	c, err := NewClient(Config{URL: srv.URL + "/ignored/path", TokenID: "operator@pve!k8s", TokenSecret: "s3cret"})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestResources(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if got, want := r.Header.Get("Authorization"), "PVEAPIToken=operator@pve!k8s=s3cret"; got != want {
			t.Errorf("Authorization = %q, want %q", got, want)
		}
		if r.URL.Path != "/api2/json/cluster/resources" || r.URL.Query().Get("type") != "vm" {
			t.Errorf("request = %s %s, want GET /api2/json/cluster/resources?type=vm", r.Method, r.URL)
		}
		// Proxmox sometimes sends numbers as strings.
		_, _ = w.Write([]byte(`{"data":[{"id":"qemu/9000","type":"qemu","node":"pve1","vmid":"9000","name":"tpl","template":1,"tags":"a;b"}]}`))
	})

	rs, err := c.Resources(context.Background(), ResourceVM)
	if err != nil {
		t.Fatal(err)
	}
	if len(rs) != 1 || rs[0].VMID != 9000 || !rs[0].IsTemplate() || strings.Join(rs[0].TagList(), ",") != "a,b" {
		t.Fatalf("Resources = %+v", rs)
	}
}

func TestAPIError(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]any{"data": nil, "errors": map[string]string{"type": "value 'x' does not have a value in the enumeration\n"}})
	})

	_, err := c.Resources(context.Background(), "x")
	if !IsStatus(err, http.StatusBadRequest) {
		t.Fatalf("error = %v, want a 400 APIError", err)
	}
	if !strings.Contains(err.Error(), "type: value 'x' does not have a value in the enumeration") {
		t.Errorf("error = %q, want the parameter error in it", err)
	}
}

func TestStorage(t *testing.T) {
	s := Storage{Content: "images, iso", Nodes: "pve1,pve2"}
	if !s.Allows("iso") || s.Allows("backup") {
		t.Errorf("Allows: wrong answer for %q", s.Content)
	}
	if !s.AvailableOn("pve2") || s.AvailableOn("pve3") {
		t.Errorf("AvailableOn: wrong answer for %q", s.Nodes)
	}
	if !(Storage{}).AvailableOn("any") {
		t.Error("a storage without nodes must be available everywhere")
	}
}

func TestIntUnmarshal(t *testing.T) {
	for in, want := range map[string]Int{`1`: 1, `"42"`: 42, `null`: 0, `""`: 0, `3.0`: 3} {
		var got Int
		if err := json.Unmarshal([]byte(in), &got); err != nil || got != want {
			t.Errorf("Unmarshal(%s) = %d, %v; want %d", in, got, err, want)
		}
	}
	var i Int
	if err := json.Unmarshal([]byte(`"abc"`), &i); err == nil {
		t.Error("Unmarshal(\"abc\") succeeded, want an error")
	}
}
