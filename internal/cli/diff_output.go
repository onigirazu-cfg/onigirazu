package cli

import (
	"fmt"
	"io"

	"github.com/onigirazu-cfg/onigirazu/internal/diffview"
	"github.com/onigirazu-cfg/onigirazu/internal/logger"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

// printDiffs writes the diffs of every changed task of a run, or only of the
// tasks with diff: true
func printDiffs(w io.Writer, result *types.PlaybookResult, all bool) {
	first := true
	for _, play := range result.Plays {
		for _, host := range play.Hosts {
			for _, t := range host.Tasks {
				if !all && !t.ShowDiff {
					continue
				}
				text := diffview.TaskDiff(t)
				if text == "" {
					continue
				}
				if first {
					fmt.Fprintln(w, "\nChanges:")
					first = false
				}
				fmt.Fprintf(w, "\n--- %s: %s\n%s", host.Host, logger.Scrub(t.TaskName), text)
			}
		}
	}
}
