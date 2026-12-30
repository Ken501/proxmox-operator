package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/events"
)

func env(values map[string]string) func(string) string {
	return func(name string) string { return values[name] }
}

func TestWebhooks(t *testing.T) {
	const first, second = "https://discord.com/api/webhooks/1/secret-token", "https://example.com/secret-token"
	for _, c := range []struct {
		name, events, more string
		env                map[string]string
		want               string // name type events, of each
		err                string
	}{
		{name: "none", events: "failures", more: "[]"},
		{name: "the first alone, as before", events: "all", more: "[]", env: map[string]string{"NOTIFICATIONS_WEBHOOK_URL": first}, want: "default discord all"},
		{name: "two", events: "all", more: `[{"name":"own","type":"json"}]`, env: map[string]string{"NOTIFICATIONS_WEBHOOK_URL": first, "NOTIFICATIONS_WEBHOOK_URL_0": second},
			want: "default discord all, own json failures"},
		{name: "only the list", events: "failures", more: `[{"name":"a","events":"all"},{"name":"b","type":"slack"}]`, want: "a discord all, b slack failures"},
		{name: "a name twice", events: "failures", more: `[{"name":"a"},{"name":"a"}]`, err: "name of its own"},
		{name: "the first one's name", events: "failures", more: `[{"name":"default"}]`, env: map[string]string{"NOTIFICATIONS_WEBHOOK_URL": first}, err: "name of its own"},
		{name: "no name", events: "failures", more: `[{"type":"json"}]`, err: "name of its own"},
		{name: "unknown events", events: "failures", more: `[{"name":"a","events":"some"}]`, err: "use failures or all"},
		{name: "unknown events of the first", events: "some", more: "[]", env: map[string]string{"NOTIFICATIONS_WEBHOOK_URL": first}, err: "use failures or all"},
		{name: "unknown field", events: "failures", more: `[{"name":"a","url":"https://example.com"}]`, err: "--notifications-webhooks"},
	} {
		hooks, err := webhooks("discord", c.events, "{}", c.more, env(c.env))
		if c.err != "" {
			if err == nil || !strings.Contains(err.Error(), c.err) || strings.Contains(err.Error(), "secret-token") {
				t.Errorf("%s: error = %v, want one with %q", c.name, err, c.err)
			}
			continue
		}
		got := []string{}
		for _, h := range hooks {
			got = append(got, h.Name+" "+h.Type+" "+h.Events)
		}
		if err != nil || strings.Join(got, ", ") != c.want {
			t.Errorf("%s: %v, %v; want %s", c.name, got, err, c.want)
		}
	}
}

func TestWebhookNotifier(t *testing.T) {
	const u = "https://example.com/secret-token"
	if n, err := (webhook{Name: "a", Type: "json"}).notifier(); n != nil || err == nil {
		t.Errorf("without a URL: %v, %v", n, err)
	}
	if n, err := (webhook{Name: "a", Type: "slack", url: u}).notifier(); n != nil || err == nil || strings.Contains(err.Error(), "secret-token") {
		t.Errorf("not Slack's URL: %v, %v", n, err)
	}
	for _, bad := range []map[string]any{{"titel": "x"}, {"title": "{{ .No"}} {
		if n, err := (webhook{Name: "a", Type: "json", url: u, Format: bad}).notifier(); n == nil || err == nil {
			t.Errorf("format %v: %v, %v; want the default format", bad, n, err)
		}
	}
	if n, err := (webhook{Name: "a", Type: "json", url: u, Format: map[string]any{"title": "{{ .Name }}", "username": ""}}).notifier(); n == nil || err != nil || n.Name != "a" {
		t.Errorf("notifier = %v, %v", n, err)
	}
}

// Each webhook gets what it asks for, also while another one doesn't answer.
func TestWebhooksApart(t *testing.T) {
	got := make(chan string, 10)
	receive := func(name string) string {
		s := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			var body struct{ Notifications []struct{ Reason string } }
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			for _, n := range body.Notifications {
				got <- name + " " + n.Reason
			}
		}))
		t.Cleanup(s.Close)
		return s.URL
	}
	stop := make(chan struct{})
	stuck := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-stop }))
	t.Cleanup(stuck.Close)
	t.Cleanup(func() { close(stop) })
	hooks, err := webhooks("json", "all", "{}", `[{"name":"failures","type":"json"},{"name":"all","type":"json","events":"all"}]`,
		env(map[string]string{"NOTIFICATIONS_WEBHOOK_URL": stuck.URL, "NOTIFICATIONS_WEBHOOK_URL_0": receive("failures"), "NOTIFICATIONS_WEBHOOK_URL_1": receive("all")}))
	if err != nil {
		t.Fatal(err)
	}
	fake := events.NewFakeRecorder(10)
	var recorder events.EventRecorder = fake
	for _, h := range hooks {
		n, err := h.notifier()
		if err != nil {
			t.Fatal(err)
		}
		recorder = n.Recorder(recorder, clientgoscheme.Scheme, h.Events == "all")
		go func() { _ = n.Start(t.Context()) }()
	}
	node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "a"}}
	recorder.Eventf(node, nil, corev1.EventTypeNormal, "Good", "Test", "fine")
	recorder.Eventf(node, nil, corev1.EventTypeWarning, "Bad", "Test", "broken")
	if len(fake.Events) != 2 {
		t.Errorf("%d events in Kubernetes, want 2", len(fake.Events))
	}
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	seen := map[string]int{}
	for range 3 {
		select {
		case m := <-got:
			seen[m]++
		case <-ctx.Done():
			t.Fatalf("only got %v", seen)
		}
	}
	if seen["failures Bad"] != 1 || seen["all Good"] != 1 || seen["all Bad"] != 1 {
		t.Errorf("got %v", seen)
	}
}
