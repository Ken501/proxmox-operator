package notify

import (
	"fmt"
	"strings"
	"text/template"
	"time"
)

// Format is how messages look. Empty fields keep the default.
type Format struct {
	// Username and AvatarURL replace the webhook's own name and picture.
	Username  string `json:"username,omitempty"`
	AvatarURL string `json:"avatarURL,omitempty"`
	// Content is text above the notifications of each message. It may mention people and
	// roles; the notifications can't.
	Content string `json:"content,omitempty"`
	// Title and Message are Go templates for each notification, with the fields of Event.
	Title   string `json:"title,omitempty"`
	Message string `json:"message,omitempty"`
}

// Event is what the templates of a Format can use.
type Event struct {
	Kind    string // the object's kind, for example VMNodePool
	Name    string // the object's name
	Reason  string // for example CreateFailed
	Message string // what happened, with the service's formatting characters escaped
	Warning bool   // false for normal events
	Time    time.Time
}

const (
	defaultTitle   = "{{ .Kind }} {{ .Name }}: {{ .Reason }}"
	defaultMessage = "{{ .Message }}"
)

type format struct {
	Format
	title, message *template.Template
}

// parse checks the templates by using them once.
func parse(f Format) (*format, error) {
	out := &format{Format: f}
	for _, t := range []struct {
		name, text, fallback string
		to                   **template.Template
	}{{"title", f.Title, defaultTitle, &out.title}, {"message", f.Message, defaultMessage, &out.message}} {
		if t.text == "" {
			t.text = t.fallback
		}
		tmpl, err := template.New(t.name).Parse(t.text)
		if err == nil {
			_, err = render(tmpl, Event{Kind: "VMNodePool", Name: "example", Reason: "Ready", Message: "example"})
		}
		if err != nil {
			return nil, fmt.Errorf("the notifications' %s: %w", t.name, err)
		}
		*t.to = tmpl
	}
	return out, nil
}

func render(t *template.Template, e Event) (string, error) {
	var b strings.Builder
	err := t.Execute(&b, e)
	return b.String(), err
}

// notification returns what to send about an event. more is added below the message.
func (f *format) notification(e Event, svc service, more string) (notification, error) {
	title, err := render(f.title, e)
	if err != nil {
		return notification{}, err
	}
	message, err := render(f.message, e)
	if err != nil {
		return notification{}, err
	}
	return notification{title: shorten(title, svc.maxTitle), text: shorten(message, svc.maxText) + more, warning: e.Warning, time: e.Time}, nil
}
