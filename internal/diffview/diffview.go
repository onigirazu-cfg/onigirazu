package diffview

import (
	"strings"

	"github.com/pmezard/go-difflib/difflib"

	"github.com/onigirazu-cfg/onigirazu/internal/logger"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

// TaskDiff renders the before/after a module reported (--diff) as unified
// diffs. Secrets are masked first: the diff marks every line, and a value
// of several lines would no longer match
func TaskDiff(t types.TaskResult) string {
	list, _ := t.Output["diff"].([]interface{})
	var b strings.Builder
	for _, item := range list {
		d, ok := item.(map[string]interface{})
		if !ok {
			continue
		}
		before, _ := d["before"].(string)
		after, _ := d["after"].(string)
		header, _ := d["before_header"].(string)
		header = logger.Scrub(header)
		text, err := difflib.GetUnifiedDiffString(difflib.UnifiedDiff{
			A: diffLines(logger.Scrub(before)), B: diffLines(logger.Scrub(after)),
			FromFile: "before: " + header, ToFile: "after: " + header, Context: 3,
		})
		if err != nil {
			continue
		}
		if text == "" && before != after {
			text = "--- before: " + header + "\n+++ after: " + header + "\n(only masked values differ)\n"
		}
		b.WriteString(text)
		if text != "" && !strings.HasSuffix(text, "\n") {
			b.WriteString("\n")
		}
	}
	return b.String()
}

// diffLines splits text into lines that keep their newline; no empty line
// after the last newline
func diffLines(text string) []string {
	if text == "" {
		return nil
	}
	lines := strings.SplitAfter(text, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	} else {
		lines[len(lines)-1] += "\n\\ No newline at end of file\n"
	}
	return lines
}
