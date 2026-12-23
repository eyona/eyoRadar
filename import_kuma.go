package main

import (
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"eyoradar/internal/config"
	"eyoradar/internal/kuma"
	"eyoradar/internal/store"
)

// importKuma brings the monitors of an Uptime Kuma database, and what it knows
// of their past, into this node's database. Without apply it goes through the
// same steps and undoes them: the report is what a real run would do.
func importKuma(configPath, kumaPath string, apply bool, out io.Writer) error {
	dbPath, site, err := config.NodeDatabase(configPath)
	if err != nil {
		return err
	}
	// Imported probes in an empty database would keep the first start from
	// loading the ones of the configuration file.
	notReady := fmt.Errorf("%s is not initialized yet: start eyoRadar once with this configuration, then import", dbPath)
	if _, err := os.Stat(dbPath); err != nil {
		return notReady
	}
	src, err := kuma.Open(kumaPath)
	if err != nil {
		return err
	}
	defer src.Close()
	probes, err := src.Probes()
	if err != nil {
		return fmt.Errorf("reading %s: %w", kumaPath, err)
	}

	st, err := store.Open(dbPath)
	if err != nil {
		return err
	}
	defer st.Close()
	if _, ok, err := st.GetSettings(); err != nil {
		return err
	} else if !ok {
		return notReady
	}
	existing := map[string]config.Monitor{}
	rows, err := st.ListMonitors()
	if err != nil {
		return err
	}
	for _, r := range rows {
		m, err := config.ParseMonitor([]byte(r.YAML))
		if err != nil {
			return fmt.Errorf("probe %q: %w", r.Name, err)
		}
		existing[r.Name] = m
	}
	if apply {
		// The next start resumes the hourly rollup from its newest hour, which
		// the import moves forward: bring it up to date first.
		var since time.Time
		if last, ok, err := st.MaxRollupBucket(); err != nil {
			return err
		} else if ok {
			since = last.Add(-2 * time.Hour)
		}
		if err := st.RollupHourlySince(since); err != nil {
			return err
		}
	}

	fmt.Fprintf(out, "Uptime Kuma database, format %s\n\n", src.Format())
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "PROBE\tTYPE\tRESULT\tHISTORY FROM\tOUTAGES")
	var created, kept, skipped int
	var remarks []string
	for _, p := range probes {
		m := p.Monitor
		line := func(result, from, outages string) {
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", m.Name, p.Kind, result, from, outages)
		}
		if p.Unsupported != "" {
			skipped++
			line("not imported", "-", "-")
			remarks = append(remarks, fmt.Sprintf("%s: not imported, %s", m.Name, p.Unsupported))
			continue
		}
		if old, ok := existing[m.Name]; ok && !kuma.SameTarget(old, m) {
			skipped++
			line("not imported", "-", "-")
			remarks = append(remarks, fmt.Sprintf("%s: not imported, another probe already has this name", m.Name))
			continue
		}
		hours, outages, err := src.History(p)
		if err != nil {
			return fmt.Errorf("history of %q: %w", m.Name, err)
		}
		y, err := config.MarshalMonitor(m)
		if err != nil {
			return err
		}
		res, err := st.ImportProbe(site, store.ImportedProbe{
			Name: m.Name, Type: m.Type, Group: m.Group, YAML: string(y), Enabled: p.Enabled,
			Hours: hours, Incidents: outages,
		}, !apply)
		if err != nil {
			return fmt.Errorf("importing %q: %w", m.Name, err)
		}
		result := "new, active"
		switch {
		case !res.Created:
			result = "already there"
			kept++
		case !p.Enabled:
			result = "new, paused"
			created++
		default:
			created++
		}
		from := "nothing to add"
		if res.Hours > 0 {
			from = res.From.Format("2006-01-02")
		}
		line(result, from, fmt.Sprint(res.Incidents))
		if res.Created {
			if len(p.Blocked) > 0 {
				remarks = append(remarks, fmt.Sprintf("%s: paused, to check by hand (no equivalent for: %s)", m.Name, strings.Join(p.Blocked, "; ")))
			}
			for _, n := range p.Notes {
				remarks = append(remarks, fmt.Sprintf("%s: %s", m.Name, n))
			}
		}
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	if len(remarks) > 0 {
		fmt.Fprintln(out, "\nTo know:")
		for _, r := range remarks {
			fmt.Fprintln(out, "  -", r)
		}
	}
	fmt.Fprintf(out, "\n%d new, %d already there, %d not imported.\n", created, kept, skipped)
	if !apply {
		fmt.Fprintln(out, "Nothing was written. Run again with -apply to import.")
		return nil
	}
	fmt.Fprintln(out, "Imported. Restart eyoRadar (or send it SIGHUP) to load the new probes.\n"+
		"Notifications are not imported: these probes alert on your default channels.")
	return nil
}
