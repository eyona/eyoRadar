package alert

import (
	"context"
	"errors"
	"net/url"
	"sort"
	"strings"

	"github.com/nicholas-fedor/shoutrrr"
	"github.com/nicholas-fedor/shoutrrr/pkg/router"
	"github.com/nicholas-fedor/shoutrrr/pkg/types"
)

// Shoutrrr sends notifications through any service shoutrrr supports
// (telegram, smtp, ntfy, discord, slack, webhooks, ...), configured by URL.
type Shoutrrr struct {
	sender  *router.ServiceRouter
	secrets []string // parts of the URLs that may be credentials, longest first
}

// NewShoutrrr validates the URLs at startup, before any check runs. Several
// URLs send each message to every one of them.
func NewShoutrrr(urls ...string) (*Shoutrrr, error) {
	sender, err := shoutrrr.CreateSender(urls...)
	if err != nil {
		return nil, err
	}
	return &Shoutrrr{sender: sender, secrets: urlSecrets(urls)}, nil
}

func (s *Shoutrrr) Send(ctx context.Context, title, message string) error {
	errs := s.sender.Send(message, &types.Params{"title": title})
	if err := errors.Join(errs...); err != nil {
		return s.redact(err)
	}
	return nil
}

// redact takes the credentials out of a send error. A service's error may
// quote the request it made, and the token is in it: telegram puts it in the
// API path (/bot<TOKEN>/sendMessage), a webhook in its path or query, Slack
// in a header it may echo. The error goes to the journal and to the admin's
// "Send test", so what came from the URL's userinfo, path or query is masked.
func (s *Shoutrrr) redact(err error) error {
	msg := WithoutURL(err).Error()
	for _, sec := range s.secrets {
		msg = strings.ReplaceAll(msg, sec, "•••")
	}
	return errors.New(msg)
}

// urlSecrets lists what may be a credential in notification URLs: the user
// and password, path segments and query values long enough to be a token.
func urlSecrets(urls []string) []string {
	seen := map[string]bool{}
	add := func(v string) {
		if len(v) >= 6 { // shorter parts are names (hook, bot), not tokens
			seen[v] = true
			seen[url.QueryEscape(v)] = true // as an error may quote it
			seen[url.PathEscape(v)] = true
		}
	}
	for _, raw := range urls {
		u, err := url.Parse(raw)
		if err != nil {
			continue
		}
		if u.User != nil {
			add(u.User.Username())
			if p, ok := u.User.Password(); ok {
				add(p)
				add(u.User.Username() + ":" + p)
			}
		}
		for _, seg := range strings.Split(u.Path, "/") {
			add(seg)
		}
		for _, vs := range u.Query() {
			for _, v := range vs {
				add(v)
			}
		}
		add(u.RawQuery)
	}
	out := make([]string, 0, len(seen))
	for v := range seen {
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return len(out[i]) > len(out[j]) })
	return out
}
