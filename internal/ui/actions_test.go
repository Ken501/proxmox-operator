package ui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

// fakeWriter applies patches to its fakeKube's objects as the API server would.
type fakeWriter struct {
	kube      *fakeKube
	patches   []string
	events    []*corev1.Event
	conflicts int // how many patches come too late
	err       error
	eventErr  error
}

func (f *fakeWriter) Patch(_ context.Context, obj client.Object, patch client.Patch, _ ...client.PatchOption) error {
	if f.err != nil {
		return f.err
	}
	data, err := patch.Data(obj)
	if err != nil {
		return err
	}
	f.patches = append(f.patches, string(data))
	if f.conflicts > 0 {
		f.conflicts--
		// Meanwhile someone else named another VM.
		f.kube.pools[0].Annotations = map[string]string{v1alpha1.ReplaceAnnotation: "new"}
		return apierrors.NewConflict(schema.GroupResource{}, obj.GetName(), errors.New("too late"))
	}
	return nil
}

func (f *fakeWriter) Create(_ context.Context, obj client.Object, _ ...client.CreateOption) error {
	if f.eventErr != nil {
		return f.eventErr
	}
	f.events = append(f.events, obj.(*corev1.Event))
	return nil
}

// newActions returns a page with actions, seen by someone who may take them, and by someone who
// may only look.
func newActions(t *testing.T) (admin, viewer *browser, f *fakeWriter) {
	t.Helper()
	cfg := signInConfig("https://idp.example.com")
	cfg.ActionGroups = []string{"org:operators"}
	s, err := NewSignIn(cfg, logr.Discard())
	if err != nil {
		t.Fatal(err)
	}
	kube := operatorExample()
	kube.pools[0].ResourceVersion, kube.configs[0].ResourceVersion = "7", "8"
	kube.pools[0].Status.VMs = append(kube.pools[0].Status.VMs, v1alpha1.VMStatus{Name: "going", Phase: v1alpha1.VMPhaseDeleting},
		v1alpha1.VMStatus{Name: "10-0-0-9-worker", InitialName: "worker-abc", Phase: v1alpha1.VMPhaseReady})
	f = &fakeWriter{kube: kube}
	server := NewServer(example(), "", kube, s, logr.Discard())
	server.AllowActions(f)
	server.now = func() time.Time { return noon }
	h := server.Handler()
	s.remember("a", visitor{name: "alex", subject: "42", mayAct: true})
	s.remember("v", visitor{name: "kim", subject: "43"})
	return &browser{h, map[string]string{sessionCookie: "a"}}, &browser{h, map[string]string{sessionCookie: "v"}}, f
}

func (b *browser) post(body string, header map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "https://"+pageHost+"/api/actions", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	for k, v := range header {
		r.Header.Set(k, v)
	}
	for k, v := range b.cookies {
		r.AddCookie(&http.Cookie{Name: k, Value: v})
	}
	w := httptest.NewRecorder()
	b.h.ServeHTTP(w, r)
	return w
}

func TestActions(t *testing.T) {
	tests := []struct {
		name, body, annotation string // the annotation the pool has before
		code                   int
		patch                  string // of the annotations
		event                  string
	}{
		{"replace", `{"action":"replace","name":"workers","vm":"good"}`, "", 204, `{"pvekit.dev/replace":"good"}`, "alex asked on the web page to replace VM good"},
		{"replace one more", `{"action":"replace","name":"workers","vm":"good"}`, "bad, new", 204, `{"pvekit.dev/replace":"bad,new,good"}`, "alex asked on the web page to replace VM good"},
		{"replace it twice", `{"action":"replace","name":"workers","vm":"good"}`, "good", 409, "", ""},
		{"replace it by its first name too", `{"action":"replace","name":"workers","vm":"10-0-0-9-worker"}`, "worker-abc", 409, "", ""},
		{"replace one that is being deleted", `{"action":"replace","name":"workers","vm":"going"}`, "", 404, "", ""},
		{"replace one that doesn't exist", `{"action":"replace","name":"workers","vm":"other"}`, "", 404, "", ""},
		{"replace without a VM", `{"action":"replace","name":"workers"}`, "", 404, "", ""},
		{"replace several at once", `{"action":"replace","name":"workers","vm":"good,bad"}`, "", 404, "", ""},
		{"replace in another pool", `{"action":"replace","name":"other","vm":"good"}`, "", 404, "", ""},
		{"keep", `{"action":"keep","name":"workers","vm":"good"}`, "good", 204, `null`, "alex asked on the web page to keep VM good"},
		{"keep one of two", `{"action":"keep","name":"workers","vm":"good"}`, "bad,good", 204, `{"pvekit.dev/replace":"bad"}`, "alex asked on the web page to keep VM good"},
		{"keep one with its first name", `{"action":"keep","name":"workers","vm":"10-0-0-9-worker"}`, "worker-abc good", 204, `{"pvekit.dev/replace":"good"}`, "alex asked on the web page to keep VM 10-0-0-9-worker"},
		{"keep one that stays anyway", `{"action":"keep","name":"workers","vm":"good"}`, "", 409, "", ""},
		{"run again", `{"action":"rerun","name":"join"}`, "", 204, `{"pvekit.dev/rerun":"2030-01-02T12:00:00Z"}`, "alex asked on the web page to run it again on all its hosts"},
		{"run one again that doesn't exist", `{"action":"rerun","name":"other"}`, "", 404, "", ""},
		{"something else", `{"action":"delete","name":"workers"}`, "", 400, "", ""},
		{"with an unknown field", `{"action":"rerun","name":"join","playbook":"x"}`, "", 400, "", ""},
		{"no JSON", `replace`, "", 400, "", ""},
		{"too long", `{"action":"rerun","name":"` + strings.Repeat("x", 5000) + `"}`, "", 400, "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			admin, _, f := newActions(t)
			if tt.annotation != "" {
				f.kube.pools[0].Annotations = map[string]string{v1alpha1.ReplaceAnnotation: tt.annotation}
			}
			w := admin.post(tt.body, nil)
			if w.Code != tt.code {
				t.Fatalf("= %d %s, want %d", w.Code, w.Body, tt.code)
			}
			if tt.patch == "" {
				if len(f.patches)+len(f.events) != 0 {
					t.Errorf("it still did %v %v", f.patches, f.events)
				}
				return
			}
			var got struct {
				Spec, Status json.RawMessage
				Metadata     map[string]json.RawMessage
			}
			if err := json.Unmarshal([]byte(f.patches[0]), &got); err != nil || got.Spec != nil || got.Status != nil ||
				len(got.Metadata) != 2 || got.Metadata["resourceVersion"] == nil || string(got.Metadata["annotations"]) != tt.patch {
				t.Errorf("patch = %s, want only the annotation %s", f.patches[0], tt.patch)
			}
			e := f.events[0]
			if e.Message != tt.event || e.Namespace != metav1.NamespaceDefault || e.InvolvedObject.APIVersion != "pvekit.dev/v1alpha1" || e.InvolvedObject.Kind == "" || e.LastTimestamp.IsZero() {
				t.Errorf("event = %+v", e)
			}
		})
	}
}

func TestActionsAreOnlyForTheirGroups(t *testing.T) {
	const body = `{"action":"replace","name":"workers","vm":"good"}`
	admin, viewer, f := newActions(t)
	for name, r := range map[string]struct {
		w    *httptest.ResponseRecorder
		want int
	}{
		"someone who may only look": {viewer.post(body, nil), http.StatusForbidden},
		"nobody":                    {(&browser{admin.h, nil}).post(body, nil), http.StatusUnauthorized},
		"another website":           {admin.post(body, map[string]string{"Sec-Fetch-Site": "cross-site"}), http.StatusForbidden},
		"an old browser elsewhere":  {admin.post(body, map[string]string{"Origin": "https://evil.example.com"}), http.StatusForbidden},
		"a form":                    {admin.post(body, map[string]string{"Content-Type": "text/plain"}), http.StatusUnsupportedMediaType},
		"another method":            {admin.do(http.MethodGet, "/api/actions", nil), http.StatusNotFound},
	} {
		if r.w.Code != r.want {
			t.Errorf("%s = %d %s, want %d", name, r.w.Code, r.w.Body, r.want)
		}
	}
	if len(f.patches)+len(f.events) != 0 {
		t.Errorf("still did %v", f.patches)
	}
	if w := admin.do(http.MethodGet, "/api/map", nil); !strings.Contains(w.Body.String(), `"mayAct":true`) {
		t.Error("the page offers no actions to someone who may act")
	}
	if w := viewer.do(http.MethodGet, "/api/map", nil); !strings.Contains(w.Body.String(), `"mayAct":false`) {
		t.Error("the page offers actions to someone who may only look")
	}
}

func TestWithoutActions(t *testing.T) {
	s, err := NewSignIn(signInConfig("https://idp.example.com"), logr.Discard())
	if err != nil {
		t.Fatal(err)
	}
	s.remember("a", visitor{name: "alex", mayAct: true})
	b := &browser{NewServer(example(), "", operatorExample(), s, logr.Discard()).Handler(), map[string]string{sessionCookie: "a"}}
	if w := b.post(`{"action":"rerun","name":"join"}`, nil); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("an action where they are off = %d", w.Code)
	}
	if w := b.do(http.MethodGet, "/api/map", nil); !strings.Contains(w.Body.String(), `"mayAct":false`) {
		t.Error("the page offers actions where they are off")
	}
}

func TestActionsAtTheSameTime(t *testing.T) {
	const body = `{"action":"replace","name":"workers","vm":"good"}`
	admin, _, f := newActions(t)
	f.conflicts = 1
	if w := admin.post(body, nil); w.Code != http.StatusNoContent || len(f.patches) != 2 || !strings.Contains(f.patches[1], `"new,good"`) {
		t.Errorf("= %d with %v, want the other's VM kept", w.Code, f.patches)
	}
	admin, _, f = newActions(t)
	f.err = errors.New("dial tcp 10.0.0.1:443: refused")
	if w := admin.post(body, nil); w.Code != http.StatusBadGateway || strings.Contains(w.Body.String(), "10.0.0.1") || len(f.events) != 0 {
		t.Errorf("with a failing API server = %d %s", w.Code, w.Body)
	}
	f.err = apierrors.NewNotFound(schema.GroupResource{}, "workers")
	if w := admin.post(body, nil); w.Code != http.StatusNotFound {
		t.Errorf("deleted meanwhile = %d", w.Code)
	}
	f.err, f.eventErr = nil, io.ErrUnexpectedEOF
	if w := admin.post(body, nil); w.Code != http.StatusNoContent {
		t.Errorf("without an event = %d, but the action was done", w.Code)
	}
}

func TestActionsOnDeletedHostConfig(t *testing.T) {
	admin, _, f := newActions(t)
	at := metav1.NewTime(noon)
	f.kube.configs[0].DeletionTimestamp = &at
	if w := admin.post(`{"action":"rerun","name":"join"}`, nil); w.Code != http.StatusNotFound || len(f.patches) != 0 {
		t.Errorf("= %d with %v", w.Code, f.patches)
	}
}

// Someone sees what they did at once, not after the next look at the cluster.
func TestActionsShowAtOnce(t *testing.T) {
	admin, _, f := newActions(t)
	admin.do(http.MethodGet, "/api/map", nil)
	before := f.kube.calls
	admin.do(http.MethodGet, "/api/map", nil)
	if f.kube.calls != before {
		t.Fatal("the map isn't kept")
	}
	admin.post(`{"action":"replace","name":"workers","vm":"good"}`, nil)
	before = f.kube.calls
	f.kube.pools[0].Annotations = map[string]string{v1alpha1.ReplaceAnnotation: "good"}
	if w := admin.do(http.MethodGet, "/api/map", nil); f.kube.calls == before || strings.Count(w.Body.String(), `"named":true`) != 1 {
		t.Errorf("the page doesn't show it: %s", w.Body)
	}
}

func TestSignInActionGroups(t *testing.T) {
	for name, tt := range map[string]struct {
		groups []string
		code   int
		mayAct bool
	}{
		"looking":        {[]string{"org:admins"}, http.StatusSeeOther, false},
		"acting only":    {[]string{"org:operators"}, http.StatusSeeOther, true},
		"both":           {[]string{"org:operators", "org:admins"}, http.StatusSeeOther, true},
		"none":           {[]string{"other"}, http.StatusForbidden, false},
		"an empty group": {[]string{""}, http.StatusForbidden, false},
	} {
		t.Run(name, func(t *testing.T) {
			p := newIDP(t)
			p.claims = map[string]any{"groups": tt.groups}
			cfg := signInConfig(p.URL)
			cfg.ActionGroups = []string{"org:operators", ""}
			s, err := NewSignIn(cfg, logr.Discard())
			if err != nil {
				t.Fatal(err)
			}
			s.http = p.Client()
			b := &browser{NewServer(example(), "", nil, s, logr.Discard()).Handler(), map[string]string{}}
			if w := b.do(http.MethodGet, "/auth/callback?code=good&state="+b.begin(t, p), nil); w.Code != tt.code {
				t.Fatalf("= %d, want %d", w.Code, tt.code)
			}
			for _, v := range s.sessions {
				if v.mayAct != tt.mayAct || v.name != "alex" || v.subject != "42" {
					t.Errorf("signed in as %+v", v.visitor)
				}
			}
		})
	}
}

// fakePower records what it was asked for.
type fakePower struct {
	asked  []string
	waited int
	err    error
	task   error // how the task ends
}

func (f *fakePower) WaitTask(context.Context, string, time.Duration) error {
	f.waited++
	return f.task
}

func (f *fakePower) Power(_ context.Context, node string, vmid int, container bool, a proxmox.PowerAction) (string, error) {
	f.asked = append(f.asked, fmt.Sprint(node, " ", vmid, " ", container, " ", a))
	return "UPID:x", f.err
}

func newPower(t *testing.T) (admin, viewer *browser, pve *fakePVE, f *fakePower) {
	t.Helper()
	cfg := signInConfig("https://idp.example.com")
	cfg.ActionGroups = []string{"org:operators"}
	s, err := NewSignIn(cfg, logr.Discard())
	if err != nil {
		t.Fatal(err)
	}
	guest := func(id proxmox.Int, name, kind, node, status string) proxmox.Resource {
		return proxmox.Resource{Type: kind, VMID: id, Name: name, Node: node, Status: status}
	}
	pve = &fakePVE{
		resources: []proxmox.Resource{guest(1, "web", "qemu", "pve1", "running"), guest(2, "dns", "lxc", "pve1", "running"), guest(3, "old", "qemu", "pve1", "stopped"),
			guest(4, "base", "qemu", "pve1", "stopped"), guest(5, "copied", "qemu", "pve1", "running"), guest(6, "far", "qemu", "pve2", "running")},
		status: []proxmox.ClusterStatus{{Type: "cluster", Name: "example", Quorate: 1}, {Type: "node", Name: "pve1", Online: 1}, {Type: "node", Name: "pve2"}},
	}
	pve.resources[3].Template = 1
	pve.resources[4].Lock = "backup"
	f = &fakePower{}
	server := NewServer(pve, "", nil, s, logr.Discard())
	server.AllowPower(f)
	h := server.Handler()
	s.remember("a", visitor{name: "alex", mayAct: true})
	s.remember("v", visitor{name: "kim"})
	return &browser{h, map[string]string{sessionCookie: "a"}}, &browser{h, map[string]string{sessionCookie: "v"}}, pve, f
}

func TestPower(t *testing.T) {
	for name, tt := range map[string]struct {
		body string
		code int
		want string
	}{
		"start":                         {`{"action":"start","name":"old","id":3}`, 204, "pve1 3 false start"},
		"restart":                       {`{"action":"reboot","name":"web","id":1}`, 204, "pve1 1 false reboot"},
		"shut down a container":         {`{"action":"shutdown","name":"dns","id":2}`, 204, "pve1 2 true shutdown"},
		"stop":                          {`{"action":"stop","name":"web","id":1}`, 204, "pve1 1 false stop"},
		"start one that runs":           {`{"action":"start","name":"web","id":1}`, 409, ""},
		"stop one that is stopped":      {`{"action":"stop","name":"old","id":3}`, 409, ""},
		"start a template":              {`{"action":"start","name":"base","id":4}`, 404, ""},
		"stop one that is backed up":    {`{"action":"stop","name":"copied","id":5}`, 409, ""},
		"stop one on a node that's off": {`{"action":"stop","name":"far","id":6}`, 409, ""},
		"another guest with its ID":     {`{"action":"stop","name":"was-here","id":1}`, 404, ""},
		"only a name":                   {`{"action":"stop","name":"web"}`, 404, ""},
		"another power action":          {`{"action":"reset","name":"web","id":1}`, 400, ""},
		"the operator's, turned off":    {`{"action":"replace","name":"workers","vm":"good"}`, 400, ""},
	} {
		t.Run(name, func(t *testing.T) {
			admin, _, _, f := newPower(t)
			if w := admin.post(tt.body, nil); w.Code != tt.code || strings.Join(f.asked, ",") != tt.want {
				t.Errorf("= %d %s after %q, want %d after %q", w.Code, w.Body, f.asked, tt.code, tt.want)
			}
		})
	}
}

func TestPowerIsOnlyForItsGroups(t *testing.T) {
	const stop = `{"action":"stop","name":"web","id":1}`
	admin, viewer, pve, f := newPower(t)
	if w := viewer.post(stop, nil); w.Code != http.StatusForbidden || len(f.asked) != 0 {
		t.Errorf("someone who may only look = %d", w.Code)
	}
	if w := viewer.do(http.MethodGet, "/api/map", nil); !strings.Contains(w.Body.String(), `"mayPower":false`) {
		t.Error("the page offers them the actions")
	}
	if w := admin.do(http.MethodGet, "/api/map", nil); !strings.Contains(w.Body.String(), `"mayAct":false,"mayPower":true`) {
		t.Errorf("the page offers the wrong actions: %s", w.Body)
	}
	if w := admin.post(`{"action":"stop","name":"copied","id":5}`, nil); !strings.Contains(w.Body.String(), "locked: backup") {
		t.Errorf("a guest that is backed up: %s, want to know why", w.Body)
	}
	// The page is some seconds old. Meanwhile another guest got the ID.
	pve.resources[0].Name = "new"
	if w := admin.post(stop, nil); w.Code != http.StatusNotFound || len(f.asked) != 0 {
		t.Errorf("a guest that changed meanwhile = %d after %v", w.Code, f.asked)
	}
	pve.resources[0].Name = "web"
	pve.err = errors.New("no answer")
	if w := admin.post(stop, nil); w.Code != http.StatusBadGateway || len(f.asked) != 0 {
		t.Errorf("while Proxmox can't be read = %d after %v", w.Code, f.asked)
	}
	pve.err = nil
	f.err = &proxmox.APIError{StatusCode: http.StatusForbidden, Message: "Permission check failed (/vms/1, VM.PowerMgmt)"}
	if w := admin.post(stop, nil); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "VM.PowerMgmt") {
		t.Errorf("without the right = %d %s", w.Code, w.Body)
	}
	f.err = errors.New("dial tcp 10.0.0.1:8006: refused")
	if w := admin.post(stop, nil); w.Code != http.StatusBadGateway || strings.Contains(w.Body.String(), "10.0.0.1") {
		t.Errorf("without an answer = %d %s", w.Code, w.Body)
	}

	admin, _, _ = newActions(t)
	if w := admin.post(stop, nil); w.Code != http.StatusBadRequest {
		t.Errorf("where only the operator's actions are on = %d", w.Code)
	}
	if w := admin.do(http.MethodGet, "/api/map", nil); !strings.Contains(w.Body.String(), `"mayAct":true,"mayPower":false`) {
		t.Error("the page offers to stop guests where that is off")
	}
}

// Proxmox accepts a start or stop, and then it can still fail.
func TestPowerThatFails(t *testing.T) {
	lock := &proxmox.TaskError{ExitStatus: "can't lock file '/var/lock/qemu-server/lock-1.conf' - got timeout"}
	for name, tt := range map[string]struct {
		body   string
		task   error
		code   int
		says   string
		waited int
	}{
		"it works":            {`{"action":"stop","name":"web","id":1}`, nil, 204, "", 1},
		"another task has it": {`{"action":"stop","name":"web","id":1}`, lock, 409, "another task still works on it", 1},
		"it can't start":      {`{"action":"start","name":"old","id":3}`, &proxmox.TaskError{ExitStatus: "no space left"}, 409, "couldn't do it: no space left", 1},
		"it takes longer":     {`{"action":"start","name":"old","id":3}`, context.DeadlineExceeded, 204, "", 1},
		"a shutdown may take": {`{"action":"shutdown","name":"web","id":1}`, lock, 204, "", 0},
		"so may a restart":    {`{"action":"reboot","name":"web","id":1}`, lock, 204, "", 0},
	} {
		t.Run(name, func(t *testing.T) {
			admin, _, _, f := newPower(t)
			f.task = tt.task
			w := admin.post(tt.body, nil)
			if w.Code != tt.code || !strings.Contains(w.Body.String(), tt.says) || f.waited != tt.waited {
				t.Errorf("= %d %q, waited %d times; want %d with %q, %d", w.Code, w.Body, f.waited, tt.code, tt.says, tt.waited)
			}
		})
	}
}
