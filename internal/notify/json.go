package notify

import (
	"errors"
	"net/url"
	"time"
)

// plainJSON posts to anything that takes JSON. Its fields are documented: only add some.
var plainJSON = service{
	maxBatch: 50,
	maxTitle: 500,
	maxText:  4000,
	prepare:  prepareURL,
	escape:   func(s string) string { return s },
	body:     jsonBody,
}

type jsonMessage struct {
	Content       string             `json:"content,omitempty"`
	Notifications []jsonNotification `json:"notifications"`
}

type jsonNotification struct {
	Kind    string `json:"kind"`
	Name    string `json:"name"`
	Reason  string `json:"reason"`
	Warning bool   `json:"warning"`
	Time    string `json:"time"`
	Title   string `json:"title"`
	Message string `json:"message"`
}

func prepareURL(u *url.URL) error {
	if u.Scheme != "https" && u.Scheme != "http" || u.Host == "" {
		return errors.New("the webhook must be an https:// or http:// URL")
	}
	return nil
}

func jsonBody(f Format, batch []notification) any {
	m := jsonMessage{Content: f.Content}
	for _, n := range batch {
		m.Notifications = append(m.Notifications, jsonNotification{
			Kind: n.event.Kind, Name: n.event.Name, Reason: n.event.Reason, Warning: n.event.Warning,
			Time: n.event.Time.UTC().Format(time.RFC3339), Title: n.title, Message: n.text,
		})
	}
	return m
}
