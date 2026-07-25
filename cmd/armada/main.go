// Command armada is the personal always-on daemon and its local client in one
// binary. `armada daemon` runs the daemon — the process that lives on your
// machine, owns your data, keeps your services alive, and runs scheduled work
// while you are away. Every other subcommand is a thin client that talks to it
// over loopback.
//
// There is no control plane, no account, and no cloud. The daemon answers only
// to you, only on this machine.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/SbxTheDead/armada/internal/daemon"
)

var version = "dev"

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	cmd, args := os.Args[1], os.Args[2:]
	var err error
	switch cmd {
	case "daemon":
		err = runDaemon()
	case "add":
		err = runAdd(args)
	case "do":
		err = runDo(args)
	case "ls", "list":
		err = runList()
	case "status":
		err = runStatus()
	case "digest":
		err = runDigest(args)
	case "bmo":
		err = runBmo(args)
	case "factory":
		err = runFactory(args)
	case "factory-status":
		err = runFactoryStatus(args)
	case "logs":
		err = runLogs(args)
	case "rm", "remove":
		err = runRemove(args)
	case "help", "-h", "--help":
		usage()
	default:
		fmt.Fprintf(os.Stderr, "armada: unknown command %q\n", cmd)
		usage()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "armada: "+err.Error())
		os.Exit(1)
	}
}

func usage() {
	fmt.Print(`armada — your personal always-on daemon

Usage:
  armada daemon                          run the daemon (keep this alive; a service unit does that for you)
  armada do <goal in plain words>        let the daemon's brain turn a request into a task and run it
  armada add [flags] <body>              declare work for the daemon to keep running or run on a schedule
  armada ls                              list tasks and their live state
  armada digest [--since 12h]            what the daemon did while you were away
  armada bmo <face|say|open> [arg]       send a command to the BMO board (its face/body)
  armada factory "<site you want>"       the factory writes, draws, and verifies a site on its own
  armada factory-status <id>             check on a factory run
  armada status                          daemon health at a glance
  armada logs <id>                       show a task's most recent output
  armada rm <id>                         remove a task

add flags:
  --name NAME          human label (default: the body)
  --kind KIND          service (keep alive, default) | scheduled (run on an interval)
  --runtime RUNTIME    command (shell, default) | python (inline source) | binary (a path)
  --every DURATION     for --kind scheduled: e.g. 30m, 6h, 24h
  --arg VALUE          append an argument (repeatable)

Environment:
  ARMADA_ADDR          daemon loopback address (default 127.0.0.1:8099)
  ARMADA_STATE_FILE    task state file (default ~/.armada/tasks.json)
  ARMADA_PYTHON        python interpreter for python-runtime tasks

Factory (armada factory):
  ARMADA_FACTORY_BASE_URL   OpenAI-compatible endpoint (default http://127.0.0.1:11434/v1)
  ARMADA_FACTORY_API_KEY    API key (default ollama)
  ARMADA_FACTORY_MODEL      model name (default qwen2.5:0.5b)
  ARMADA_FACTORY_VISION     1 = the model can critique screenshots
`)
}

func addr() string {
	if a := os.Getenv("ARMADA_ADDR"); a != "" {
		return a
	}
	return "127.0.0.1:8099"
}

// --- daemon ---

func runDaemon() error {
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return daemon.Run(ctx, daemon.Config{
		Addr:              addr(),
		StatePath:         os.Getenv("ARMADA_STATE_FILE"),
		PythonInterpreter: os.Getenv("ARMADA_PYTHON"),
		Version:           version,
	}, log)
}

// --- client commands ---

func runAdd(args []string) error {
	t := daemon.Task{Kind: daemon.KindService, Runtime: daemon.RuntimeCommand}
	var every string
	var body []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		next := func() string { i++; return args[i] }
		switch a {
		case "--name":
			t.Name = next()
		case "--kind":
			t.Kind = daemon.Kind(next())
		case "--runtime":
			t.Runtime = daemon.Runtime(next())
		case "--every":
			every = next()
		case "--arg":
			t.Args = append(t.Args, next())
		default:
			body = append(body, a)
		}
	}
	t.Body = strings.Join(body, " ")
	if t.Body == "" {
		return fmt.Errorf("nothing to run: give a command, script, or path")
	}
	if t.Name == "" {
		t.Name = t.Body
	}
	if every != "" {
		d, err := time.ParseDuration(every)
		if err != nil {
			return fmt.Errorf("bad --every %q: %w", every, err)
		}
		t.Interval = d
		t.Kind = daemon.KindScheduled
	}
	var created daemon.Task
	if err := call(http.MethodPost, "/v1/tasks", t, &created); err != nil {
		return err
	}
	fmt.Printf("added %s  %s (%s/%s)\n", created.ID, created.Name, created.Kind, created.Runtime)
	return nil
}

func runDo(args []string) error {
	goal := strings.TrimSpace(strings.Join(args, " "))
	if goal == "" {
		return fmt.Errorf("usage: armada do <what you want, in plain words>")
	}
	var created daemon.Task
	if err := call(http.MethodPost, "/v1/plan", map[string]string{"goal": goal}, &created); err != nil {
		return err
	}
	fmt.Printf("the daemon understood that as:\n  %s  (%s/%s)\n  %s\n",
		created.Name, created.Kind, created.Runtime, created.Body)
	return nil
}

func runList() error {
	var tasks []daemon.Task
	if err := call(http.MethodGet, "/v1/tasks", nil, &tasks); err != nil {
		return err
	}
	if len(tasks) == 0 {
		fmt.Println("no tasks yet — try: armada add --name hello 'echo hi'")
		return nil
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tNAME\tKIND\tRUNTIME\tSTATE\tRUNS\tLAST EXIT")
	for _, t := range tasks {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%d\t%d\n",
			t.ID, truncate(t.Name, 32), t.Kind, t.Runtime, t.State, t.Runs, t.LastExit)
	}
	return tw.Flush()
}

func runDigest(args []string) error {
	path := "/v1/digest"
	for i := 0; i < len(args)-1; i++ {
		if args[i] == "--since" {
			path += "?since=" + args[i+1]
		}
	}
	var d daemon.Digest
	if err := call(http.MethodGet, path, nil, &d); err != nil {
		return err
	}
	if d.Summary != "" {
		fmt.Println(d.Summary)
		fmt.Println()
	}
	fmt.Printf("since %s — %d task(s) active, %d failed\n", d.Since.Local().Format("Mon 15:04"), d.Ran, d.Failed)
	fmt.Print(d.Raw)
	return nil
}

func runStatus() error {
	var s daemon.Status
	if err := call(http.MethodGet, "/v1/status", nil, &s); err != nil {
		return err
	}
	fmt.Printf("armada %s — up %s, %d task(s), brain: %s\n", s.Version, s.Uptime, s.Tasks, s.Brain)
	for state, n := range s.ByState {
		fmt.Printf("  %-8s %d\n", state, n)
	}
	return nil
}

func runLogs(args []string) error {
	if len(args) < 1 {
		return fmt.Errorf("usage: armada logs <id>")
	}
	var t daemon.Task
	if err := call(http.MethodGet, "/v1/tasks/"+args[0], nil, &t); err != nil {
		return err
	}
	if t.Output == "" {
		fmt.Println("(no output yet)")
		return nil
	}
	fmt.Print(t.Output)
	if !strings.HasSuffix(t.Output, "\n") {
		fmt.Println()
	}
	return nil
}

func runRemove(args []string) error {
	if len(args) < 1 {
		return fmt.Errorf("usage: armada rm <id>")
	}
	if err := call(http.MethodDelete, "/v1/tasks/"+args[0], nil, nil); err != nil {
		return err
	}
	fmt.Printf("removed %s\n", args[0])
	return nil
}

// runBmo queues a command for the BMO board: it polls /v1/bmo/next and acts on
// what the daemon hands it — "face <state>" drives the face, "say <text>" puts
// a line on its screen.
func runBmo(args []string) error {
	if len(args) < 1 {
		return fmt.Errorf("usage: armada bmo <face|say> [arg]")
	}
	action := args[0]
	arg := strings.TrimSpace(strings.Join(args[1:], " "))
	var cmd struct {
		ID     int64  `json:"id"`
		Action string `json:"action"`
		Arg    string `json:"arg"`
	}
	if err := call(http.MethodPost, "/v1/bmo", map[string]string{"action": action, "arg": arg}, &cmd); err != nil {
		return err
	}
	fmt.Printf("queued #%d for bmo: %s %s\n", cmd.ID, cmd.Action, cmd.Arg)
	return nil
}

// factoryRun mirrors the daemon's factory run status for the CLI.
type factoryRun struct {
	ID         string `json:"id"`
	Goal       string `json:"goal"`
	State      string `json:"state"`
	Iterations []struct {
		N         int      `json:"n"`
		Issues    []string `json:"issues"`
		Artifacts []string `json:"artifacts"`
	} `json:"iterations"`
	Artifacts []string `json:"artifacts"`
	OK        bool     `json:"ok"`
	Err       string   `json:"error"`
}

// runFactory hands the factory one requirement; the daemon does the rest —
// write, draw, look, fix — in the background.
func runFactory(args []string) error {
	goal := strings.TrimSpace(strings.Join(args, " "))
	if goal == "" {
		return fmt.Errorf("usage: armada factory <the site you want, in plain words>")
	}
	var run factoryRun
	if err := call(http.MethodPost, "/v1/factory", map[string]string{"goal": goal}, &run); err != nil {
		return err
	}
	fmt.Printf("factory run %s is %s\n", run.ID, run.State)
	fmt.Printf("  watch:  armada factory-status %s\n", run.ID)
	fmt.Printf("  site:   http://%s/v1/factory/%s/site/  (once done)\n", addr(), run.ID)
	return nil
}

// runFactoryStatus shows where a run stands: state, the iterations so far with
// their issue counts, and whether the final site passed clean.
func runFactoryStatus(args []string) error {
	if len(args) < 1 {
		return fmt.Errorf("usage: armada factory-status <id>")
	}
	var run factoryRun
	if err := call(http.MethodGet, "/v1/factory/"+args[0], nil, &run); err != nil {
		return err
	}
	fmt.Printf("factory run %s — %s\n", run.ID, run.State)
	fmt.Printf("goal: %s\n", run.Goal)
	for _, it := range run.Iterations {
		fmt.Printf("  iteration %d: %d issue(s)\n", it.N, len(it.Issues))
		for _, issue := range it.Issues {
			fmt.Printf("    - %s\n", issue)
		}
	}
	if run.State == "done" {
		fmt.Printf("ok: %t\n", run.OK)
		fmt.Printf("artifacts: %s\n", strings.Join(run.Artifacts, ", "))
		fmt.Printf("site: http://%s/v1/factory/%s/site/\n", addr(), run.ID)
	}
	if run.Err != "" {
		fmt.Printf("error: %s\n", run.Err)
	}
	return nil
}

// --- local API client ---

func call(method, path string, body, out any) error {
	var reqBody io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reqBody = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, "http://"+addr()+path, reqBody)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("cannot reach the daemon at %s — is it running? (armada daemon)", addr())
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		var e struct {
			Error string `json:"error"`
		}
		b, _ := io.ReadAll(resp.Body)
		_ = json.Unmarshal(b, &e)
		if e.Error != "" {
			return fmt.Errorf("%s", e.Error)
		}
		return fmt.Errorf("daemon returned %s", resp.Status)
	}
	if out != nil {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	return nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n-1] + "…"
}
