// Command aegisforge is the AegisForge control-plane binary.
//
//	aegisforge serve    run migrations, the River worker and the HTTP APIs
//	aegisforge submit   enqueue an issue via the admin API
//	aegisforge status   show a run's state, artifacts and PR
//	aegisforge audit    print a run's audit trail
//	aegisforge version  print the version
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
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

	"github.com/lijowilson/aegisforge-claude/internal/app"
	"github.com/lijowilson/aegisforge-claude/internal/config"
)

var version = "0.1.0"

func main() {
	if len(os.Args) < 2 {
		runServe(nil)
		return
	}
	switch os.Args[1] {
	case "serve":
		runServe(os.Args[2:])
	case "submit":
		os.Exit(runSubmit(os.Args[2:]))
	case "status":
		os.Exit(runStatus(os.Args[2:]))
	case "audit":
		os.Exit(runAudit(os.Args[2:]))
	case "version":
		fmt.Println("aegisforge", version)
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\nusage: aegisforge [serve|submit|status|audit|version]\n", os.Args[1])
		os.Exit(2)
	}
}

func newLogger(dev bool) *slog.Logger {
	level := slog.LevelInfo
	if os.Getenv("AEGIS_LOG_LEVEL") == "debug" {
		level = slog.LevelDebug
	}
	if dev {
		return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
	}
	return slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
}

func runServe(args []string) {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	_ = fs.Parse(args)
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintln(os.Stderr, "configuration error:", err)
		os.Exit(1)
	}
	log := newLogger(cfg.IsDev())
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	a, err := app.Build(ctx, cfg, log)
	if err != nil {
		fmt.Fprintln(os.Stderr, "startup error:", err)
		os.Exit(1)
	}
	log.Info("aegisforge control plane starting",
		"version", version, "env", cfg.Env, "github_mode", cfg.GitHubMode, "model_provider", cfg.ModelProvider,
		"allowed_repos", len(cfg.AllowedRepos)+len(cfg.FakeRepos))
	if err := a.Run(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "runtime error:", err)
		os.Exit(1)
	}
}

func adminRequest(method, path string, body any) (*http.Response, []byte, error) {
	base := strings.TrimRight(envOr("AEGIS_CONTROL_PLANE_URL", "http://127.0.0.1:8080"), "/")
	token := envOr("AEGIS_ADMIN_TOKEN", "dev-admin-token")
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, nil, err
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, base+path, reader)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp, raw, nil
}

func envOr(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func runSubmit(args []string) int {
	fs := flag.NewFlagSet("submit", flag.ExitOnError)
	repo := fs.String("repo", "", "repository full name (owner/name)")
	issue := fs.Int("issue", 0, "issue number")
	title := fs.String("title", "", "issue title (fake mode / manual override)")
	body := fs.String("body", "", "issue body (fake mode / manual override)")
	actor := fs.String("actor", "dev", "requester identity")
	baseRef := fs.String("base-ref", "", "optional base branch override")
	_ = fs.Parse(args)
	if *repo == "" || *issue <= 0 {
		fmt.Fprintln(os.Stderr, "usage: aegisforge submit -repo owner/name -issue N [-title ... -body ...]")
		return 2
	}
	resp, raw, err := adminRequest(http.MethodPost, "/api/v1/tasks", map[string]any{
		"repo": *repo, "issue_number": *issue, "title": *title, "body": *body, "requested_by": *actor, "base_ref": *baseRef,
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "request failed:", err)
		return 1
	}
	fmt.Println(strings.TrimSpace(string(raw)))
	if resp.StatusCode >= 300 {
		return 1
	}
	return 0
}

func runStatus(args []string) int {
	fs := flag.NewFlagSet("status", flag.ExitOnError)
	runID := fs.String("run", "", "run id")
	_ = fs.Parse(args)
	if *runID == "" {
		fmt.Fprintln(os.Stderr, "usage: aegisforge status -run <run-id>")
		return 2
	}
	resp, raw, err := adminRequest(http.MethodGet, "/api/v1/runs/"+*runID, nil)
	if err != nil {
		fmt.Fprintln(os.Stderr, "request failed:", err)
		return 1
	}
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintln(os.Stderr, strings.TrimSpace(string(raw)))
		return 1
	}
	var out struct {
		Run struct {
			Status       string  `json:"status"`
			Step         string  `json:"step"`
			ErrorCode    *string `json:"error_code"`
			ErrorMessage *string `json:"error_message"`
			SpentUSD     float64 `json:"spent_usd"`
			BudgetUSD    float64 `json:"budget_usd"`
			ModelCalls   int     `json:"model_calls"`
			QAIterations int     `json:"qa_iterations"`
			BranchName   *string `json:"branch_name"`
			CreatedAt    string  `json:"created_at"`
			FinishedAt   *string `json:"finished_at"`
		} `json:"run"`
		Task *struct {
			Repo         string  `json:"repo"`
			IssueNumber  int     `json:"issue_number"`
			IssueTitle   string  `json:"issue_title"`
			PRURL        *string `json:"pr_url"`
			PRNumber     *int    `json:"pr_number"`
			HeadSHA      *string `json:"head_sha"`
			StatusReason string  `json:"status_reason"`
		} `json:"task"`
		Artifacts []struct {
			Kind      string `json:"kind"`
			Iteration int    `json:"iteration"`
		} `json:"artifacts"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		fmt.Fprintln(os.Stderr, "decode response:", err)
		return 1
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintf(tw, "run\t%s\n", *runID)
	if out.Task != nil {
		fmt.Fprintf(tw, "task\t%s #%d %s\n", out.Task.Repo, out.Task.IssueNumber, out.Task.IssueTitle)
	}
	fmt.Fprintf(tw, "status\t%s (step: %s)\n", out.Run.Status, out.Run.Step)
	fmt.Fprintf(tw, "spend\t$%.4f of $%.2f, %d model calls, %d QA iterations\n", out.Run.SpentUSD, out.Run.BudgetUSD, out.Run.ModelCalls, out.Run.QAIterations)
	if out.Run.ErrorCode != nil {
		msg := ""
		if out.Run.ErrorMessage != nil {
			msg = *out.Run.ErrorMessage
		}
		fmt.Fprintf(tw, "error\t%s: %s\n", *out.Run.ErrorCode, msg)
	}
	if out.Task != nil && out.Task.PRURL != nil {
		fmt.Fprintf(tw, "pull request\t#%d %s (head %s)\n", *out.Task.PRNumber, *out.Task.PRURL, *out.Task.HeadSHA)
	}
	var kinds []string
	for _, a := range out.Artifacts {
		kinds = append(kinds, fmt.Sprintf("%s[%d]", a.Kind, a.Iteration))
	}
	fmt.Fprintf(tw, "artifacts\t%s\n", strings.Join(kinds, ", "))
	_ = tw.Flush()
	return 0
}

func runAudit(args []string) int {
	fs := flag.NewFlagSet("audit", flag.ExitOnError)
	runID := fs.String("run", "", "run id")
	_ = fs.Parse(args)
	if *runID == "" {
		fmt.Fprintln(os.Stderr, "usage: aegisforge audit -run <run-id>")
		return 2
	}
	resp, raw, err := adminRequest(http.MethodGet, "/api/v1/runs/"+*runID+"/audit", nil)
	if err != nil {
		fmt.Fprintln(os.Stderr, "request failed:", err)
		return 1
	}
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintln(os.Stderr, strings.TrimSpace(string(raw)))
		return 1
	}
	var out struct {
		Events []struct {
			ID        int64           `json:"id"`
			CreatedAt string          `json:"created_at"`
			Actor     string          `json:"actor"`
			Action    string          `json:"action"`
			Payload   json.RawMessage `json:"payload"`
		} `json:"events"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		fmt.Fprintln(os.Stderr, "decode response:", err)
		return 1
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	for _, ev := range out.Events {
		fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\n", ev.ID, ev.CreatedAt, ev.Actor, ev.Action, strings.TrimSpace(string(ev.Payload)))
	}
	_ = tw.Flush()
	return 0
}
