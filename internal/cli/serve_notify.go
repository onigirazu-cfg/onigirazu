package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/onigirazu-cfg/onigirazu/internal/logger"
)

const (
	eventCancelled = statusCancelled
	eventScheduled = "scheduled"
	eventPending   = "pending"
	eventStart     = "start"
	eventSuccess   = "success"
	eventDrift     = "drift"
	eventFailure   = "failure"
	eventRejected  = "rejected"
	eventExpired   = "expired"
)

// NotifyTarget is a webhook and the run events it receives.
type NotifyTarget struct {
	URL    string   `yaml:"url"`
	Format string   `yaml:"format"`
	On     []string `yaml:"on"`
}

// UnmarshalYAML accepts a URL or a target mapping.
func (t *NotifyTarget) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind == yaml.ScalarNode && node.Tag == "!!str" {
		*t = NotifyTarget{URL: node.Value}
		return nil
	}
	if node.Kind != yaml.MappingNode {
		return fmt.Errorf("notify target must be a URL or mapping")
	}
	type target NotifyTarget
	return node.Decode((*target)(t))
}

// validateNotifyTargets drops empty environment-backed targets, but keeps strict
// expansion for nonempty URLs so an unset variable still catches a typo.
func validateNotifyTargets(targets []NotifyTarget, label string) ([]NotifyTarget, []string, error) {
	var cleaned []NotifyTarget
	var warnings []string
	for i, t := range targets {
		var names, states, missing []string
		t.URL = os.Expand(t.URL, func(name string) string {
			v, ok := os.LookupEnv(name)
			if !slices.Contains(names, name) {
				names = append(names, name)
				if !ok {
					missing = append(missing, name)
					states = append(states, name+" is not set")
				} else if strings.TrimSpace(v) == "" {
					states = append(states, name+" is empty")
				}
			}
			return v
		})
		disabled := strings.TrimSpace(t.URL) == "" && len(names) > 0
		if !disabled {
			if len(missing) > 0 {
				return nil, nil, fmt.Errorf("target %d: environment variable %s is not set", i+1, strings.Join(missing, ", "))
			}
			if strings.TrimSpace(t.URL) == "" {
				return nil, nil, fmt.Errorf("target %d: URL is empty", i+1)
			}
		}
		if t.Format == "" {
			t.Format = "mattermost"
		}
		if t.Format != "mattermost" && t.Format != "json" {
			return nil, nil, fmt.Errorf("target %d: format %q (mattermost or json)", i+1, t.Format)
		}
		for _, event := range t.On {
			switch event {
			case eventScheduled, eventPending, eventStart, eventSuccess, eventDrift, eventFailure, eventRejected, eventExpired, eventCancelled:
			default:
				return nil, nil, fmt.Errorf("target %d: unknown event %q", i+1, event)
			}
		}
		if disabled {
			warnings = append(warnings, fmt.Sprintf("serve: notify target %d %s disabled: %s", i+1, label, strings.Join(states, ", ")))
			continue
		}
		cleaned = append(cleaned, t)
	}
	return cleaned, warnings, nil
}

// notify receives a result copy taken under mu; delivery never holds the lock.
func (s *server) notify(event string, j *ServeJob, r *JobResult) {
	if j == nil {
		return
	}
	targets := append(append([]NotifyTarget(nil), s.cfg.Notify...), j.Notify...)
	client := s.notifyClient
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	for _, target := range targets {
		on := target.On
		if on == nil {
			on = []string{eventPending, eventDrift, eventFailure}
			if j.NotifyOK {
				on = append(on, eventSuccess, eventCancelled)
			}
		}
		if !slices.Contains(on, event) {
			continue
		}
		s.notifyWait.Add(1)
		go func() {
			defer s.notifyWait.Done()
			body, err := s.notifyBody(event, j, r, target.Format)
			if err == nil {
				err = postServeNotification(client, target.URL, body)
			}
			if err != nil {
				// net/http errors include the secret URL; log only their cause.
				var requestError *url.Error
				if errors.As(err, &requestError) {
					err = requestError.Err
				}
				fmt.Fprintf(os.Stderr, "serve: notify %s %s %s: %s\n", j.Name, event, redactURL(target.URL), logger.Scrub(err.Error()))
			}
		}()
	}
}

func postServeNotification(client *http.Client, target string, body []byte) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return nil
}

func (s *server) notifyBody(event string, j *ServeJob, r *JobResult, format string) ([]byte, error) {
	link := ""
	if s.cfg.URL != "" {
		link = strings.TrimRight(s.cfg.URL, "/") + "/#run/" + r.ID
	}
	target := j.Playbook
	if j.Kind == "comply" {
		target = j.Profile
	}
	plain, emoji, color := notifyHeadline(event, j.Name, r)
	if format == "json" {
		run := *r
		run.Report = nil
		return json.Marshal(map[string]interface{}{
			"event": event,
			"job":   map[string]string{"name": j.Name, "kind": j.Kind, "target": target, "limit": j.Limit},
			"run":   &run,
			"url":   link,
			"text":  plain,
		})
	}
	details := fmt.Sprintf("kind: %s · target: %s", j.Kind, target)
	hosts := notifyHosts(event, j, r)
	if hosts != "" {
		details += " · hosts: " + hosts
	}
	if r.Params != nil && len(r.Params.ExtraVars) > 0 {
		details += "\nvars: " + strings.Join(r.Params.values(), ", ")
	}
	details += "\ntrigger: " + r.Trigger
	if r.NotBefore != nil {
		details += "\nnot_before: " + r.NotBefore.Format(time.RFC3339)
	}
	if event == eventPending && r.Approval != nil {
		details += "\nexpires: " + r.Approval.Expires.Format(time.RFC3339)
	} else if event != eventStart {
		details += fmt.Sprintf("\nduration: %.1fs", r.Duration)
	}
	if link != "" {
		details += "\nrun: " + link
	}
	attachment := map[string]string{"color": color, "title": j.Name + " — " + event, "text": details}
	if link != "" {
		attachment["title_link"] = link
	}
	headline := emoji + " " + "**" + j.Name + "**" + strings.TrimPrefix(plain, j.Name)
	return json.Marshal(map[string]interface{}{"username": "onigirazu", "text": headline, "attachments": []map[string]string{attachment}})
}

func notifyHeadline(event, name string, r *JobResult) (text, emoji, color string) {
	if r.Mode == "check" {
		name += " (check)"
	}
	switch event {
	case eventScheduled:
		return name + " scheduled — " + r.Summary, ":hourglass:", "#3b5bdb"
	case eventPending:
		wait := ""
		if r.Approval != nil {
			d := r.Approval.Expires.Sub(r.Requested).Round(time.Minute).String()
			if strings.HasSuffix(d, "m0s") {
				d = strings.TrimSuffix(d, "0s")
			}
			if strings.HasSuffix(d, "h0m") {
				d = strings.TrimSuffix(d, "0m")
			}
			wait = ", expires in " + d
		}
		return fmt.Sprintf("%s waits for approval (requested by %s%s)", name, r.Trigger, wait), ":hourglass:", "#d98f1a"
	case eventStart:
		return fmt.Sprintf("%s started (%s)", name, r.Trigger), ":arrow_forward:", "#3b5bdb"
	case eventSuccess:
		return name + " ok — " + r.Summary, ":white_check_mark:", "#2a9d6f"
	case eventDrift:
		return name + " drift — " + r.Summary, ":warning:", "#d98f1a"
	case eventFailure:
		if r.Status == statusTimedOut {
			return name + " timed out — " + r.Summary, ":x:", "#d14343"
		}
		return name + " failed — " + r.Summary, ":x:", "#d14343"
	case eventCancelled:
		text = name + " " + statusCancelled
		if r.Cancel != nil {
			text += " by " + r.Cancel.By
		}
		return text + " — " + r.Summary, ":no_entry:", "#6b7280"
	case eventRejected:
		text = name + " rejected"
		if r.Approval != nil {
			text += " by " + r.Approval.By
			if r.Approval.Comment != "" {
				text += ": " + r.Approval.Comment
			}
		}
		return text, ":no_entry_sign:", "#6b7280"
	default: // expired
		return name + " expired without approval", ":hourglass_flowing_sand:", "#6b7280"
	}
}

func notifyHosts(event string, j *ServeJob, r *JobResult) string {
	if event == eventScheduled || event == eventPending || event == eventStart {
		if r.Params != nil && len(r.Params.Hosts) > 0 {
			hosts := r.Params.Hosts
			if len(hosts) > 10 {
				return strings.Join(hosts[:10], ", ") + fmt.Sprintf(" … (+%d)", len(hosts)-10)
			}
			return strings.Join(hosts, ", ")
		}
		if j.Limit == "" {
			return "all hosts"
		}
		return j.Limit
	}
	counts := map[string]int{}
	for _, status := range r.Hosts {
		counts[status]++
	}
	order := []string{"ok", "changed", "drift", "failed", "unreachable"}
	var extra []string
	for status := range counts {
		if !slices.Contains(order, status) {
			extra = append(extra, status)
		}
	}
	sort.Strings(extra)
	var groups []string
	for _, status := range append(order, extra...) {
		if counts[status] > 0 {
			groups = append(groups, fmt.Sprintf("%d %s", counts[status], status))
		}
	}
	return strings.Join(groups, ", ")
}
