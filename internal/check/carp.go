package check

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"eyoradar/internal/config"
)

// carpCheck queries an OPNsense firewall's CARP virtual-IP state via its API and
// asserts the expected role. It authenticates with an API key/secret pair over
// HTTP Basic auth. Two endpoints exist across OPNsense versions; we try the
// modern one first and fall back to the legacy one.
//
// Note on split-brain: a single firewall's API only reports its own VHIDs, so a
// true "two MASTER" split-brain across an HA pair is not visible from one host.
// Monitor each firewall as its own site and use multi-site consolidation to spot
// the divergence; here "any-consistent" flags the locally observable fault (INIT).
type carpCheck struct {
	endpoints   []string // full URLs to try in order
	key, secret string
	vhid        int // 0 = all
	expect      string
	client      *http.Client
}

func newCARPCheck(m config.Monitor) (*carpCheck, error) {
	base := strings.TrimRight(m.URL, "/")
	tr := &http.Transport{}
	if m.Insecure {
		tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	}
	return &carpCheck{
		endpoints: []string{
			base + "/api/diagnostics/interface/get_vip_status",
			base + "/api/diagnostics/interface/getVip",
		},
		key:    m.APIKey,
		secret: m.APISecret,
		vhid:   m.VHID,
		expect: m.ExpectState,
		client: &http.Client{Transport: tr},
	}, nil
}

// carpVIP is one CARP virtual IP as reported by OPNsense. Fields are strings in
// the API; vhid can be "1" or "1@em0".
type carpVIP struct {
	Vhid      string `json:"vhid"`
	Mode      string `json:"mode"`
	Status    string `json:"status"`
	StatusTxt string `json:"status_txt"`
	Interface string `json:"interface"`
}

type carpResp struct {
	Rows []carpVIP `json:"rows"`
}

func (c *carpCheck) Check(ctx context.Context) (bool, string) {
	var vips []carpVIP
	var lastErr string
	for _, url := range c.endpoints {
		rows, err := c.fetch(ctx, url)
		if err != "" {
			lastErr = err
			continue
		}
		vips = rows
		lastErr = ""
		break
	}
	if lastErr != "" {
		return false, lastErr
	}

	// Keep CARP VIPs, optionally filtered to one VHID.
	type vip struct {
		vhid   int
		status string
	}
	var watched []vip
	for _, r := range vips {
		if r.Mode != "" && !strings.EqualFold(r.Mode, "carp") {
			continue
		}
		n := parseVHID(r.Vhid)
		if c.vhid != 0 && n != c.vhid {
			continue
		}
		status := strings.ToUpper(r.Status)
		if status == "" {
			status = strings.ToUpper(r.StatusTxt)
		}
		watched = append(watched, vip{n, status})
	}
	if len(watched) == 0 {
		if c.vhid != 0 {
			return false, fmt.Sprintf("no CARP VHID %d found", c.vhid)
		}
		return false, "no CARP VIPs reported"
	}
	sort.Slice(watched, func(i, j int) bool { return watched[i].vhid < watched[j].vhid })

	parts := make([]string, len(watched))
	for i, v := range watched {
		parts[i] = fmt.Sprintf("VHID %d=%s", v.vhid, v.status)
	}
	breakdown := strings.Join(parts, ", ")

	switch c.expect {
	case "MASTER", "BACKUP":
		for _, v := range watched {
			if v.status != c.expect {
				return false, fmt.Sprintf("expected all %s: %s", c.expect, breakdown)
			}
		}
	default: // any-consistent: no VHID may be INIT (locally observable fault)
		for _, v := range watched {
			if v.status == "INIT" || v.status == "" {
				return false, fmt.Sprintf("VHID %d in %s state: %s", v.vhid, v.status, breakdown)
			}
		}
	}
	return true, ""
}

func (c *carpCheck) fetch(ctx context.Context, url string) (rows []carpVIP, errMsg string) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err.Error()
	}
	req.SetBasicAuth(c.key, c.secret)
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, err.Error()
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, fmt.Sprintf("status %d (check api_key/api_secret)", resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, fmt.Sprintf("status %d from %s", resp.StatusCode, url)
	}
	var parsed carpResp
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&parsed); err != nil {
		return nil, fmt.Sprintf("parsing CARP response: %v", err)
	}
	if len(parsed.Rows) == 0 {
		return nil, "no rows in CARP response"
	}
	return parsed.Rows, ""
}

// parseVHID extracts the leading integer from values like "1" or "1@em0".
func parseVHID(s string) int {
	s = strings.TrimSpace(s)
	end := 0
	for end < len(s) && s[end] >= '0' && s[end] <= '9' {
		end++
	}
	if end == 0 {
		return 0
	}
	n, _ := strconv.Atoi(s[:end])
	return n
}
