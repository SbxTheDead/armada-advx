package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"
)

// printJSON writes an indented copy of raw to stdout. Invalid JSON is written
// through verbatim so nothing is ever silently swallowed.
func printJSON(raw json.RawMessage) error {
	var buf bytes.Buffer
	if err := json.Indent(&buf, raw, "", "  "); err != nil {
		os.Stdout.Write(raw)
		fmt.Println()
		return nil
	}
	buf.WriteByte('\n')
	_, err := buf.WriteTo(os.Stdout)
	return err
}

// renderSystems prints the systems list as a table: the flagship operator view.
func renderSystems(raw json.RawMessage) error {
	var payload struct {
		Systems []struct {
			ID        string `json:"id"`
			Name      string `json:"name"`
			FQDN      string `json:"fqdn"`
			OS        string `json:"os"`
			Arch      string `json:"arch"`
			Health    string `json:"health"`
			Lifecycle string `json:"lifecycle"`
		} `json:"systems"`
		Count int `json:"count"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return printJSON(raw) // shape changed — never hide data
	}
	if payload.Count == 0 {
		fmt.Println("no systems")
		return nil
	}
	tw := table("ID", "NAME", "OS/ARCH", "HEALTH", "LIFECYCLE")
	for _, s := range payload.Systems {
		name := s.Name
		if name == "" {
			name = s.FQDN
		}
		osArch := strings.TrimSuffix(s.OS+"/"+s.Arch, "/")
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", s.ID, dash(name), dash(osArch), dash(s.Health), dash(s.Lifecycle))
	}
	tw.Flush()
	fmt.Printf("\n%d system(s)\n", payload.Count)
	return nil
}

// renderModules prints the deployable module catalog as a table.
func renderModules(raw json.RawMessage) error {
	var payload struct {
		Modules []struct {
			Name    string   `json:"name"`
			Runtime string   `json:"runtime"`
			Targets []string `json:"targets"`
		} `json:"modules"`
		Count int `json:"count"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return printJSON(raw)
	}
	if payload.Count == 0 {
		fmt.Println("no modules published")
		return nil
	}
	tw := table("MODULE", "RUNTIME", "TARGETS")
	for _, m := range payload.Modules {
		targets := "-"
		if len(m.Targets) > 0 {
			targets = strings.Join(m.Targets, ", ")
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\n", m.Name, dash(m.Runtime), targets)
	}
	tw.Flush()
	return nil
}

func table(headers ...string) *tabwriter.Writer {
	tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, strings.Join(headers, "\t"))
	return tw
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func usage(w io.Writer) {
	fmt.Fprint(w, `armada — operator CLI for the Armada control plane

Usage:
  armada [connection flags] <command> [arguments]

Connection (flag > env > ~/.armada):
  --url,   -u URL     control-plane base URL   (ARMADA_URL)
  --token, -t TOKEN   operator bearer token    (ARMADA_TOKEN)
  --insecure, -k      skip TLS verification     (ARMADA_INSECURE, dev only)
  --timeout DURATION  request timeout, e.g. 10s (default 30s)
  --json,  -j         raw JSON output where a table would otherwise be shown

Systems:
  systems [key=value ...]   list/filter devices (e.g. region=eu-west health=healthy)
  system <id>               device detail
  inventory <id>            latest inventory snapshot
  metrics <id>              latest heartbeat metrics
  approve <id>              approve a manual-join device

Modules & deployments:
  modules                          list deployable modules
  deploy <module> [key=value ...]  deploy a module to a filtered target set
                                   keys: project region environment provider tag
                                         arch os tags=a,b args=--flag,value
  deployments                      list deployments
  deployment <id>                  deployment detail + rollout status
  rm <id>                          remove a deployment

Join tokens:
  join-token list                       list reusable join keys
  join-token create [key=value ...]     create one (name= region= ttl_seconds= max_uses= ...)
  join-token revoke <id>                revoke one

Other:
  version    print client version
  help       show this help

Config file ~/.armada (KEY=VALUE lines):
  ARMADA_URL=https://control.example.com
  ARMADA_TOKEN='op-secret'
`)
}
