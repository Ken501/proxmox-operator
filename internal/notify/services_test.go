package notify

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/events"
)

// send posts one warning and one normal event together, and returns the message's body.
func send(t *testing.T, svc service, f Format, text string) (body string, r *http.Request) {
	t.Helper()
	got := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
		b, _ := io.ReadAll(req.Body)
		r = req
		got <- string(b)
	}))
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL + "/hook")
	u.User = url.UserPassword("me", "secret")
	n := newNotifier(svc, u)
	if err := n.SetFormat(f); err != nil {
		t.Fatal(err)
	}
	n.gather = 50 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	rec := n.Recorder(&events.FakeRecorder{}, clientgoscheme.Scheme, true)
	rec.Eventf(pod, nil, corev1.EventTypeWarning, "Failed", "x", "%s", text)
	rec.Eventf(pod, nil, corev1.EventTypeNormal, "Ready", "x", "it's up")
	go func() { _ = n.Start(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return receive(t, got), r
}

func TestSlack(t *testing.T) {
	body, _ := send(t, slack, Format{Content: "<!subteam^S1>"}, "no space <!channel> on a&b @here")
	var m slackMessage
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		t.Fatal(err)
	}
	if len(m.Blocks) != 3 || m.Blocks[0].Text.Text != "<!subteam^S1>" {
		t.Fatalf("blocks = %+v", m.Blocks)
	}
	if want := ":red_circle: *Pod web_1: Failed*\nno space &lt;!channel&gt; on a&amp;b @here"; m.Blocks[1].Text.Text != want {
		t.Errorf("warning = %q, want %q", m.Blocks[1].Text.Text, want)
	}
	if !strings.HasPrefix(m.Blocks[2].Text.Text, ":large_green_circle: *Pod web_1: Ready*") {
		t.Errorf("normal event = %q", m.Blocks[2].Text.Text)
	}
	for _, b := range m.Blocks {
		if b.Type != "section" || b.Text.Type != "mrkdwn" || !b.Text.Verbatim {
			t.Errorf("block = %+v", b)
		}
	}
	if m.Text != "<!subteam^S1>\nPod web_1: Failed\nPod web_1: Ready" {
		t.Errorf("text = %q", m.Text)
	}
}

// A section takes 3000 characters, also after escaping and with everything as long as it gets.
func TestSlackLimits(t *testing.T) {
	body, _ := send(t, slack, Format{Content: strings.Repeat("c", 5000), Title: strings.Repeat("t", 5000)}, strings.Repeat("<", 5000))
	var m slackMessage
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		t.Fatal(err)
	}
	for _, b := range m.Blocks {
		if n := len([]rune(b.Text.Text)); n > 3000 {
			t.Errorf("a block has %d characters", n)
		}
	}
}

func TestPlainJSON(t *testing.T) {
	body, r := send(t, plainJSON, Format{}, "no_space *here* <b>")
	var m struct {
		Content       *string
		Notifications []map[string]any
	}
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		t.Fatal(err)
	}
	if m.Content != nil || len(m.Notifications) != 2 {
		t.Fatalf("message = %s", body)
	}
	n := m.Notifications[0]
	if _, err := time.Parse(time.RFC3339, n["time"].(string)); err != nil {
		t.Error(err)
	}
	delete(n, "time")
	want := map[string]any{"kind": "Pod", "name": "web_1", "reason": "Failed", "warning": true, "title": "Pod web_1: Failed", "message": "no_space *here* <b>"}
	for k, v := range want {
		if n[k] != v {
			t.Errorf("%s = %v, want %v", k, n[k], v)
		}
	}
	if len(n) != len(want) {
		t.Errorf("fields = %v", n)
	}
	if user, password, ok := r.BasicAuth(); !ok || user != "me" || password != "secret" {
		t.Error("the login of the URL wasn't sent")
	}
}

func TestWebhookURLs(t *testing.T) {
	for _, c := range []struct {
		service, url string
		ok           bool
	}{
		{"slack", "https://hooks.slack.com/services/T1/B1/secret-token", true},
		{"slack", "http://hooks.slack.com/services/T1/B1/secret-token", false},
		{"slack", "https://example.com/services/T1/B1/secret-token", false},
		{"slack", "https://hooks.slack.com/workflows/secret-token", false},
		{"json", "https://example.com/secret-token", true},
		{"json", "http://n8n.example:5678/secret-token", true},
		{"json", "ftp://example.com/secret-token", false},
		{"json", "/secret-token", false},
	} {
		_, err := New(c.service, c.url)
		if (err == nil) != c.ok || err != nil && strings.Contains(err.Error(), "secret-token") {
			t.Errorf("New(%q, %q) = %v", c.service, c.url, err)
		}
	}
}
