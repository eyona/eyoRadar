package alert

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// Alert is one notification. Title and Message are the text every channel
// gets, with the node's link appended; a channel that lays messages out
// (Slack) also reads the probe it is about and its facts.
type Alert struct {
	Title   string // "[eyoRadar] DOWN: [hub] museum"
	Message string
	Link    string // this node's public URL; "" when unset
	Monitor string // the probe it is about, for a link to its page
	Service string // or the service
	Facts   []Fact
}

// Fact is one labelled line of a laid-out alert.
type Fact struct {
	Label string
	Value string
	Code  bool      // an error text, shown as code
	At    time.Time // a time, shown in the reader's own time zone; Value is unused
}

// AlertSender is a channel that lays an alert out itself instead of taking
// its text.
type AlertSender interface {
	SendAlert(ctx context.Context, a Alert) error
}

// Text is the alert as plain-text channels get it.
func (a Alert) Text() string {
	if a.Link == "" {
		return a.Message
	}
	return a.Message + "\n" + a.Link
}

// Kind splits the title, "[eyoRadar] KIND: subject", into its kind (DOWN,
// PERF DRIFT CLEARED, MAINTENANCE…) and its subject ("[hub] museum", or a
// service name). A title without a kind is all subject.
func (a Alert) Kind() (kind, subject string) {
	t := strings.TrimPrefix(a.Title, "[eyoRadar] ")
	if k, s, ok := strings.Cut(t, ": "); ok {
		return k, s
	}
	return "", t
}

// PageURL is the page the alert is about: the probe's, the service's, or the
// dashboard. "" without a public URL.
func (a Alert) PageURL() string {
	if a.Link == "" {
		return ""
	}
	base := strings.TrimRight(a.Link, "/")
	switch {
	case a.Monitor != "":
		return base + "/monitor/" + url.PathEscape(a.Monitor)
	case a.Service != "":
		return base + "/service/" + url.PathEscape(a.Service)
	}
	return base + "/"
}

// splitLabel splits "[hub] museum" into its node and name.
func splitLabel(subject string) (node, name string) {
	if rest, ok := strings.CutPrefix(subject, "["); ok {
		if n, nm, ok := strings.Cut(rest, "] "); ok {
			return n, nm
		}
	}
	return "", subject
}

// alertStyle is how a kind of alert looks: its colour, its emoji and its
// headline ("%s" is the probe or service). The colour is Slack's bar.
type alertStyle struct {
	color, emoji, headline string
}

var alertStyles = map[string]alertStyle{
	"DOWN":                {slackRed, "🔴", "Incident started on %s"},
	"STILL DOWN":          {slackRed, "🔴", "Still down: %s"},
	"UP":                  {slackGreen, "🟢", "Incident resolved on %s"},
	"WARNING":             {slackAmber, "🟠", "Warning on %s"},
	"WARNING CLEARED":     {slackGreen, "🟢", "Warning cleared on %s"},
	"CONSOLIDATED DOWN":   {slackRed, "🔴", "Service down: %s"},
	"CONSOLIDATED UP":     {slackGreen, "🟢", "Service back up: %s"},
	"DIVERGENCE":          {slackAmber, "🟠", "Nodes disagree on %s"},
	"PERF DRIFT":          {slackAmber, "🐢", "Server slower on %s"},
	"PERF DRIFT CLEARED":  {slackGreen, "🟢", "Server time back to normal on %s"},
	"MAINTENANCE":         {slackBlue, "🔧", "Maintenance started on %s"},
	"MAINTENANCE CHANGED": {slackBlue, "🔧", "Maintenance changed on %s"},
	"MAINTENANCE ENDED":   {slackGreen, "✅", "Maintenance ended on %s"},
	"VITALS BASELINE":     {slackGrey, "📊", "Web vitals baseline for %s"},
	"HUB UNREACHABLE":     {slackRed, "🔴", "Hub unreachable, %s"},
	"HUB BACK":            {slackGreen, "🟢", "Hub back, %s"},
}

// styleFor falls back on the kind's own words for the alerts that have no
// entry (the lab vitals: LCP DRIFT, CLS, PAGE WEIGHT…, and their CLEARED).
func styleFor(kind string) alertStyle {
	if st, ok := alertStyles[kind]; ok {
		return st
	}
	switch {
	case kind == "":
		return alertStyle{slackGrey, "ℹ️", "%s"}
	case kind == "CLEARED" || strings.HasSuffix(kind, " CLEARED"):
		return alertStyle{slackGreen, "🟢", kind + " on %s"}
	}
	return alertStyle{slackAmber, "🟠", kind + " on %s"}
}

// laidOut is an alert taken apart for a channel that lays it out: a headline,
// then one fact per line (the node first), or the message when there are no
// facts.
type laidOut struct {
	style    alertStyle
	headline string // "Incident started on museum"
	node     string
	facts    []Fact
	body     string // the message without the subject the headline gives
}

func (a Alert) layout() laidOut {
	kind, subject := a.Kind()
	node, name := splitLabel(subject)
	l := laidOut{style: styleFor(kind), node: node}
	l.headline = fmt.Sprintf(l.style.headline, name)
	if name == "" {
		l.headline = strings.TrimSuffix(strings.TrimSuffix(l.style.headline, " on %s"), "%s")
	}
	if node != "" {
		l.facts = append(l.facts, Fact{Label: "Node", Value: node})
	}
	l.facts = append(l.facts, a.Facts...)
	if len(a.Facts) == 0 {
		l.body = trimSubject(a.Message, subject, name)
	}
	return l
}

// PlainText is the alert laid out for a text channel (Signal): the same
// headline and facts as Slack's, times in the node's time zone, and the link
// to the probe's page last.
//
//	🔴 Incident started on museum
//	Node: edge3
//	Checked URL: https://www.museum.example/
//	Started at: 21:55:09 CEST
//	Root cause: HTTP 403 Forbidden
//	https://eyoradar.example/monitor/museum
func (a Alert) PlainText() string {
	l := a.layout()
	lines := []string{l.style.emoji + " " + l.headline}
	for _, f := range l.facts {
		lines = append(lines, f.Label+": "+plainFact(f, time.Now()))
	}
	if l.body != "" {
		lines = append(lines, l.body)
	}
	if page := a.PageURL(); page != "" {
		lines = append(lines, page)
	}
	return strings.Join(lines, "\n")
}

// plainFact renders a fact's value as text: a time of today as its hour, any
// other with its day (a maintenance may end after midnight).
func plainFact(f Fact, now time.Time) string {
	if f.At.IsZero() {
		return f.Value
	}
	t, now := f.At.In(time.Local), now.In(time.Local)
	if y, m, d := t.Date(); y == now.Year() && m == now.Month() && d == now.Day() {
		return t.Format("15:04:05 MST")
	}
	return t.Format("Mon 2 Jan 15:04 MST")
}

// trimSubject drops what the headline already says from a message's start:
// "[hub] museum — server time…" or "museum: maintenance window…".
func trimSubject(msg, subject, name string) string {
	for _, p := range []string{subject, name} {
		if p == "" {
			continue
		}
		for _, sep := range []string{" — ", ": "} {
			if rest, ok := strings.CutPrefix(msg, p+sep); ok {
				return rest
			}
		}
	}
	return msg
}
