package check

import (
	"context"
	"net"
	"strings"
	"testing"
	"time"

	"eyoradar/internal/config"

	"github.com/miekg/dns"
)

// fakeDNS starts a local DNS server on 127.0.0.1 answering a small fixed zone:
// "up.example.com." A -> 10.0.0.1, and NXDOMAIN for anything else. It returns
// the port it bound to and tears itself down via t.Cleanup.
func fakeDNS(t *testing.T) int {
	t.Helper()

	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	handler := dns.HandlerFunc(func(w dns.ResponseWriter, r *dns.Msg) {
		m := new(dns.Msg)
		m.SetReply(r)
		if len(r.Question) == 1 &&
			r.Question[0].Name == "up.example.com." &&
			r.Question[0].Qtype == dns.TypeA {
			rr, _ := dns.NewRR("up.example.com. 60 IN A 10.0.0.1")
			m.Answer = append(m.Answer, rr)
		} else {
			m.Rcode = dns.RcodeNameError // NXDOMAIN
		}
		_ = w.WriteMsg(m)
	})

	srv := &dns.Server{PacketConn: pc, Handler: handler}
	go func() { _ = srv.ActivateAndServe() }()
	t.Cleanup(func() { _ = srv.Shutdown() })

	return pc.LocalAddr().(*net.UDPAddr).Port
}

func dnsMonitor(host string, port int, name, recordType, rule string) config.Monitor {
	return config.Monitor{
		Name:       "t",
		Type:       "dns",
		Host:       host,
		Port:       port,
		Query:      name,
		RecordType: recordType,
		Protocol:   "udp",
		Rule:       rule,
		Timeout:    config.Duration(3 * time.Second),
	}
}

func TestDNSCheckRows(t *testing.T) {
	port := fakeDNS(t)
	c, err := newDNSCheck(dnsMonitor("127.0.0.1", port, "up.example.com", "A", "rows > 0"))
	if err != nil {
		t.Fatal(err)
	}
	if ok, msg := c.Check(context.Background()); !ok {
		t.Errorf("expected ok, got %q", msg)
	}
}

func TestDNSCheckValueRegex(t *testing.T) {
	port := fakeDNS(t)

	c, err := newDNSCheck(dnsMonitor("127.0.0.1", port, "up.example.com", "A", `~ ^10\.`))
	if err != nil {
		t.Fatal(err)
	}
	if ok, msg := c.Check(context.Background()); !ok {
		t.Errorf("expected ok, got %q", msg)
	}

	bad, err := newDNSCheck(dnsMonitor("127.0.0.1", port, "up.example.com", "A", `~ ^192\.`))
	if err != nil {
		t.Fatal(err)
	}
	if ok, msg := bad.Check(context.Background()); ok {
		t.Errorf("expected failure, got ok (msg %q)", msg)
	}
}

func TestDNSCheckNXDOMAIN(t *testing.T) {
	port := fakeDNS(t)
	c, err := newDNSCheck(dnsMonitor("127.0.0.1", port, "nope.example.com", "A", "rows > 0"))
	if err != nil {
		t.Fatal(err)
	}
	ok, msg := c.Check(context.Background())
	if ok || !strings.Contains(msg, "NXDOMAIN") {
		t.Errorf("got ok=%v msg=%q, want failure mentioning NXDOMAIN", ok, msg)
	}
}

func TestDNSCheckUnreachable(t *testing.T) {
	m := dnsMonitor("127.0.0.1", 1, "up.example.com", "A", "rows > 0")
	m.Timeout = config.Duration(500 * time.Millisecond)
	c, err := newDNSCheck(m)
	if err != nil {
		t.Fatal(err)
	}
	if ok, _ := c.Check(context.Background()); ok {
		t.Error("expected failure querying an unused port")
	}
}

func TestDNSCheckUnknownType(t *testing.T) {
	if _, err := newDNSCheck(dnsMonitor("127.0.0.1", 53, "example.com", "BOGUS", "rows > 0")); err == nil {
		t.Error("expected error for unknown record type")
	}
}
