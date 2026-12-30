package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/onigirazu-cfg/onigirazu/internal/diffview"
	"github.com/onigirazu-cfg/onigirazu/internal/hostpattern"
	"github.com/onigirazu-cfg/onigirazu/internal/logger"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

// ExitError ends the program with Code (after printing Message, if any)
// instead of the generic exit code 1
type ExitError struct {
	Code    int
	Message string
}

func (e *ExitError) Error() string { return fmt.Sprintf("exit %d: %s", e.Code, e.Message) }

// drift is the playbook in check mode: a task that would change a host is
// drift, a task that fails is an error. Exit code 0: in sync, 2: drift,
// 1: errors.

// DriftItem is one task that would change one host
type DriftItem struct {
	DurationMS int64  `json:"duration_ms,omitempty"`
	Key        string `json:"key,omitempty"`
	Play       string `json:"play,omitempty"`
	Task       string `json:"task"`
	Module     string `json:"module,omitempty"`
	Detail     string `json:"detail,omitempty"`
	// Diff is what the task would change, as a unified diff (file modules)
	Diff string `json:"diff,omitempty"`
	// Since is when the task was first seen drifting in the checks in a row
	// that led to this one (drift history)
	Since *time.Time `json:"since,omitempty"`
}

// TaskRun is a task's status and duration without its output or diff.
type TaskRun struct {
	Key        string `json:"key"`
	Play       string `json:"play"`
	Task       string `json:"task"`
	Module     string `json:"module"`
	Status     string `json:"status"`
	DurationMS int64  `json:"duration_ms"`
}

// DriftReport is the outcome of a drift check
type DriftReport struct {
	Tasks          map[string][]TaskRun   `json:"tasks,omitempty"`
	TasksTruncated bool                   `json:"tasks_truncated,omitempty"`
	Playbook       string                 `json:"playbook"`
	CheckedAt      time.Time              `json:"checked_at"`
	Hosts          int                    `json:"hosts"`
	InSync         []string               `json:"in_sync"`
	Drift          map[string][]DriftItem `json:"drift"`
	Errors         map[string][]DriftItem `json:"errors,omitempty"`
	Fixed          bool                   `json:"fixed,omitempty"`
	Plan           bool                   `json:"plan,omitempty"`
	DriftTasks     int                    `json:"drift_tasks"`
	// Kept lists resources whose cleanup was deferred.
	Kept    []string              `json:"kept,omitempty"`
	Orphans []types.ManagedOrphan `json:"orphans,omitempty"`
}

type driftCheckOptions struct {
	plan                     bool // plan: the same report, changes are not an error
	fix                      bool
	format                   string
	output                   string
	inventory                []string // -i for this run, else apply falls back to the root's
	state                    string   // --state for this run, else apply falls back to the root's
	extraVars                []string
	limit                    string
	exclude                  string
	tags                     string
	skipTags                 string
	become                   bool
	becomeUser               string
	user                     string
	privateKey               string
	notify                   []string // webhooks told about drift and errors
	noDestroy                bool     // keep managed resources that left the playbook
	noApplyTimeout           bool     // the caller's context bounds the run, not apply's --timeout default
	notifyOK                 bool     // tell them about a clean check too
	metricsFile, metricsPush string   // Prometheus text: a textfile collector file, a push URL
	metricsLabels            []string // extra labels, name=value
	githubComment            bool     // post the markdown report on the pull request of this workflow run
}

// applyArgs are the apply arguments of a drift check (or of --fix)
func (o driftCheckOptions) applyArgs(playbook string, check bool) []string {
	args := []string{playbook}
	if check {
		args = append(args, "--check", "--diff")
	}
	if o.noDestroy && !check {
		args = append(args, "--no-destroy")
	}
	for _, inv := range o.inventory {
		args = append(args, "-i", inv)
	}
	if o.state != "" {
		args = append(args, "--state", o.state)
	}
	for _, e := range o.extraVars {
		args = append(args, "-e", e)
	}
	for flag, value := range map[string]string{"--limit": o.limit, "--exclude": o.exclude, "--tags": o.tags, "--skip-tags": o.skipTags,
		"--become-user": o.becomeUser, "--user": o.user, "--private-key": o.privateKey} {
		if value != "" {
			args = append(args, flag, value)
		}
	}
	if o.become {
		args = append(args, "--become")
	}
	if o.noApplyTimeout {
		args = append(args, "--timeout=0")
	}
	return args
}

// runPlaybook runs apply with args and returns its result
func runPlaybook(args []string) (*types.PlaybookResult, error) {
	return runPlaybookContext(context.Background(), args)
}

func runPlaybookContext(ctx context.Context, args []string) (*types.PlaybookResult, error) {
	var result *types.PlaybookResult
	apply := newApplyCommand(func(r *types.PlaybookResult) { result = r })
	apply.SetContext(ctx)
	apply.SetArgs(args)
	apply.SilenceUsage, apply.SilenceErrors = true, true
	err := apply.Execute()
	if ctx.Err() != nil {
		return result, ctx.Err()
	}
	// a pattern that names no hosts was not checked, the plays before it do not make up for it
	if err != nil && (result == nil || errors.Is(err, hostpattern.ErrInvalid)) {
		return nil, err
	}
	return result, nil
}

func buildDriftReport(playbook string, result *types.PlaybookResult) *DriftReport {
	report := &DriftReport{
		Playbook: playbook, CheckedAt: time.Now(),
		Tasks: map[string][]TaskRun{},
		Drift: map[string][]DriftItem{}, Errors: map[string][]DriftItem{}, InSync: []string{},
	}
	hosts := map[string]bool{}
	for _, play := range result.Plays {
		playName := logger.Scrub(play.Name)
		for _, host := range play.Hosts {
			hosts[host.Host] = true
			for _, t := range host.Tasks {
				key, task := reportTaskKey(t.TaskKey), logger.Scrub(t.TaskName)
				status := "ok"
				switch {
				case t.Ignored:
					status = "ignored"
				case t.Failed:
					status = "failed"
				case t.Skipped:
					status = "skipped"
				case t.Changed:
					status = "changed"
				}
				if len(report.Tasks[host.Host]) < 2000 {
					report.Tasks[host.Host] = append(report.Tasks[host.Host], TaskRun{Key: key, Play: playName, Task: task, Module: t.Module, Status: status, DurationMS: t.Duration.Milliseconds()})
				} else {
					report.TasksTruncated = true
				}
				item := DriftItem{DurationMS: t.Duration.Milliseconds(), Key: key, Play: playName, Task: task, Module: t.Module, Detail: logger.Scrub(taskDetail(t)), Diff: diffview.TaskDiff(t)}
				switch {
				case t.Failed && !t.Ignored:
					report.Errors[host.Host] = append(report.Errors[host.Host], item)
				case t.Changed && !t.Skipped:
					report.Drift[host.Host] = append(report.Drift[host.Host], item)
					report.DriftTasks++
				}
			}
		}
	}
	report.Hosts = len(hosts)
	report.Kept = result.Kept
	report.Orphans = slices.Clone(result.Orphans)
	orphaned := map[string]bool{}
	for i := range report.Orphans {
		o := &report.Orphans[i]
		o.ID, o.Task = logger.Scrub(o.ID), logger.Scrub(o.Task)
		orphaned[o.Host] = true
	}
	for h := range hosts {
		if len(report.Drift[h]) == 0 && len(report.Errors[h]) == 0 && !orphaned[h] {
			report.InSync = append(report.InSync, h)
		}
	}
	sort.Strings(report.InSync)
	return report
}

// reportTaskKey is a task key as reports carry it: also masked, not hashed,
// since a hash of a key with a weak secret can be guessed.
func reportTaskKey(key string) string { return logger.Scrub(key) }

// taskDetail is the short explanation a module gave for a result
func taskDetail(t types.TaskResult) string {
	if t.Failed {
		return t.Error
	}
	for _, key := range []string{"msg", "message"} {
		if s, ok := t.Output[key].(string); ok && s != "" {
			return s
		}
	}
	return ""
}

func writeDriftText(w io.Writer, r *DriftReport) {
	names := make([]string, 0, len(r.Drift))
	for h := range r.Drift {
		names = append(names, h)
	}
	sort.Strings(names)
	switch {
	case len(r.Drift) == 0 && len(r.Errors) == 0 && len(r.Orphans) > 0:
	case len(r.Drift) == 0 && len(r.Errors) == 0 && r.Plan:
		fmt.Fprintf(w, "No changes: %d host(s) already match %s\n", r.Hosts, r.Playbook)
	case len(r.Drift) == 0 && len(r.Errors) == 0:
		fmt.Fprintf(w, "In sync: %d host(s) match %s\n", r.Hosts, r.Playbook)
	case len(r.Drift) > 0 && r.Plan:
		fmt.Fprintf(w, "Plan: %d task(s) would change %d of %d host(s)\n", r.DriftTasks, len(r.Drift), r.Hosts)
	case len(r.Drift) > 0:
		fmt.Fprintf(w, "Drift: %d task(s) on %d of %d host(s) differ from %s\n", r.DriftTasks, len(r.Drift), r.Hosts, r.Playbook)
	}
	for _, h := range names {
		fmt.Fprintf(w, "\n%s\n", h)
		for _, it := range r.Drift[h] {
			line := fmt.Sprintf("  ~ %s", it.Task)
			if it.Module != "" {
				line += " (" + it.Module + ")"
			}
			if it.Detail != "" && it.Diff == "" { // the diff says more than the module message
				line += ": " + it.Detail
			}
			if it.Since != nil {
				line += "  [" + sinceText(*it.Since, r.CheckedAt) + "]"
			}
			fmt.Fprintln(w, line)
			for _, l := range strings.Split(strings.TrimRight(it.Diff, "\n"), "\n") {
				if l != "" {
					fmt.Fprintln(w, "      "+l)
				}
			}
		}
	}
	for _, line := range r.Kept {
		fmt.Fprintln(w, line)
	}
	printOrphans(w, r.Orphans)
	if len(r.Errors) > 0 {
		fmt.Fprintf(w, "\nCould not check:\n")
		for h, items := range r.Errors {
			for _, it := range items {
				fmt.Fprintf(w, "  ! %s: %s: %s\n", h, it.Task, it.Detail)
			}
		}
	}
	if len(r.InSync) > 0 && len(r.Drift) > 0 {
		fmt.Fprintf(w, "\nIn sync: %s\n", strings.Join(r.InSync, ", "))
	}
	if r.Fixed {
		fmt.Fprintln(w, "\nFixed: the playbook was applied")
	}
}

func runDriftCheck(cmd *cobra.Command, playbook string, o driftCheckOptions) error {
	result, err := runPlaybook(o.applyArgs(playbook, true))
	if err != nil {
		return err
	}
	report := buildDriftReport(playbook, result)
	report.Plan = o.plan
	if !o.plan {
		recordDriftHistory(playbook, report)
	}

	if o.fix && len(report.Drift) > 0 && len(report.Errors) == 0 {
		if _, err := runPlaybook(o.applyArgs(playbook, false)); err != nil {
			return fmt.Errorf("fix failed: %w", err)
		}
		report.Fixed = true
	}

	if o.metricsFile != "" || o.metricsPush != "" {
		labels, err := parseLabels(o.metricsLabels)
		if err != nil {
			return err
		}
		emitMetrics(driftMetrics(report, labels), o.metricsFile, o.metricsPush)
	}
	if len(report.Drift) > 0 || len(report.Errors) > 0 || o.notifyOK {
		for _, url := range o.notify {
			if err := notifyWebhook(url, report); err != nil {
				fmt.Fprintf(os.Stderr, "notify %s: %v\n", redactURL(url), err)
			}
		}
	}

	out := io.Writer(os.Stdout)
	if o.output != "" {
		f, err := os.Create(o.output)
		if err != nil {
			return err
		}
		defer f.Close()
		out = f
	}
	switch o.format {
	case "json":
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		if err := enc.Encode(report); err != nil {
			return err
		}
	case "text", "":
		writeDriftText(out, report)
	case "html":
		if err := writeDriftHTML(out, report); err != nil {
			return err
		}
	case "markdown", "md":
		writeDriftMarkdown(out, report)
	default:
		return fmt.Errorf("unknown format %q (text, json, html, markdown)", o.format)
	}
	if o.githubComment {
		var md strings.Builder
		writeDriftMarkdown(&md, report)
		if err := githubComment(md.String(), fmt.Sprintf("<!-- onigirazu-plan: %s -->", playbook)); err != nil {
			return fmt.Errorf("github comment: %w", err)
		}
	}

	switch {
	case len(report.Errors) > 0:
		return &ExitError{Code: 1}
	case (len(report.Drift) > 0 || len(report.Orphans) > 0) && !report.Fixed && !o.plan:
		return &ExitError{Code: 2}
	}
	return nil
}

// notifyWebhook posts the report summary as {"text": ...}, which Slack,
// Mattermost and most chat webhooks accept; the full report is under
// "report"
func notifyWebhook(url string, r *DriftReport) error {
	var text strings.Builder
	writeDriftText(&text, r)
	msg := text.String()
	if len(msg) > 3500 {
		msg = msg[:3500] + "\n…"
	}
	host, _ := os.Hostname()
	body, err := json.Marshal(map[string]interface{}{
		"text":   fmt.Sprintf("onigirazu on %s:\n```\n%s```", host, msg),
		"report": r,
	})
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Post(url, "application/json", bytes.NewReader(body)) // #nosec G107 -- the user names the webhook
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return nil
}

// redactURL keeps a webhook's secret path out of messages
func redactURL(url string) string {
	if i := strings.Index(url, "://"); i >= 0 {
		if j := strings.Index(url[i+3:], "/"); j >= 0 {
			return url[:i+3+j] + "/…"
		}
	}
	return url
}

// recordDriftHistory marks how long each task has drifted and keeps the
// check; history problems are reported, never fatal
func recordDriftHistory(playbook string, report *DriftReport) {
	dir, err := driftHistoryDir()
	if err != nil {
		return
	}
	abs, err := filepath.Abs(playbook)
	if err != nil {
		abs = playbook
	}
	history, err := loadDriftHistory(dir, abs)
	if err == nil {
		annotateSince(report, history)
	}
	if err := saveDriftHistory(dir, abs, report); err != nil {
		fmt.Fprintf(os.Stderr, "drift history: %v\n", err)
	}
}
