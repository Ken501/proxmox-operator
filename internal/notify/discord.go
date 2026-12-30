package notify

import (
	"errors"
	"net/url"
	"slices"
	"strings"
	"time"
)

// discord posts to a Discord webhook. A message takes up to 10 embeds with 6000 characters
// in total.
var discord = service{
	maxBatch: 10,
	maxTitle: 150,
	maxText:  400,
	prepare:  prepareDiscordURL,
	escape:   escapeDiscord,
	body:     discordBody,
}

const (
	red   = 0xD93F3F
	green = 0x3FA45B
)

type discordMessage struct {
	Username        string              `json:"username,omitempty"`
	AvatarURL       string              `json:"avatar_url,omitempty"`
	Content         string              `json:"content,omitempty"`
	Embeds          []discordEmbed      `json:"embeds"`
	AllowedMentions map[string][]string `json:"allowed_mentions"`
}

type discordEmbed struct {
	Title       string `json:"title"`
	Description string `json:"description"`
	Color       int    `json:"color"`
	Timestamp   string `json:"timestamp"`
}

func prepareDiscordURL(u *url.URL) error {
	hosts := []string{"discord.com", "discordapp.com", "ptb.discord.com", "canary.discord.com"}
	if u.Scheme != "https" || !slices.Contains(hosts, u.Host) || !strings.HasPrefix(u.Path, "/api/") || !strings.Contains(u.Path, "/webhooks/") {
		return errors.New("a Discord webhook must look like https://discord.com/api/webhooks/ID/TOKEN")
	}
	q := u.Query() // keeps thread_id
	q.Set("wait", "true")
	u.RawQuery = q.Encode()
	return nil
}

func discordBody(f Format, batch []notification) any {
	m := discordMessage{Username: f.Username, AvatarURL: f.AvatarURL, Content: f.Content, AllowedMentions: map[string][]string{"parse": {}}}
	if m.Content != "" {
		// The user's own text, so it may mention whom it likes.
		m.AllowedMentions["parse"] = []string{"roles", "users", "everyone"}
	}
	for _, n := range batch {
		e := discordEmbed{Title: n.title, Description: n.text, Color: green, Timestamp: n.event.Time.UTC().Format(time.RFC3339)}
		if n.event.Warning {
			e.Color = red
		}
		m.Embeds = append(m.Embeds, e)
	}
	return m
}

// escapeDiscord keeps names and errors from being read as Discord's Markdown.
func escapeDiscord(s string) string {
	return strings.NewReplacer(`\`, `\\`, "*", `\*`, "_", `\_`, "~", `\~`, "`", "\\`", "|", `\|`, "[", `\[`).Replace(s)
}
