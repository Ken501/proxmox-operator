package notify

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/events"
)

// start runs a notifier against a fake Discord, which answers with the given statuses and
// then with 200.
func start(t *testing.T, statuses ...int) (d *Notifier, messages chan discordMessage, results chan string) {
	t.Helper()
	messages, results = make(chan discordMessage, 100), make(chan string, 100)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("wait") != "true" || r.URL.Query().Get("thread_id") != "7" {
			t.Errorf("query = %s", r.URL.RawQuery)
		}
		if len(statuses) > 0 {
			status := statuses[0]
			statuses = statuses[1:]
			w.Header().Set("Retry-After", "0.01")
			w.WriteHeader(status)
			return
		}
		var m discordMessage
		if err := json.NewDecoder(r.Body).Decode(&m); err != nil {
			t.Error(err)
		}
		messages <- m
	}))
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL + "/api/webhooks/1/secret-token?thread_id=7")
	u.RawQuery += "&wait=true"
	d = newNotifier(discord, u)
	d.gather, d.retry = 50*time.Millisecond, time.Millisecond
	d.Observe = func(result string, n int) { results <- fmt.Sprintf("%s %d", result, n) }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = d.Start(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return d, messages, results
}

func receive[T any](t *testing.T, c chan T) T {
	t.Helper()
	select {
	case v := <-c:
		return v
	case <-time.After(5 * time.Second):
		t.Fatal("nothing came")
		panic("unreachable")
	}
}

var pod = &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "web_1"}}

func TestNotifications(t *testing.T) {
	d, messages, results := start(t, http.StatusTooManyRequests, http.StatusBadGateway)
	fake := events.NewFakeRecorder(100)
	r := d.Recorder(fake, clientgoscheme.Scheme, false)
	r.Eventf(pod, nil, corev1.EventTypeNormal, "Ready", "Ready", "it's up")
	r.Eventf(pod, nil, corev1.EventTypeWarning, "Failed", "Failed", "no_space on *%s* @everyone", "pve1")
	r.Eventf(pod, nil, corev1.EventTypeWarning, "Failed", "Failed", "no_space on *%s* @everyone", "pve1")
	r.Eventf(pod, nil, corev1.EventTypeWarning, "Long", "Long", "%s", strings.Repeat("é", 5000))

	m := receive(t, messages) // after the rate limit and a server error
	if len(m.Embeds) != 2 || m.Embeds[0].Title != "Pod web_1: Failed" || m.Embeds[0].Description != `no\_space on \*pve1\* @everyone` || m.Embeds[0].Color != red {
		t.Errorf("embeds = %+v", m.Embeds)
	}
	if n := len([]rune(m.Embeds[1].Description)); n != discord.maxText {
		t.Errorf("the long text has %d characters", n)
	}
	if parse, ok := m.AllowedMentions["parse"]; !ok || len(parse) != 0 {
		t.Errorf("mentions aren't turned off: %v", m.AllowedMentions)
	}
	if got := receive(t, results); got != "sent 2" {
		t.Errorf("result = %s", got)
	}
	if len(fake.Events) != 4 {
		t.Errorf("%d Kubernetes events, want all 4", len(fake.Events))
	}
}

func TestAllEvents(t *testing.T) {
	d, messages, _ := start(t)
	d.Recorder(events.NewFakeRecorder(1), clientgoscheme.Scheme, true).Eventf(pod, nil, corev1.EventTypeNormal, "Ready", "Ready", "it's up")
	if m := receive(t, messages); len(m.Embeds) != 1 || m.Embeds[0].Color != green {
		t.Errorf("embeds = %+v", m.Embeds)
	}
}

// Messages stay within Discord's limits: 10 embeds and 6000 characters.
func TestBatches(t *testing.T) {
	d, messages, _ := start(t)
	r := d.Recorder(&events.FakeRecorder{}, clientgoscheme.Scheme, true)
	for i := range 12 {
		r.Eventf(pod, nil, corev1.EventTypeNormal, strings.Repeat("R", 300), "x", "%d %s", i, strings.Repeat("*", 1000))
	}
	n := 0
	for n < 12 {
		m := receive(t, messages)
		size := 0
		for _, e := range m.Embeds {
			size += len([]rune(e.Title)) + len([]rune(e.Description))
		}
		if len(m.Embeds) > 10 || size > 6000 {
			t.Errorf("a message with %d embeds and %d characters", len(m.Embeds), size)
		}
		n += len(m.Embeds)
	}
}

func TestRepeatedWarnings(t *testing.T) {
	d := newNotifier(discord, &url.URL{}) // not started: the queue shows what would be sent
	now := time.Now()
	r := d.Recorder(&events.FakeRecorder{}, clientgoscheme.Scheme, false).(*recorder)
	r.now = func() time.Time { return now }
	warn := func(i int) {
		r.Eventf(pod, nil, corev1.EventTypeWarning, "CreateFailed", "x", "VM %d", i)
	}
	for i := range 20 {
		warn(i)
	}
	if len(d.queue) != maxPerReason {
		t.Errorf("%d notifications, want %d", len(d.queue), maxPerReason)
	}
	now = now.Add(repeatAfter)
	warn(0)
	if len(d.queue) != maxPerReason+1 {
		t.Errorf("%d notifications an hour later, want one more", len(d.queue))
	}

	// A full queue drops notifications and never blocks.
	dropped := 0
	d.Observe = func(result string, n int) {
		if result == Dropped {
			dropped += n
		}
	}
	r.all = true
	for range queueSize {
		r.Eventf(pod, nil, corev1.EventTypeNormal, "Ready", "x", "up")
	}
	if dropped != maxPerReason+1 {
		t.Errorf("%d dropped, want %d", dropped, maxPerReason+1)
	}
}

func TestErrorsHideTheURL(t *testing.T) {
	d, _, results := start(t, http.StatusNotFound)
	d.Recorder(&events.FakeRecorder{}, clientgoscheme.Scheme, true).Eventf(pod, nil, corev1.EventTypeNormal, "Ready", "x", "up")
	if got := receive(t, results); got != "failed 1" { // not tried again
		t.Errorf("result = %s", got)
	}

	u, _ := url.Parse("http://127.0.0.1:1/api/webhooks/1/secret-token")
	if _, again, err := newNotifier(discord, u).post(context.Background(), nil); err == nil || !again || strings.Contains(err.Error(), "secret-token") {
		t.Errorf("again = %v, error = %v", again, err)
	}
	for _, bad := range []string{"http://discord.com/api/webhooks/1/secret-token", "https://example.com/api/webhooks/1/secret-token", "https://discord.com/secret-token", "https://discord.com/%zzsecret-token"} {
		if _, err := New("discord", bad); err == nil || strings.Contains(err.Error(), "secret-token") {
			t.Errorf("New(%q) = %v", bad, err)
		}
	}
	d, err := New("discord", "https://discord.com/api/webhooks/1/secret-token?thread_id=7\n")
	if err != nil {
		t.Fatal(err)
	}
	if want := "https://discord.com/api/webhooks/1/secret-token?thread_id=7&wait=true"; d.url != want {
		t.Errorf("URL = %s, want %s", d.url, want)
	}
	if _, err := New("pigeon", "https://example.com/secret-token"); err == nil || !strings.Contains(err.Error(), "use one of: discord, json, slack") {
		t.Errorf("an unknown type: %v", err)
	}
}

func TestFormat(t *testing.T) {
	d, messages, _ := start(t)
	for _, bad := range []Format{{Title: "{{ .Kind "}, {Message: "{{ .Nothing }}"}} {
		if err := d.SetFormat(bad); err == nil {
			t.Errorf("SetFormat(%+v) worked", bad)
		}
	}
	f := Format{
		Username: "Homelab", AvatarURL: "https://example.com/a.png", Content: "<@&42>",
		Title: "{{ if .Warning }}Problem{{ else }}Info{{ end }}: {{ .Name }}", Message: "**{{ .Reason }}** {{ .Message }}",
	}
	if err := d.SetFormat(f); err != nil {
		t.Fatal(err)
	}
	d.Recorder(&events.FakeRecorder{}, clientgoscheme.Scheme, false).Eventf(pod, nil, corev1.EventTypeWarning, "Failed", "x", "no_space")
	m := receive(t, messages)
	if m.Username != f.Username || m.AvatarURL != f.AvatarURL || m.Content != f.Content || len(m.AllowedMentions["parse"]) == 0 {
		t.Errorf("message = %+v", m)
	}
	if e := m.Embeds[0]; e.Title != "Problem: web_1" || e.Description != `**Failed** no\_space` {
		t.Errorf("embed = %+v", e)
	}
}
