package proxmox

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"
)

func TestNewClientValidatesConfig(t *testing.T) {
	tests := []struct {
		name    string
		cfg     Config
		wantErr string
	}{
		{"no URL", Config{TokenID: "u@pam!t", TokenSecret: "s"}, "URL is required"},
		{"bad scheme", Config{URL: "pve.example.com", TokenID: "u@pam!t", TokenSecret: "s"}, "must start with https://"},
		{"unencrypted", Config{URL: "http://pve.example.com:8006", TokenID: "u@pam!t", TokenSecret: "s"}, "must start with https://"},
		{"unencrypted to an address", Config{URL: "http://192.0.2.10:8006", TokenID: "u@pam!t", TokenSecret: "s"}, "must start with https://"},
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

// Mixing up the keys of the Secret must not put the token secret in the log.
func TestNewClientHidesSecret(t *testing.T) {
	const secret = "12345678-aaaa-bbbb-cccc-1234567890ab"
	_, err := NewClient(Config{URL: "https://pve.example.com", TokenID: secret, TokenSecret: "u@pam!t"})
	if err == nil || strings.Contains(err.Error(), secret) {
		t.Fatalf("NewClient error = %v, want one without the secret", err)
	}
}

// The token doesn't follow a redirect.
func TestNoRedirect(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/elsewhere" {
			t.Errorf("followed the redirect, with Authorization %q", r.Header.Get("Authorization"))
		}
		http.Redirect(w, r, "/elsewhere", http.StatusFound)
	})
	if _, err := c.Resources(context.Background(), ResourceVM); !IsStatus(err, http.StatusFound) {
		t.Errorf("error = %v, want the status %d", err, http.StatusFound)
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

// A guest decides what its agent answers, so less of that is read.
func TestResponseLimits(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, `{"data":{"description":%q,"result":[]}}`, strings.Repeat("x", maxAgentResponse))
	})
	if _, err := c.GuestNetworkInterfaces(t.Context(), "pve1", 100); err == nil || !strings.Contains(err.Error(), "larger than 2 MiB") {
		t.Errorf("guest agent: error = %v, want one about the size", err)
	}
	if _, err := c.VMConfig(t.Context(), "pve1", 100); err != nil {
		t.Errorf("another response of that size: %v", err)
	}
}

func TestShorten(t *testing.T) {
	if got := shorten("too busy"); got != "too busy" {
		t.Errorf("shorten = %q", got)
	}
	// The cut is in the middle of a character.
	got := shorten("x" + strings.Repeat("é", maxMessage))
	if len(got) > maxMessage+len("…") || !utf8.ValidString(got) || !strings.HasSuffix(got, "é…") {
		t.Errorf("shorten returned %d bytes ending in %q", len(got), got[len(got)-6:])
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

// The log names each request, but never its parameters or the token.
func TestRequestLog(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		_, _ = w.Write([]byte(`{"data":[]}`))
	})
	for verbosity, want := range map[int][]string{
		0: nil,
		1: {`"method"="POST" "path"="/nodes/pve1/qemu/100/config" "status"=403`},
		2: {`"method"="POST"`, `"method"="GET" "path"="/cluster/resources" "status"=200`},
	} {
		var lines []string
		log := funcr.New(func(_, args string) { lines = append(lines, args) }, funcr.Options{Verbosity: verbosity})
		ctx := logr.NewContext(context.Background(), log)
		if _, err := c.Resources(ctx, ResourceVM); err != nil {
			t.Fatal(err)
		}
		if _, err := c.UpdateVMConfig(ctx, "pve1", 100, url.Values{"cipassword": {"hunter2"}}); err == nil {
			t.Fatal("no error for a 403")
		}
		got := strings.Join(lines, "\n")
		if len(lines) != len(want) {
			t.Errorf("verbosity %d: %d lines, want %d:\n%s", verbosity, len(lines), len(want), got)
		}
		for _, w := range want {
			if !strings.Contains(got, w) {
				t.Errorf("verbosity %d: no %s in:\n%s", verbosity, w, got)
			}
		}
		for _, secret := range []string{"s3cret", "hunter2", "cipassword"} {
			if strings.Contains(got, secret) {
				t.Errorf("the log has %q:\n%s", secret, got)
			}
		}
	}
}

func TestUsage(t *testing.T) {
	var asked []string
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.Method+" "+r.URL.String())
		_, _ = w.Write([]byte(`{"data":[{"time":60},{"time":120,"cpu":0.5,"maxcpu":4,"mem":"7","netin":null}]}`))
	})
	ss, err := c.NodeUsage(context.Background(), "pve1", "hour")
	if err != nil || len(ss) != 2 || ss[0].CPU != nil || ss[1].Time != 120 || *ss[1].CPU != 0.5 || *ss[1].Mem != 7 || ss[1].NetIn != nil {
		t.Errorf("samples = %+v, %v", ss, err)
	}
	if _, err := c.GuestUsage(context.Background(), "pve1", "lxc", 101, "week"); err != nil {
		t.Error(err)
	}
	want := []string{"GET /api2/json/nodes/pve1/rrddata?cf=AVERAGE&timeframe=hour", "GET /api2/json/nodes/pve1/lxc/101/rrddata?cf=AVERAGE&timeframe=week"}
	if !slices.Equal(asked, want) {
		t.Errorf("asked %q, want %q", asked, want)
	}
}
