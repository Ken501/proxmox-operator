package notify

import (
	"fmt"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/apiutil"
)

type recorder struct {
	events.EventRecorder
	notifier *Notifier
	scheme   *runtime.Scheme
	// all also sends normal events; otherwise only warnings are sent.
	all bool
	now func() time.Time

	mu   sync.Mutex
	sent map[string]*history // by object and reason
}

// history is what was sent about one object for one reason, since start.
type history struct {
	start time.Time
	texts map[string]bool
}

// Eventf records the event and queues its notification. It never waits.
func (r *recorder) Eventf(regarding, related runtime.Object, eventType, reason, action, note string, args ...any) {
	r.EventRecorder.Eventf(regarding, related, eventType, reason, action, note, args...)
	warning := eventType == corev1.EventTypeWarning
	if !warning && !r.all {
		return
	}
	event := Event{Kind: kindOf(regarding, r.scheme), Reason: reason, Warning: warning, Time: r.now()}
	if o, ok := regarding.(client.Object); ok {
		event.Name = o.GetName()
	}
	text := fmt.Sprintf(note, args...)
	event.Message = r.notifier.service.escape(text)
	more := ""
	if warning {
		send, last := r.limit(event.Kind+"\n"+event.Name+"\n"+reason, text)
		if !send {
			return
		}
		if last {
			more = "\nMore of these are left out for up to an hour."
		}
	}
	n, err := r.notifier.format.notification(event, r.notifier.service, more)
	if err != nil {
		ctrl.Log.WithName("notifications").Error(err, "couldn't write a notification", "webhook", r.notifier.Name)
		r.notifier.observe(Failed, 1)
		return
	}
	select {
	case r.notifier.queue <- n:
	default:
		r.notifier.observe(Dropped, 1)
	}
}

// limit reports whether a warning should be sent, and whether it's the last one for now. A failure that repeats, such as a VM that
// can't be created, would otherwise fill the channel.
func (r *recorder) limit(key, text string) (send, last bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	for k, h := range r.sent {
		if now.Sub(h.start) >= repeatAfter {
			delete(r.sent, k)
		}
	}
	h := r.sent[key]
	if h == nil {
		h = &history{start: now, texts: map[string]bool{}}
		r.sent[key] = h
	}
	if h.texts[text] || len(h.texts) >= maxPerReason {
		return false, false
	}
	h.texts[text] = true
	return true, len(h.texts) == maxPerReason
}

func kindOf(obj runtime.Object, scheme *runtime.Scheme) string {
	if gvk, err := apiutil.GVKForObject(obj, scheme); err == nil {
		return gvk.Kind
	}
	return "Object"
}

func shorten(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}
