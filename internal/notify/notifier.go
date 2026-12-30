// Package notify sends the operator's Kubernetes events to a webhook of a chat service. What
// is particular to a service is in its own file; services lists them.
package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
)

const (
	queueSize = 200
	maxTries  = 4
	// repeatAfter is how long the same warning isn't sent again, and maxPerReason how many
	// different ones an object may have for one reason in that time.
	repeatAfter  = time.Hour
	maxPerReason = 5
)

// Results of a notification, for Notifier.Observe.
const (
	Sent    = "sent"
	Failed  = "failed"
	Dropped = "dropped"
)

// services are the chat services by type. Another one needs only an entry here.
var services = map[string]service{"discord": discord, "json": plainJSON, "slack": slack}

// service is what differs between chat services.
type service struct {
	// maxBatch notifications fit in a message, with titles and texts of at most maxTitle and
	// maxText characters.
	maxBatch, maxTitle, maxText int
	// prepare checks a webhook's URL and may add parameters. Its error never has the URL.
	prepare func(*url.URL) error
	// escape keeps text from being read as formatting.
	escape func(string) string
	// body returns a message, to be sent as JSON.
	body func(Format, []notification) any
}

type notification struct {
	title, text string
	event       Event
}

// Notifier sends notifications to a webhook, in the background: a slow or broken webhook
// never holds up the operator.
type Notifier struct {
	// Name tells webhooks apart in the log.
	Name string
	// Observe, when set, is told what became of n notifications.
	Observe func(result string, n int)

	service service
	format  *format
	url     string // a secret: whoever has it can post
	http    *http.Client
	queue   chan notification
	gather  time.Duration // how long to wait for more notifications before sending
	retry   time.Duration // the first wait between tries
}

// New returns a notifier for a type of service, such as discord. Its errors never contain the
// webhook's URL.
func New(serviceType, webhookURL string) (*Notifier, error) {
	svc, ok := services[serviceType]
	if !ok {
		return nil, fmt.Errorf("unknown type %q; use one of: %s", serviceType, strings.Join(slices.Sorted(maps.Keys(services)), ", "))
	}
	u, err := url.Parse(strings.TrimSpace(webhookURL))
	if err != nil {
		return nil, errors.New("the webhook isn't a valid URL")
	}
	if err := svc.prepare(u); err != nil {
		return nil, err
	}
	return newNotifier(svc, u), nil
}

func newNotifier(svc service, u *url.URL) *Notifier {
	standard, err := parse(Format{})
	if err != nil {
		panic(err) // the defaults are constants
	}
	return &Notifier{
		service: svc,
		format:  standard,
		url:     u.String(),
		http:    &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		queue:   make(chan notification, queueSize),
		gather:  5 * time.Second,
		retry:   2 * time.Second,
	}
}

// SetFormat changes how messages look. After an error, they keep looking as before. Call it
// before Start.
func (n *Notifier) SetFormat(f Format) error {
	parsed, err := parse(f)
	if err != nil {
		return err
	}
	n.format = parsed
	return nil
}

// Start sends queued notifications until ctx ends, several in one message.
func (n *Notifier) Start(ctx context.Context) error {
	for {
		var batch []notification
		select {
		case <-ctx.Done():
			return nil
		case e := <-n.queue:
			batch = append(batch, e)
		}
		more := time.After(n.gather)
	collect:
		for len(batch) < n.service.maxBatch {
			select {
			case e := <-n.queue:
				batch = append(batch, e)
			case <-more:
				break collect
			case <-ctx.Done():
				break collect
			}
		}
		n.deliver(ctx, batch)
	}
}

// deliver sends one message, trying again when the service is busy or can't be reached.
func (n *Notifier) deliver(ctx context.Context, batch []notification) {
	if ctx.Err() != nil {
		// The operator is stopping: one last try for what was waiting.
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
	}
	log := ctrl.Log.WithName("notifications").WithValues("webhook", n.Name)
	wait := n.retry
	for try := 1; ; try++ {
		after, again, err := n.post(ctx, batch)
		if err == nil {
			n.observe(Sent, len(batch))
			return
		}
		if !again || try == maxTries {
			log.Error(err, "couldn't send notifications", "notifications", len(batch))
			n.observe(Failed, len(batch))
			return
		}
		log.V(1).Info("the webhook didn't take a message; trying again", "error", err.Error())
		select {
		case <-ctx.Done():
			n.observe(Failed, len(batch))
			return
		case <-time.After(max(wait, after)):
		}
		wait *= 4
	}
}

// post sends one message. When again is true, it may work after the given wait.
func (n *Notifier) post(ctx context.Context, batch []notification) (after time.Duration, again bool, err error) {
	body, err := json.Marshal(n.service.body(n.format.Format, batch))
	if err != nil {
		return 0, false, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, n.url, bytes.NewReader(body))
	if err != nil {
		return 0, false, errors.New("invalid request")
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := n.http.Do(req)
	if err != nil {
		// The error's text has the URL, which is a secret; its cause doesn't.
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			err = urlErr.Err
		}
		return 0, true, err
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode <= 299:
		return 0, false, nil
	case resp.StatusCode == http.StatusTooManyRequests:
		seconds, _ := strconv.ParseFloat(resp.Header.Get("Retry-After"), 64)
		return min(time.Duration(seconds*float64(time.Second)), 5*time.Minute), true, errors.New("the webhook's rate limit is reached")
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusUnauthorized:
		return 0, false, fmt.Errorf("the webhook answered %d: does it still exist?", resp.StatusCode)
	}
	return 0, resp.StatusCode >= 500, fmt.Errorf("the webhook answered %d", resp.StatusCode)
}

func (n *Notifier) observe(result string, count int) {
	if n.Observe != nil {
		n.Observe(result, count)
	}
}

// Recorder records events as usual and also sends them to the webhook.
func (n *Notifier) Recorder(next events.EventRecorder, scheme *runtime.Scheme, all bool) events.EventRecorder {
	return &recorder{EventRecorder: next, notifier: n, scheme: scheme, all: all, now: time.Now, sent: map[string]*history{}}
}
