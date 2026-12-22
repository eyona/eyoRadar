package check

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"strings"

	"eyoradar/internal/config"

	"github.com/miekg/dns"
)

// dnsCheck resolves a name against a DNS server and evaluates the shared Rule
// against the returned records: either the answer count ("rows > 0") or the
// first record's value ("~ ^10\\.").
type dnsCheck struct {
	server string // resolver address host:port
	query  string // name to resolve
	qtype  uint16 // dns.Type* of the record class
	rtype  string // human record type, e.g. "A"
	rule   *Rule
	client *dns.Client
}

func newDNSCheck(m config.Monitor) (*dnsCheck, error) {
	rule, err := ParseRule(m.Rule)
	if err != nil {
		return nil, err
	}

	rtype := strings.ToUpper(strings.TrimSpace(m.RecordType))
	if rtype == "" {
		rtype = "A"
	}
	qtype, ok := dns.StringToType[rtype]
	if !ok {
		return nil, fmt.Errorf("unknown DNS record type %q", m.RecordType)
	}

	proto := m.Protocol
	if proto == "" {
		proto = "udp"
	}

	server := resolveServer(m.Host, m.Port)

	return &dnsCheck{
		server: server,
		query:  m.Query,
		qtype:  qtype,
		rtype:  rtype,
		rule:   rule,
		client: &dns.Client{Net: proto, Timeout: m.Timeout.D()},
	}, nil
}

// resolveServer picks the resolver to query. An explicit host wins (with a
// default port of 53); otherwise the system resolver from /etc/resolv.conf is
// used, falling back to 127.0.0.1:53.
func resolveServer(host string, port int) string {
	if host != "" {
		if port == 0 {
			port = 53
		}
		return net.JoinHostPort(host, strconv.Itoa(port))
	}
	cfg, err := dns.ClientConfigFromFile("/etc/resolv.conf")
	if err != nil || len(cfg.Servers) == 0 {
		return "127.0.0.1:53"
	}
	p := cfg.Port
	if p == "" {
		p = "53"
	}
	return net.JoinHostPort(cfg.Servers[0], p)
}

func (c *dnsCheck) Check(ctx context.Context) (bool, string) {
	msg := new(dns.Msg)
	msg.SetQuestion(dns.Fqdn(c.query), c.qtype)

	resp, _, err := c.client.ExchangeContext(ctx, msg, c.server)
	if err != nil {
		return false, fmt.Sprintf("querying %s %s @%s: %v", c.query, c.rtype, c.server, err)
	}
	if resp.Rcode != dns.RcodeSuccess {
		name, ok := dns.RcodeToString[resp.Rcode]
		if !ok {
			name = fmt.Sprintf("rcode %d", resp.Rcode)
		}
		return false, fmt.Sprintf("%s %s @%s: %s", c.query, c.rtype, c.server, name)
	}

	var values []string
	for _, rr := range resp.Answer {
		if rr.Header().Rrtype != c.qtype {
			continue
		}
		values = append(values, answerValue(rr))
	}

	if c.rule.TargetsRows() {
		if err := c.rule.EvalRows(len(values)); err != nil {
			return false, fmt.Sprintf("%s %s @%s: %v", c.query, c.rtype, c.server, err)
		}
		return true, ""
	}

	if len(values) == 0 {
		return false, fmt.Sprintf("no %s records for %s @%s", c.rtype, c.query, c.server)
	}
	if err := c.rule.EvalValue(values[0]); err != nil {
		return false, fmt.Sprintf("%s %s @%s: %v", c.query, c.rtype, c.server, err)
	}
	return true, ""
}

// answerValue renders the meaningful payload of a resource record as a string.
func answerValue(rr dns.RR) string {
	switch v := rr.(type) {
	case *dns.A:
		return v.A.String()
	case *dns.AAAA:
		return v.AAAA.String()
	case *dns.CNAME:
		return v.Target
	case *dns.NS:
		return v.Ns
	case *dns.PTR:
		return v.Ptr
	case *dns.TXT:
		return strings.Join(v.Txt, "")
	case *dns.MX:
		return fmt.Sprintf("%d %s", v.Preference, v.Mx)
	case *dns.SOA:
		return v.Ns
	default:
		// Fallback: the record's text form is "<header>\t<rdata>"; keep the rdata.
		s := rr.String()
		if i := strings.LastIndex(s, "\t"); i >= 0 {
			return s[i+1:]
		}
		return s
	}
}
