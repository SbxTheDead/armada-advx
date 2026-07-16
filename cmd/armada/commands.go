package main

import (
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
)

// command handles one subcommand. cfg is passed so handlers can honour --json.
type command func(c *client, cfg config, args []string) error

var commands = map[string]command{
	"systems":     cmdSystems,
	"system":      cmdSystem,
	"inventory":   cmdInventory,
	"metrics":     cmdMetrics,
	"approve":     cmdApprove,
	"modules":     cmdModules,
	"deploy":      cmdDeploy,
	"deployments": cmdDeployments,
	"deployment":  cmdDeployment,
	"status":      cmdStatus,
	"rm":          cmdRemoveDeployment,
	"join-token":  cmdJoinToken,
}

// --- systems ---

func cmdSystems(c *client, cfg config, args []string) error {
	// Positional key=value pairs become query filters; repeated tag= is allowed.
	q := url.Values{}
	for _, a := range args {
		k, v, ok := strings.Cut(a, "=")
		if !ok {
			return fmt.Errorf("systems: expected key=value filters, got %q", a)
		}
		q.Add(k, v)
	}
	path := "/api/v1/systems"
	if s := q.Encode(); s != "" {
		path += "?" + s
	}
	raw, err := c.do("GET", path, nil)
	if err != nil {
		return err
	}
	if cfg.RawJSON {
		return printJSON(raw)
	}
	return renderSystems(raw)
}

func cmdSystem(c *client, cfg config, args []string) error {
	id, err := oneArg("system", args)
	if err != nil {
		return err
	}
	raw, err := c.do("GET", "/api/v1/systems/"+url.PathEscape(id), nil)
	if err != nil {
		return err
	}
	return printJSON(raw)
}

func cmdInventory(c *client, cfg config, args []string) error {
	id, err := oneArg("inventory", args)
	if err != nil {
		return err
	}
	raw, err := c.do("GET", "/api/v1/systems/"+url.PathEscape(id)+"/inventory", nil)
	if err != nil {
		return err
	}
	return printJSON(raw)
}

func cmdMetrics(c *client, cfg config, args []string) error {
	id, err := oneArg("metrics", args)
	if err != nil {
		return err
	}
	raw, err := c.do("GET", "/api/v1/systems/"+url.PathEscape(id)+"/metrics", nil)
	if err != nil {
		return err
	}
	return printJSON(raw)
}

func cmdApprove(c *client, cfg config, args []string) error {
	id, err := oneArg("approve", args)
	if err != nil {
		return err
	}
	raw, err := c.do("POST", "/api/v1/systems/"+url.PathEscape(id)+"/approve", nil)
	if err != nil {
		return err
	}
	return printJSON(raw)
}

// --- modules ---

func cmdModules(c *client, cfg config, args []string) error {
	raw, err := c.do("GET", "/api/v1/modules", nil)
	if err != nil {
		return err
	}
	if cfg.RawJSON {
		return printJSON(raw)
	}
	return renderModules(raw)
}

// --- deployments ---

// deployFields are the createDeploymentRequest keys a deploy target may set.
// list-valued keys are comma-split; everything else is a plain string.
var deployListFields = map[string]bool{"args": true, "tags": true}
var deployStringFields = map[string]bool{
	"project": true, "region": true, "environment": true,
	"provider": true, "tag": true, "arch": true, "os": true,
}

func cmdDeploy(c *client, cfg config, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("deploy: usage: armada deploy <module> [key=value ...]")
	}
	body := map[string]any{"module": args[0]}
	for _, a := range args[1:] {
		k, v, ok := strings.Cut(a, "=")
		if !ok {
			return fmt.Errorf("deploy: expected key=value, got %q", a)
		}
		switch {
		case deployListFields[k]:
			body[k] = splitList(v)
		case deployStringFields[k]:
			body[k] = v
		default:
			return fmt.Errorf("deploy: unknown target key %q (allowed: %s, %s)",
				k, sortedKeys(deployStringFields), sortedKeys(deployListFields))
		}
	}
	raw, err := c.do("POST", "/api/v1/deployments", body)
	if err != nil {
		return err
	}
	return printJSON(raw)
}

func cmdDeployments(c *client, cfg config, args []string) error {
	raw, err := c.do("GET", "/api/v1/deployments", nil)
	if err != nil {
		return err
	}
	return printJSON(raw)
}

func cmdDeployment(c *client, cfg config, args []string) error {
	id, err := oneArg("deployment", args)
	if err != nil {
		return err
	}
	raw, err := c.do("GET", "/api/v1/deployments/"+url.PathEscape(id), nil)
	if err != nil {
		return err
	}
	if cfg.RawJSON {
		return printJSON(raw)
	}
	return renderDeployment(raw)
}

// cmdStatus shows every deployment with a live rollout summary (how many devices
// are running / crashed / pending), so you can watch a module after deploying it.
func cmdStatus(c *client, cfg config, args []string) error {
	raw, err := c.do("GET", "/api/v1/deployments", nil)
	if err != nil {
		return err
	}
	if cfg.RawJSON {
		return printJSON(raw)
	}
	var list struct {
		Deployments []struct {
			ID     string `json:"id"`
			Module string `json:"module"`
			Auto   bool   `json:"auto"`
		} `json:"deployments"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		return printJSON(raw)
	}
	// Fetch each deployment's summary for the running/crashed counts.
	rows := make([]statusRow, 0, len(list.Deployments))
	for _, d := range list.Deployments {
		row := statusRow{id: d.ID, module: d.Module, auto: d.Auto}
		if detail, err := c.do("GET", "/api/v1/deployments/"+url.PathEscape(d.ID), nil); err == nil {
			var s struct {
				Summary summary `json:"summary"`
			}
			if json.Unmarshal(detail, &s) == nil {
				row.summary = s.Summary
			}
		}
		rows = append(rows, row)
	}
	return renderStatus(rows)
}

func cmdRemoveDeployment(c *client, cfg config, args []string) error {
	id, err := oneArg("rm", args)
	if err != nil {
		return err
	}
	raw, err := c.do("DELETE", "/api/v1/deployments/"+url.PathEscape(id), nil)
	if err != nil {
		return err
	}
	return printJSON(raw)
}

// --- join tokens ---

var jtStringFields = map[string]bool{
	"name": true, "project": true, "region": true,
	"environment": true, "provider": true, "approval": true,
}
var jtIntFields = map[string]bool{"max_uses": true, "ttl_seconds": true}

func cmdJoinToken(c *client, cfg config, args []string) error {
	sub := "list"
	if len(args) > 0 {
		sub, args = args[0], args[1:]
	}
	switch sub {
	case "list":
		raw, err := c.do("GET", "/api/v1/join-tokens", nil)
		if err != nil {
			return err
		}
		return printJSON(raw)
	case "create":
		body := map[string]any{}
		for _, a := range args {
			k, v, ok := strings.Cut(a, "=")
			if !ok {
				return fmt.Errorf("join-token create: expected key=value, got %q", a)
			}
			switch {
			case k == "tags":
				body[k] = splitList(v)
			case jtIntFields[k]:
				n, err := strconv.Atoi(v)
				if err != nil {
					return fmt.Errorf("join-token create: %s must be an integer, got %q", k, v)
				}
				body[k] = n
			case jtStringFields[k]:
				body[k] = v
			default:
				return fmt.Errorf("join-token create: unknown key %q", k)
			}
		}
		raw, err := c.do("POST", "/api/v1/join-tokens", body)
		if err != nil {
			return err
		}
		return printJSON(raw)
	case "revoke", "rm":
		id, err := oneArg("join-token revoke", args)
		if err != nil {
			return err
		}
		raw, err := c.do("DELETE", "/api/v1/join-tokens/"+url.PathEscape(id), nil)
		if err != nil {
			return err
		}
		return printJSON(raw)
	default:
		return fmt.Errorf("join-token: unknown subcommand %q (want list|create|revoke)", sub)
	}
}

// --- helpers ---

func oneArg(cmd string, args []string) (string, error) {
	if len(args) != 1 || args[0] == "" {
		return "", fmt.Errorf("%s: expected exactly one <id> argument", cmd)
	}
	return args[0], nil
}

func splitList(v string) []string {
	var out []string
	for _, p := range strings.Split(v, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func sortedKeys(m map[string]bool) string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return strings.Join(ks, ",")
}
