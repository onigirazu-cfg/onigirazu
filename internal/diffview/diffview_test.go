package diffview

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/onigirazu-cfg/onigirazu/internal/logger"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

func TestTaskDiff(t *testing.T) {
	task := types.TaskResult{Output: map[string]interface{}{"diff": []interface{}{
		map[string]interface{}{"before_header": "/etc/app", "before": "a\nb\n", "after": "a\nc\n"},
	}}}
	assert.Contains(t, TaskDiff(task), "-b\n+c\n")
	assert.Equal(t, "", TaskDiff(types.TaskResult{}))
	assert.Equal(t, []string{"a\n", "b" + "\n\\ No newline at end of file\n"}, diffLines("a\nb"))
}

// A value of several lines is masked before the diff marks every line
func TestTaskDiffMasksMultilineSecret(t *testing.T) {
	const secret = "diffview-first-line\ndiffview-second-line"
	logger.Redact(secret)
	got := TaskDiff(types.TaskResult{Output: map[string]interface{}{"diff": []interface{}{
		map[string]interface{}{"before": "old\n", "after": "key:\n" + secret + "\n", "before_header": "/etc/key"},
	}}})
	assert.NotContains(t, got, "diffview-first-line")
	assert.NotContains(t, got, "diffview-second-line")
	assert.Contains(t, got, "-old\n+key:\n+***\n")
}

// One secret replaced with another looks the same once masked
func TestTaskDiffReportsChangeOfMaskedValues(t *testing.T) {
	logger.Redact("diffview-old-value")
	logger.Redact("diffview-new-value")
	diff := func(before, after string) string {
		return TaskDiff(types.TaskResult{Output: map[string]interface{}{"diff": []interface{}{
			map[string]interface{}{"before": before, "after": after, "before_header": "/etc/app"},
		}}})
	}
	assert.Equal(t, "--- before: /etc/app\n+++ after: /etc/app\n(only masked values differ)\n",
		diff("key=diffview-old-value\n", "key=diffview-new-value\n"))
	assert.Empty(t, diff("key=diffview-old-value\n", "key=diffview-old-value\n"))
}
