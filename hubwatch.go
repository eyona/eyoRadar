package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"eyoradar/internal/alert"
	"eyoradar/internal/config"
)

const defaultHubWatchAfter = 3 * time.Minute

// hubWatch turns an agent's check-ins into a "hub unreachable" alert. The hub
// owns alerting, so when it dies nobody else would say so. It is quiet by
// design: a restart shorter than after says nothing, an outage sends one
// message once confirmed and one when it ends, and a lone answer in the middle
// of failures does not end it.
type hubWatch struct {
	hub, site string
	after     time.Duration
	send      func(title, message string) bool // true when a channel took it

	downSince time.Time // first failure of the current outage; zero while reachable
	lastErr   string
	answers   int  // consecutive answers since the outage began
	notified  bool // the outage was announced, so its end is announced too
}

// observe feeds one check-in. reachable is false only when the hub did not
// answer at all (network error, timeout, a proxy's 5xx): a 4xx is the hub
// itself refusing, which is a config problem the check-in log already shows.
func (w *hubWatch) observe(now time.Time, reachable bool, errText string) {
	if reachable {
		if w.downSince.IsZero() {
			return
		}
		if w.answers++; w.answers < 2 {
			return
		}
		if w.notified {
			w.send(fmt.Sprintf("[eyoRadar] HUB BACK: seen from %s", w.site),
				fmt.Sprintf("The hub %s answers %s again, after %s unreachable.", w.hub, w.site, roundDuration(now.Sub(w.downSince))))
		}
		*w = hubWatch{hub: w.hub, site: w.site, after: w.after, send: w.send}
		return
	}
	if w.downSince.IsZero() {
		w.downSince = now
	}
	w.answers, w.lastErr = 0, errText
	// Rounded: check-ins tick every 30s, and the one meant to reach after lands
	// a hair short of it.
	if w.notified || now.Sub(w.downSince).Round(time.Second) < w.after {
		return
	}
	// Not marked sent until a channel took it: when the agent's own network is
	// down, the message waits for it instead of being lost.
	w.notified = w.send(fmt.Sprintf("[eyoRadar] HUB UNREACHABLE: seen from %s", w.site),
		fmt.Sprintf("The hub %s has not answered %s for %s (%s). Nothing alerts while it is down; probes keep running here and the hub pulls their results when it is back.",
			w.hub, w.site, roundDuration(now.Sub(w.downSince)), w.lastErr))
}

// roundDuration reads like a person would say it: 45s, 3m, 1h5m.
func roundDuration(d time.Duration) string {
	if d = d.Round(time.Second); d < time.Minute {
		return d.String()
	}
	return strings.TrimSuffix(strings.TrimSuffix(d.Round(time.Minute).String(), "0s"), "0m")
}

// newHubWatch wires a watch to the agent's own alert channels. It returns nil
// when the watch is off.
func newHubWatch(reg *registry, node *config.Config) *hubWatch {
	hw := node.HubWatch
	if hw.Disabled {
		return nil
	}
	after := hw.After.D()
	if after == 0 {
		after = defaultHubWatchAfter
	}
	slog.Info("hub watch", "hub", node.HubURL, "after", after)
	return &hubWatch{hub: node.HubURL, site: node.Site, after: after, send: func(title, message string) bool {
		eff := reg.conf()
		names := hw.Alerts
		if len(names) == 0 {
			names = eff.Defaults.Alerts
		}
		return sendHubAlert(eff, names, title, message)
	}}
}

// sendHubAlert sends on an agent, which keeps no notifiers of its own (the hub
// owns alerting): they are built for this one message from the current config.
func sendHubAlert(eff *config.Config, names []string, title, message string) bool {
	a := alert.Alert{Title: title, Message: message, Link: eff.PublicURL} // the link names the agent that saw it
	message = a.Text()
	slog.Info("alert", "title", title, "message", message)
	all, err := alert.BuildNotifiers(eff.Alerts)
	if err != nil {
		slog.Error("hub watch: building notifiers", "error", err)
		return false
	}
	var (
		mu   sync.Mutex
		sent bool
		wg   sync.WaitGroup
	)
	for _, name := range names {
		n, ok := all[name]
		if !ok {
			slog.Warn("hub watch: unknown notifier", "notifier", name)
			continue
		}
		wg.Add(1)
		go func(name string, n alert.Notifier) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			var err error
			if rich, ok := n.(alert.AlertSender); ok {
				err = rich.SendAlert(ctx, a)
			} else {
				err = n.Send(ctx, title, message)
			}
			if err != nil {
				slog.Error("sending alert", "notifier", name, "error", err)
				return
			}
			mu.Lock()
			sent = true
			mu.Unlock()
		}(name, n)
	}
	wg.Wait()
	if len(names) == 0 {
		slog.Warn("hub watch: no alert channel (set hub_watch.alerts or defaults.alerts)", "title", title)
	}
	return sent
}

// hubAnswered tells a check-in the hub refused (it is alive) from one it never
// answered.
func hubAnswered(err error) bool {
	var se *statusError
	return err == nil || errors.As(err, &se) && se.code < 500
}
