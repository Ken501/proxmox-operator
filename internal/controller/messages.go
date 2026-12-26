package controller

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/events"
)

const (
	// maxListed is how many VMs or hosts a message names. The status lists all of them.
	maxListed = 10
	// maxEventNote is the longest text Kubernetes accepts for an event, in bytes.
	maxEventNote = 1024
	// maxConditionMessage bounds the message of a condition, in bytes. Kubernetes rejects
	// the whole status when one is longer than 32 KiB.
	maxConditionMessage = 4096
)

// list joins the first items and says how many more there are.
func list(items []string, sep string) string {
	if len(items) <= maxListed {
		return strings.Join(items, sep)
	}
	return fmt.Sprintf("%s%sand %d more", strings.Join(items[:maxListed], sep), sep, len(items)-maxListed)
}

// shorten cuts s to at most n bytes, at the end of a character.
func shorten(s string, n int) string {
	const ellipsis = "…"
	if len(s) <= n {
		return s
	}
	end := n - len(ellipsis)
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end] + ellipsis
}

// record records an event on obj, with a text that Kubernetes accepts.
func record(r events.EventRecorder, obj runtime.Object, eventType, reason, text string) {
	if r != nil {
		r.Eventf(obj, nil, eventType, reason, reason, "%s", shorten(text, maxEventNote))
	}
}
