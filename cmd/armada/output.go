package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/SbxTheDead/armada/internal/banner"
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

// summary mirrors the server's DeploymentSummary.
type summary struct {
	Total   int `json:"total"`
	Running int `json:"running"`
	Crashed int `json:"crashed"`
	Pending int `json:"pending"`
	Stopped int `json:"stopped"`
}

type statusRow struct {
	id      string
	module  string
	auto    bool
	summary summary
}

// renderStatus prints one row per deployment with its live rollout counts.
func renderStatus(rows []statusRow) error {
	if len(rows) == 0 {
		fmt.Println("no deployments")
		return nil
	}
	tw := table("MODULE", "ID", "SOURCE", "DEVICES", "RUNNING", "CRASHED", "PENDING")
	for _, r := range rows {
		src := "manual"
		if r.auto {
			src = "auto"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%d\t%d\t%d\n",
			r.module, shortID(r.id), src, r.summary.Total, r.summary.Running, r.summary.Crashed, r.summary.Pending)
	}
	tw.Flush()
	return nil
}

// renderDeployment prints a deployment's rollout summary and per-device services.
func renderDeployment(raw json.RawMessage) error {
	var d struct {
		Deployment struct {
			ID      string   `json:"id"`
			Module  string   `json:"module"`
			Runtime string   `json:"runtime"`
			Args    []string `json:"args"`
			Auto    bool     `json:"auto"`
		} `json:"deployment"`
		Summary  summary `json:"summary"`
		Services []struct {
			SystemID     string `json:"system_id"`
			State        string `json:"state"`
			Restarts     int    `json:"restarts"`
			LastExitCode int    `json:"last_exit_code"`
			Desired      bool   `json:"desired"`
			Error        string `json:"error"`
		} `json:"services"`
	}
	if err := json.Unmarshal(raw, &d); err != nil {
		return printJSON(raw)
	}
	src := "manual"
	if d.Deployment.Auto {
		src = "auto"
	}
	fmt.Printf("%s  (%s, %s)  module=%s\n", d.Deployment.Module, shortID(d.Deployment.ID), src, d.Deployment.Runtime)
	if len(d.Deployment.Args) > 0 {
		fmt.Printf("args: %s\n", strings.Join(d.Deployment.Args, " "))
	}
	fmt.Printf("rollout: %d device(s) — %d running, %d crashed, %d pending, %d stopped\n\n",
		d.Summary.Total, d.Summary.Running, d.Summary.Crashed, d.Summary.Pending, d.Summary.Stopped)
	if len(d.Services) == 0 {
		fmt.Println("no devices yet")
		return nil
	}
	tw := table("DEVICE", "STATE", "RESTARTS", "EXIT", "ERROR")
	for _, s := range d.Services {
		state := s.State
		if !s.Desired {
			state += " (stopping)"
		}
		fmt.Fprintf(tw, "%s\t%s\t%d\t%d\t%s\n", shortID(s.SystemID), state, s.Restarts, s.LastExitCode, dash(oneLine(s.Error)))
	}
	tw.Flush()
	return nil
}

// shortID trims a long hex id to its first 12 chars for readable tables.
func shortID(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

// oneLine collapses newlines so an error field stays on a single table row.
func oneLine(s string) string {
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	if len(s) > 60 {
		s = s[:60] + "…"
	}
	return s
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
	if f, ok := w.(*os.File); ok {
		banner.Show(f, "operator console")
	}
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
  status                           all deployments with live running/crashed counts
  deployments                      list deployments
  deployment <id>                  deployment detail + per-device rollout status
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
