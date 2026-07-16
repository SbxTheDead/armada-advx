package main

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// globalOpts are the connection settings collected from the command line before
// a subcommand runs. A nil pointer means "not set on the command line", so the
// environment and config file can still supply the value.
type globalOpts struct {
	url      *string
	token    *string
	insecure *bool
	timeout  *time.Duration
	rawJSON  bool // force raw JSON output even where a table is available
}

// config is the fully resolved connection configuration.
type config struct {
	URL      string
	Token    string
	Insecure bool
	Timeout  time.Duration
	RawJSON  bool
}

// parseGlobals extracts the global flags from anywhere in argv and returns the
// remaining (subcommand + its args) untouched. It intentionally understands only
// the connection flags; per-command arguments are positional key=value pairs.
func parseGlobals(argv []string) (globalOpts, []string, error) {
	var o globalOpts
	var rest []string

	// need reports whether flag f consumes the following argument as its value.
	value := func(flag string, i *int) (string, error) {
		// Support both "--url X" and "--url=X".
		if eq := strings.IndexByte(flag, '='); eq >= 0 {
			return flag[eq+1:], nil
		}
		if *i+1 >= len(argv) {
			return "", fmt.Errorf("flag %s needs a value", flag)
		}
		*i++
		return argv[*i], nil
	}

	for i := 0; i < len(argv); i++ {
		a := argv[i]
		name := a
		if eq := strings.IndexByte(a, '='); eq >= 0 {
			name = a[:eq]
		}
		switch name {
		case "--url", "-u":
			v, err := value(a, &i)
			if err != nil {
				return o, nil, err
			}
			o.url = &v
		case "--token", "-t":
			v, err := value(a, &i)
			if err != nil {
				return o, nil, err
			}
			o.token = &v
		case "--timeout":
			v, err := value(a, &i)
			if err != nil {
				return o, nil, err
			}
			d, err := time.ParseDuration(v)
			if err != nil {
				return o, nil, fmt.Errorf("invalid --timeout %q: %w", v, err)
			}
			o.timeout = &d
		case "--insecure", "-k":
			t := true
			o.insecure = &t
		case "--json", "-j":
			o.rawJSON = true
		default:
			rest = append(rest, a)
		}
	}
	return o, rest, nil
}

// resolveConfig layers command line over environment over the ~/.armada file.
func resolveConfig(o globalOpts) (config, error) {
	file, err := loadConfigFile()
	if err != nil {
		return config{}, err
	}

	pick := func(flag *string, env, key string) string {
		if flag != nil {
			return *flag
		}
		if v := os.Getenv(env); v != "" {
			return v
		}
		return file[key]
	}

	cfg := config{
		URL:     strings.TrimRight(pick(o.url, "ARMADA_URL", "ARMADA_URL"), "/"),
		Token:   pick(o.token, "ARMADA_TOKEN", "ARMADA_TOKEN"),
		Timeout: 30 * time.Second,
		RawJSON: o.rawJSON,
	}

	// Insecure: flag wins, then env, then file.
	switch {
	case o.insecure != nil:
		cfg.Insecure = *o.insecure
	case os.Getenv("ARMADA_INSECURE") != "":
		cfg.Insecure = truthy(os.Getenv("ARMADA_INSECURE"))
	case file["ARMADA_INSECURE"] != "":
		cfg.Insecure = truthy(file["ARMADA_INSECURE"])
	}

	if o.timeout != nil {
		cfg.Timeout = *o.timeout
	} else if v := os.Getenv("ARMADA_TIMEOUT"); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			cfg.Timeout = d
		}
	}

	if cfg.URL == "" {
		return cfg, fmt.Errorf("no control-plane URL: pass --url, or set ARMADA_URL (or put it in ~/.armada)")
	}
	if cfg.Token == "" {
		return cfg, fmt.Errorf("no operator token: pass --token, or set ARMADA_TOKEN (or put it in ~/.armada)")
	}
	return cfg, nil
}

// loadConfigFile reads ~/.armada as KEY=VALUE lines. A missing file is not an
// error — the environment and flags may supply everything.
func loadConfigFile() (map[string]string, error) {
	out := map[string]string{}
	home, err := os.UserHomeDir()
	if err != nil {
		return out, nil
	}
	f, err := os.Open(filepath.Join(home, ".armada"))
	if err != nil {
		return out, nil // absent is fine
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		out[strings.TrimSpace(k)] = unquote(strings.TrimSpace(v))
	}
	return out, sc.Err()
}

// unquote strips a single matching pair of surrounding quotes, so tokens with
// shell-special characters can be stored quoted in ~/.armada.
func unquote(s string) string {
	if len(s) >= 2 {
		if (s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'') {
			return s[1 : len(s)-1]
		}
	}
	return s
}

func truthy(s string) bool {
	b, err := strconv.ParseBool(strings.TrimSpace(s))
	return err == nil && b
}
