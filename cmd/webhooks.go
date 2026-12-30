package main

import (
	"errors"
	"fmt"

	"sigs.k8s.io/yaml"

	"github.com/Ken501/proxmox-operator/internal/controller"
	"github.com/Ken501/proxmox-operator/internal/notify"
)

// webhook is a place that notifications go to.
type webhook struct {
	Name   string         `json:"name"`
	Type   string         `json:"type"`
	Events string         `json:"events"`
	Format map[string]any `json:"format"`

	url string // a secret
}

// defaultWebhook is the name of the one that has flags of its own.
const defaultWebhook = "default"

// webhooks returns the one with flags of its own, if it has a URL, and those of the list. Its errors never have a URL.
func webhooks(serviceType, events, format, more string, getenv func(string) string) ([]webhook, error) {
	var hooks, list []webhook
	if u := getenv("NOTIFICATIONS_WEBHOOK_URL"); u != "" {
		h := webhook{Name: defaultWebhook, Type: serviceType, Events: events, url: u}
		if err := yaml.Unmarshal([]byte(format), &h.Format); err != nil {
			return nil, fmt.Errorf("--notifications-format: %w", err)
		}
		hooks = append(hooks, h)
	}
	if err := yaml.UnmarshalStrict([]byte(more), &list); err != nil {
		return nil, fmt.Errorf("--notifications-webhooks: %w", err)
	}
	for i, h := range list {
		if h.Type == "" {
			h.Type = "discord"
		}
		if h.Events == "" {
			h.Events = "failures"
		}
		h.url = getenv(fmt.Sprintf("NOTIFICATIONS_WEBHOOK_URL_%d", i))
		hooks = append(hooks, h)
	}
	names := map[string]bool{}
	for _, h := range hooks {
		if h.Name == "" || names[h.Name] {
			return nil, fmt.Errorf("each webhook needs a name of its own: %q", h.Name)
		}
		names[h.Name] = true
		if h.Events != "failures" && h.Events != "all" {
			return nil, fmt.Errorf("webhook %s: events is %q; use failures or all", h.Name, h.Events)
		}
	}
	return hooks, nil
}

// notifier returns what sends to the webhook. With a notifier, an error only means that its format isn't used.
func (h webhook) notifier() (*notify.Notifier, error) {
	if h.url == "" {
		return nil, errors.New("it has no URL")
	}
	n, err := notify.New(h.Type, h.url)
	if err != nil {
		return nil, err
	}
	n.Name = h.Name
	n.Observe = func(result string, count int) { controller.ObserveNotifications(h.Name, result, count) }
	b, err := yaml.Marshal(h.Format)
	if err != nil {
		return n, err
	}
	var format notify.Format
	if err := yaml.UnmarshalStrict(b, &format); err != nil {
		return n, err
	}
	return n, n.SetFormat(format)
}
