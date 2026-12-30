package notify

import (
	"errors"
	"net/url"
	"strings"
)

// slack posts to an incoming webhook of a Slack app. A section takes 3000 characters.
var slack = service{
	maxBatch: 10,
	maxTitle: 150,
	maxText:  1000,
	prepare:  prepareSlackURL,
	escape:   escapeSlack,
	body:     slackBody,
}

type slackMessage struct {
	// Text is what a phone's notification shows; the message itself is in the blocks.
	Text   string       `json:"text"`
	Blocks []slackBlock `json:"blocks"`
}

type slackBlock struct {
	Type string    `json:"type"`
	Text slackText `json:"text"`
}

type slackText struct {
	Type string `json:"type"`
	Text string `json:"text"`
	// Verbatim keeps Slack from making mentions of @here and the like.
	Verbatim bool `json:"verbatim"`
}

func prepareSlackURL(u *url.URL) error {
	if u.Scheme != "https" || u.Host != "hooks.slack.com" || !strings.HasPrefix(u.Path, "/services/") {
		return errors.New("a Slack webhook must look like https://hooks.slack.com/services/T.../B.../SECRET")
	}
	return nil
}

func slackBody(f Format, batch []notification) any {
	var m slackMessage
	var summary []string
	add := func(text string) {
		m.Blocks = append(m.Blocks, slackBlock{Type: "section", Text: slackText{Type: "mrkdwn", Text: text, Verbatim: true}})
	}
	if f.Content != "" {
		add(shorten(f.Content, 3000))
		summary = append(summary, f.Content)
	}
	for _, n := range batch {
		mark := ":large_green_circle:"
		if n.event.Warning {
			mark = ":red_circle:"
		}
		add(mark + " *" + n.title + "*\n" + n.text)
		summary = append(summary, n.title)
	}
	m.Text = shorten(strings.Join(summary, "\n"), 3000)
	return m
}

// escapeSlack keeps names and errors from being read as mentions and links. Slack has no way to
// escape its other formatting.
func escapeSlack(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}
