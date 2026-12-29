package proxmox

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"
)

// apiNode stands in for the API of one Proxmox node.
type apiNode struct {
	*httptest.Server
	mu sync.Mutex
	// nodes are the cluster's nodes as this one sees them: "pve1", or "pve1!" when offline.
	nodes string
	// answer, when set, answers everything but the checks.
	answer http.HandlerFunc
	// status, when set, is the answer to checks.
	status int
	checks int
	// got are the other requests.
	got []string
}

func newAPINode(t *testing.T, nodes string) *apiNode {
	n := &apiNode{nodes: nodes}
	n.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.mu.Lock()
		defer n.mu.Unlock()
		if r.URL.Query().Get("type") == string(ResourceNode) {
			n.checks++
			if n.status != 0 {
				w.WriteHeader(n.status)
				return
			}
			var rs []string
			for name := range strings.FieldsSeq(n.nodes) {
				status := "online"
				if strings.HasSuffix(name, "!") {
					status = "offline"
				}
				rs = append(rs, fmt.Sprintf(`{"type":"node","node":%q,"status":%q}`, strings.TrimSuffix(name, "!"), status))
			}
			_, _ = fmt.Fprintf(w, `{"data":[%s]}`, strings.Join(rs, ","))
			return
		}
		n.got = append(n.got, r.Method+" "+strings.TrimPrefix(r.URL.Path, "/api2/json"))
		if n.answer != nil {
			n.answer(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"data":"UPID:x"}`))
	}))
	t.Cleanup(n.Close)
	return n
}

func (n *apiNode) requests() string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return strings.Join(n.got, ", ")
}

func clientFor(t *testing.T, nodes ...*apiNode) *Client {
	t.Helper()
	cfg := Config{TokenID: "operator@pve!k8s", TokenSecret: "s3cret", URL: nodes[0].URL}
	for _, n := range nodes[1:] {
		cfg.FallbackURLs = append(cfg.FallbackURLs, n.URL)
	}
	c, err := NewClient(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// cut ends the connection without an answer, like a node that dies.
func cut(w http.ResponseWriter, _ *http.Request) {
	conn, _, err := http.NewResponseController(w).Hijack()
	if err == nil {
		_ = conn.Close()
	}
}

// down stops a node. A request on a connection that is still open could have arrived, so it
// wouldn't be tried elsewhere: those are closed, too.
func down(c *Client, n *apiNode) {
	c.http.CloseIdleConnections()
	n.Close()
}

func noQuorum(w http.ResponseWriter, _ *http.Request) {
	conn, _, err := http.NewResponseController(w).Hijack()
	if err == nil {
		_, _ = conn.Write([]byte("HTTP/1.1 500 cluster not ready - no quorum?\r\nContent-Length: 0\r\n\r\n"))
		_ = conn.Close()
	}
}

const all = "pve1 pve2 pve3"

// A node that is down: everything goes to the next one, also changes, as they can't have
// arrived. It stays there when the first one is back.
func TestAddressDown(t *testing.T) {
	first, second := newAPINode(t, all), newAPINode(t, "pve1! pve2 pve3")
	c := clientFor(t, first, second)
	var lines []string
	ctx := logr.NewContext(t.Context(), funcr.New(func(_, args string) { lines = append(lines, args) }, funcr.Options{}))
	if _, err := c.StartVM(ctx, "pve2", 100); err != nil {
		t.Fatal(err)
	}
	down(c, first) // the check was a moment ago, so the request itself finds out
	for range 3 {
		if _, err := c.StartVM(ctx, "pve2", 101); err != nil {
			t.Fatal(err)
		}
	}
	if got, want := first.requests(), "POST /nodes/pve2/qemu/100/status/start"; got != want {
		t.Errorf("first got %q, want %q", got, want)
	}
	if got, want := second.requests(), strings.Repeat(", POST /nodes/pve2/qemu/101/status/start", 3)[2:]; got != want {
		t.Errorf("second got %q, want %q", got, want)
	}
	if second.checks != 1 {
		t.Errorf("%d checks of the second address, want 1", second.checks)
	}
	if len(lines) != 1 || !strings.Contains(lines[0], "using another address") || !strings.Contains(lines[0], second.Listener.Addr().String()) {
		t.Errorf("log = %q, want one line about the switch", lines)
	}
	if strings.Contains(strings.Join(lines, ""), "s3cret") {
		t.Errorf("the token is in the log: %q", lines)
	}
}

// Nothing is sent twice when it may have arrived: a VM would be cloned twice. The next
// request goes to the other address.
func TestAddressLostAnswer(t *testing.T) {
	first, second := newAPINode(t, all), newAPINode(t, all)
	first.answer = cut
	c := clientFor(t, first, second)
	if _, err := c.CloneVM(t.Context(), "pve1", 9000, CloneOptions{NewID: 100}); err == nil {
		t.Fatal("no error for a request without an answer")
	}
	if got := first.requests() + "|" + second.requests(); got != "POST /nodes/pve1/qemu/9000/clone|" {
		t.Fatalf("requests = %q, want the clone once", got)
	}
	first.status = http.StatusBadGateway
	if _, err := c.StartVM(t.Context(), "pve2", 101); err != nil {
		t.Fatal(err)
	}
	if got, want := second.requests(), "POST /nodes/pve2/qemu/101/status/start"; got != want {
		t.Errorf("second got %q, want %q", got, want)
	}
}

// Which address is used, by what the first one says to a check.
func TestAddressCheck(t *testing.T) {
	tests := []struct {
		name          string
		first, second string
		firstStatus   int
		secondStatus  int
		want          int    // 1 or 2; 0 for none
		wantErr       string // with 0
	}{
		{name: "all well", first: all, second: all, want: 1},
		{name: "one node down", first: "pve1 pve2 pve3!", second: all, want: 1},
		{name: "lost contact with the others", first: "pve1 pve2! pve3!", second: "pve1! pve2 pve3", want: 2},
		{name: "one of two", first: "pve1 pve2!", second: "pve1! pve2", want: 1},
		{name: "wrong token", first: all, firstStatus: 401, second: all, want: 1},
		{name: "a proxy without its node", first: all, firstStatus: 502, second: all, want: 2},
		{name: "none has contact", first: "pve1 pve2! pve3!", second: "pve1! pve2 pve3!", wantErr: "it only reaches 1 of the cluster's 3 nodes"},
		{name: "the other one refuses", first: all, firstStatus: 502, second: all, secondStatus: 401, wantErr: "401 Unauthorized"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			first, second := newAPINode(t, tt.first), newAPINode(t, tt.second)
			first.status, second.status = tt.firstStatus, tt.secondStatus
			c := clientFor(t, first, second)
			_, err := c.StartVM(t.Context(), "pve3", 100)
			got := 0
			if first.requests() != "" {
				got++
			}
			if second.requests() != "" {
				got += 2
			}
			if got != tt.want {
				t.Errorf("address %d was used, want %d (error %v)", got, tt.want, err)
			}
			if (err != nil) != (tt.want == 0) || err != nil && !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("error = %v, want %q", err, tt.wantErr)
			}
		})
	}
}

// Another cluster has none of the operator's VMs: it must not be asked instead.
func TestAddressOtherCluster(t *testing.T) {
	first, second := newAPINode(t, all), newAPINode(t, "other1 other2")
	c := clientFor(t, first, second)
	if _, err := c.StartVM(t.Context(), "pve1", 100); err != nil {
		t.Fatal(err)
	}
	down(c, first)
	if _, err := c.StartVM(t.Context(), "pve1", 100); err == nil || !strings.Contains(err.Error(), "another Proxmox cluster") {
		t.Errorf("error = %v, want one about another cluster", err)
	}
	if got := second.requests(); got != "" {
		t.Errorf("the other cluster got %q", got)
	}
}

// A node that loses contact later is noticed: by its answer to a change, or by the check
// every 30 seconds.
func TestAddressLosesContact(t *testing.T) {
	first, second := newAPINode(t, all), newAPINode(t, all)
	c := clientFor(t, first, second)
	first.answer = noQuorum
	if _, err := c.StartVM(t.Context(), "pve2", 100); err == nil || !strings.Contains(err.Error(), "no quorum") {
		t.Fatalf("error = %v, want the one from Proxmox", err)
	}
	first.nodes = "pve1 pve2! pve3!"
	if _, err := c.StartVM(t.Context(), "pve2", 100); err != nil || second.requests() == "" {
		t.Errorf("error = %v, second got %q; want the request there", err, second.requests())
	}

	second.nodes, first.nodes, first.answer = "pve1! pve2 pve3!", all, nil
	c.addresses.checked = time.Now().Add(-checkEvery)
	before := first.requests()
	if _, err := c.StartVM(t.Context(), "pve2", 100); err != nil || first.requests() == before {
		t.Errorf("error = %v, first got %q; want the request there", err, first.requests())
	}
}

// With no address left, every request fails at once for a few seconds, and then it is
// tried again.
func TestAddressNone(t *testing.T) {
	first, second := newAPINode(t, all), newAPINode(t, all)
	first.status, second.status = 502, 503
	c := clientFor(t, first, second)
	for range 5 {
		_, err := c.StartVM(t.Context(), "pve1", 100)
		if err == nil || !strings.Contains(err.Error(), first.Listener.Addr().String()) || !strings.Contains(err.Error(), second.Listener.Addr().String()) {
			t.Fatalf("error = %v, want one with both addresses", err)
		}
	}
	if first.checks != 1 || second.checks != 1 {
		t.Errorf("%d and %d checks, want 1 each", first.checks, second.checks)
	}
	second.status = 0
	c.addresses.failed = time.Now().Add(-checkAgain)
	if _, err := c.StartVM(t.Context(), "pve1", 100); err != nil {
		t.Error(err)
	}
}

// An answer such as 403 is the answer: it isn't asked for elsewhere.
func TestAddressRefusal(t *testing.T) {
	first, second := newAPINode(t, all), newAPINode(t, all)
	first.answer = func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) }
	c := clientFor(t, first, second)
	for range 2 {
		if _, err := c.StartVM(t.Context(), "pve1", 100); !IsStatus(err, http.StatusForbidden) {
			t.Errorf("error = %v, want the 403", err)
		}
	}
	if first.checks != 1 || second.checks != 0 || second.requests() != "" {
		t.Errorf("checks %d and %d, second got %q; want 1, 0 and nothing", first.checks, second.checks, second.requests())
	}
}

// With one address nothing changes: no checks.
func TestAddressSingle(t *testing.T) {
	only := newAPINode(t, "pve1 pve2! pve3!")
	c := clientFor(t, only, only)
	if _, err := c.StartVM(t.Context(), "pve1", 100); err != nil || only.checks != 0 {
		t.Errorf("error = %v, %d checks; want neither", err, only.checks)
	}
}

// Many requests at once while the address fails: one check is enough for all.
func TestAddressConcurrent(t *testing.T) {
	first, second := newAPINode(t, all), newAPINode(t, all)
	first.status = 502
	c := clientFor(t, first, second)
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			if _, err := c.UploadISO(t.Context(), "pve1", "local", "x.iso", []byte("x")); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if first.checks != 1 || second.checks != 1 {
		t.Errorf("%d and %d checks, want 1 each", first.checks, second.checks)
	}
}

func TestFallbackURLs(t *testing.T) {
	_, err := NewClient(Config{URL: "https://pve1.example.com:8006", FallbackURLs: []string{"http://pve2.example.com:8006"}, TokenID: "u@pam!t", TokenSecret: "s"})
	if err == nil || !strings.Contains(err.Error(), "must start with https://") {
		t.Errorf("error = %v, want one about the unencrypted address", err)
	}
	if u, err := baseURL("https://pve1.example.com:8006/path?x=y"); err != nil || *u != (url.URL{Scheme: "https", Host: "pve1.example.com:8006", Path: "/api2/json"}) {
		t.Errorf("baseURL = %v, %v", u, err)
	}
}
