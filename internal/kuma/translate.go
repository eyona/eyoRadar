package kuma

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"eyoradar/internal/config"

	"github.com/miekg/dns"
)

// certWarn is the notice given before a certificate expires where Kuma had its
// expiry notification on (it sends one at 21, 14 and 7 days).
const certWarn = config.Duration(14 * 24 * time.Hour)

// translate maps one Kuma monitor to a probe. Whatever cannot be carried over
// is said: in Blocked when it would change the verdict, in Notes otherwise.
func translate(r row) Probe {
	p := Probe{ID: int64(r.int("id")), Kind: r.str("type"), created: r.time("created_date")}
	m := &p.Monitor

	interval := time.Duration(r.int("interval")) * time.Second
	m.Interval = config.Duration(interval)
	if t := r.num("timeout"); t > 0 {
		m.Timeout = config.Duration(time.Duration(t * float64(time.Second)))
	}
	// Kuma's "retries" are failures spaced by an interval before it alerts:
	// that is our failure_threshold, not our immediate retries.
	m.FailureThreshold = r.int("maxretries") + 1
	if n := r.int("resend_interval"); n > 0 {
		m.Realert = config.Duration(time.Duration(n) * interval)
	}
	if r.bool("upside_down") {
		p.block("upside-down mode")
	}
	if c := r.str("conditions"); c != "" && c != "[]" && c != "null" {
		p.block("conditions")
	}

	switch p.Kind {
	case "http", "keyword":
		m.Type = "http"
		p.http(r)
	case "websocket-upgrade":
		m.Type = "websocket"
		m.URL = r.str("url")
		if u, err := url.Parse(m.URL); err == nil && u.User != nil {
			pass, _ := u.User.Password()
			p.header("Authorization", basic(u.User.Username(), pass))
			u.User = nil
			m.URL = u.String()
		}
		p.webCommon(r)
		if codes := statusCodes(r); len(codes) > 0 && !contains(codes, "1000") && !contains(codes, "1000-1999") {
			p.block("accepted close codes " + strings.Join(codes, ", "))
		}
	case "ping":
		m.Type = "ping"
		m.Host = r.str("hostname")
		m.Count = r.int("ping_count")
	case "port":
		m.Type = "tcp"
		m.Host, m.Port = r.str("hostname"), r.int("port")
	case "dns":
		m.Type = "dns"
		p.dns(r)
	case "postgres":
		m.Type = "postgres"
		m.DSN = postgresDSN(r.str("database_connection_string"))
		m.Query = r.str("database_query")
		if m.Query == "" {
			m.Query = "SELECT 1"
		}
		m.Rule = "rows >= 0" // Kuma only asks that the query succeeds
	case "redis":
		m.Type = "redis"
		p.redis(r.str("database_connection_string"))
	case "smtp":
		m.Type = "smtp"
		m.Host, m.Port = r.str("hostname"), r.int("port")
		if m.Port == 0 {
			m.Port = 25
		}
		switch r.str("smtp_security") {
		case "secure":
			m.SMTPS = true
		case "starttls":
			m.StartTLS = true
		}
	default:
		p.Unsupported = fmt.Sprintf("no equivalent for type %q", p.Kind)
	}
	return p
}

func (p *Probe) block(why string) { p.Blocked = append(p.Blocked, why) }
func (p *Probe) note(what string) { p.Notes = append(p.Notes, what) }

// header sets a header unless the monitor's own headers already have it.
func (p *Probe) header(name, value string) {
	for k := range p.Monitor.Headers {
		if strings.EqualFold(k, name) {
			return
		}
	}
	if p.Monitor.Headers == nil {
		p.Monitor.Headers = map[string]string{}
	}
	p.Monitor.Headers[name] = value
}

func basic(user, pass string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+pass))
}

// webCommon carries what http and websocket share: headers, authentication,
// certificate expiry, proxy.
func (p *Probe) webCommon(r row) {
	m := &p.Monitor
	if raw := r.str("headers"); raw != "" {
		var hs map[string]any
		if err := json.Unmarshal([]byte(raw), &hs); err != nil {
			p.block("unreadable headers")
		}
		for k, v := range hs {
			if strings.EqualFold(k, "Host") {
				p.block("Host header")
				continue
			}
			p.header(k, fmt.Sprint(v))
		}
	}
	switch auth := r.str("auth_method"); auth {
	case "", "null":
	case "basic":
		p.header("Authorization", basic(r.str("basic_auth_user"), r.str("basic_auth_pass")))
	case "bearer":
		p.header("Authorization", "Bearer "+r.str("bearer_token"))
	default:
		p.block(auth + " authentication")
	}
	secure := strings.HasPrefix(m.URL, "https:") || strings.HasPrefix(m.URL, "wss:")
	if secure && r.bool("expiry_notification") && !r.bool("ignore_tls") {
		m.CertExpiryWarn = certWarn
	}
	if r.int("proxy_id") != 0 {
		p.block("proxy")
	}
}

func (p *Probe) http(r row) {
	m := &p.Monitor
	m.URL = r.str("url")
	if method := strings.ToUpper(r.str("method")); method != "GET" {
		m.Method = method
	}
	p.webCommon(r)
	m.Insecure = r.bool("ignore_tls")
	if r.str("body") != "" {
		p.block("request body")
	}
	switch codes := statusCodes(r); {
	case len(codes) == 0 || len(codes) == 1 && codes[0] == "200-299":
	case len(codes) == 1 && isCode(codes[0]):
		m.ExpectStatus, _ = strconv.Atoi(codes[0])
	default:
		p.block("accepted status codes " + strings.Join(codes, ", "))
	}
	if v, ok := r["maxredirects"]; ok && v != nil && r.int("maxredirects") == 0 {
		p.note("redirects are followed, Kuma did not")
	}
	if p.Kind == "keyword" {
		if r.bool("invert_keyword") {
			p.block("inverted keyword")
		}
		m.BodyRegex = keywordRegex(r.str("keyword"))
	}
}

func isCode(s string) bool { n, err := strconv.Atoi(s); return err == nil && n >= 100 && n < 600 }

func statusCodes(r row) []string {
	var codes []string
	json.Unmarshal([]byte(r.str("accepted_statuscodes_json")), &codes)
	return codes
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// keywordRegex matches the keyword literally. Kuma compacts a JSON answer before
// searching it, so a keyword such as "status":"ok" also matched a page written
// with spaces: around JSON punctuation, ours allows them.
func keywordRegex(kw string) string {
	if !strings.Contains(kw, `"`) {
		return regexp.QuoteMeta(kw)
	}
	var b strings.Builder
	for _, c := range kw {
		if q := regexp.QuoteMeta(string(c)); strings.ContainsRune(":,{}[]", c) {
			b.WriteString(`\s*` + q + `\s*`)
		} else {
			b.WriteString(q)
		}
	}
	return b.String()
}

func (p *Probe) dns(r row) {
	m := &p.Monitor
	m.Query = r.str("hostname")
	m.RecordType = strings.ToUpper(r.str("dns_resolve_type"))
	if m.RecordType == "PTR" { // Kuma takes the address, a resolver its arpa name
		if name, err := dns.ReverseAddr(m.Query); err == nil {
			m.Query = name
		}
	}
	servers := strings.FieldsFunc(r.str("dns_resolve_server"), func(c rune) bool { return c == ',' || c == ' ' })
	if len(servers) > 0 {
		m.Host = strings.Trim(servers[0], "[]")
	}
	if len(servers) > 1 {
		p.note("only the first resolver is kept (" + m.Host + ")")
	}
	m.Port = r.int("port")
	m.Rule = "rows > 0"
}

// postgresDSN rewrites node-postgres' "ssl" parameter, which pgx rejects.
func postgresDSN(dsn string) string {
	u, err := url.Parse(dsn)
	if err != nil || u.Host == "" {
		return dsn
	}
	q := u.Query()
	if !q.Has("ssl") {
		return dsn
	}
	mode := "disable"
	if v := q.Get("ssl"); v == "true" || v == "1" {
		mode = "require"
	}
	q.Del("ssl")
	if !q.Has("sslmode") {
		q.Set("sslmode", mode)
	}
	u.RawQuery = q.Encode()
	return u.String()
}

func (p *Probe) redis(dsn string) {
	m := &p.Monitor
	u, err := url.Parse(dsn)
	if err != nil || u.Hostname() == "" {
		p.Unsupported = "unreadable connection string"
		return
	}
	if u.Scheme == "rediss" {
		p.Unsupported = "redis over TLS"
		return
	}
	m.Host = u.Hostname()
	if port := u.Port(); port != "" {
		m.Port, _ = strconv.Atoi(port)
	}
	if u.User != nil {
		m.Password, _ = u.User.Password()
		if name := u.User.Username(); name != "" && name != "default" {
			p.block("redis user name")
		}
	}
}

// SameTarget reports whether two probes watch the same thing: the history of
// one then belongs to the other.
func SameTarget(a, b config.Monitor) bool {
	return a.Type == b.Type && a.URL == b.URL && a.Query == b.Query &&
		net.JoinHostPort(a.Host, strconv.Itoa(a.Port)) == net.JoinHostPort(b.Host, strconv.Itoa(b.Port)) &&
		(a.DSN == "") == (b.DSN == "")
}
