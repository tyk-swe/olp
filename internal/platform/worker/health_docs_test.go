package worker

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

var (
	workerTaskCountRe = regexp.MustCompile(`OLP tracks (\d+) checkpointed tasks`)
	workerTableRowRe  = regexp.MustCompile("^\\|\\s*`([a-z0-9_]+)`\\s*\\|\\s*(\\d+)s\\s*\\|")
)

func TestWorkerHealthTasksDocumented(t *testing.T) {
	t.Parallel()

	path := filepath.Join("..", "..", "..", "docs", "operate", "operations.md")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}

	problems := checkWorkerHealthDocs(string(raw), Tasks[:])
	if len(problems) > 0 {
		t.Errorf("docs/operate/operations.md is out of sync with worker.Tasks:\n  - %s", strings.Join(problems, "\n  - "))
	}
}

func TestCheckWorkerHealthDocs(t *testing.T) {
	t.Parallel()

	tasks := []Task{TaskRequestMetadataConsumer, TaskExportDelivery, TaskPricingSync}

	t.Run("passes when count, labels, and stale thresholds match", func(t *testing.T) {
		doc := `
### Replicated worker health

OLP tracks 3 checkpointed tasks in ` + "`olp.worker_task_health`" + `.

| Task label | Stale threshold | Schedule and authority |
| --- | --- | --- |
| ` + "`request_metadata_consumer`" + ` | 20s | Regional. |
| ` + "`export_delivery`" + ` | 30s | Five-second pass. |
| ` + "`pricing_sync`" + ` | 180s | 60-second pass. |

### Next section
`
		if problems := checkWorkerHealthDocs(doc, tasks); len(problems) > 0 {
			t.Fatalf("unexpected problems: %v", problems)
		}
	})

	t.Run("detects missing task, wrong count, and mismatched stale threshold", func(t *testing.T) {
		doc := `
### Replicated worker health

OLP tracks 2 checkpointed tasks in ` + "`olp.worker_task_health`" + `.

| Task label | Stale threshold | Schedule and authority |
| --- | --- | --- |
| ` + "`request_metadata_consumer`" + ` | 20s | Regional. |
| ` + "`export_delivery`" + ` | 60s | Five-second pass. |

### Next section
`
		problems := checkWorkerHealthDocs(doc, tasks)
		if len(problems) != 3 {
			t.Fatalf("got %d problems (%v), want 3", len(problems), problems)
		}
		joined := strings.Join(problems, "\n")
		for _, want := range []string{"checkpointed task count is 2, want 3", "export_delivery", "pricing_sync"} {
			if !strings.Contains(joined, want) {
				t.Errorf("problems %q missing expected substring %q", joined, want)
			}
		}
	})
}

func checkWorkerHealthDocs(markdown string, tasks []Task) []string {
	section, ok := extractMarkdownSection(markdown, "### Replicated worker health")
	if !ok {
		return []string{"missing section heading `### Replicated worker health`"}
	}

	var problems []string

	if match := workerTaskCountRe.FindStringSubmatch(section); len(match) != 2 {
		problems = append(problems, "missing `OLP tracks <N> checkpointed tasks` count statement")
	} else if count, err := strconv.Atoi(match[1]); err != nil || count != len(tasks) {
		problems = append(problems, fmt.Sprintf("documented checkpointed task count is %s, want %d", match[1], len(tasks)))
	}

	documented := make(map[string]int64)
	for line := range strings.SplitSeq(section, "\n") {
		match := workerTableRowRe.FindStringSubmatch(strings.TrimSpace(line))
		if len(match) != 3 {
			continue
		}
		label := match[1]
		seconds, err := strconv.ParseInt(match[2], 10, 64)
		if err != nil {
			problems = append(problems, fmt.Sprintf("invalid stale threshold %q for task %q", match[2], label))
			continue
		}
		if _, dup := documented[label]; dup {
			problems = append(problems, fmt.Sprintf("duplicate worker health table row for task %q", label))
			continue
		}
		documented[label] = seconds
	}

	expected := make(map[string]Task, len(tasks))
	for _, task := range tasks {
		name := string(task)
		expected[name] = task
		gotSeconds, ok := documented[name]
		if !ok {
			problems = append(problems, fmt.Sprintf("missing worker task %q (stale threshold %ds) from worker health table", name, task.StaleAfter()))
			continue
		}
		if wantSeconds := task.StaleAfter(); gotSeconds != wantSeconds {
			problems = append(problems, fmt.Sprintf("worker task %q stale threshold is %ds, want %ds", name, gotSeconds, wantSeconds))
		}
	}

	var extras []string
	for label := range documented {
		if _, ok := expected[label]; !ok {
			extras = append(extras, label)
		}
	}
	slices.Sort(extras)
	for _, label := range extras {
		problems = append(problems, fmt.Sprintf("worker health table lists unknown task %q not in worker.Tasks", label))
	}

	return problems
}

func extractMarkdownSection(markdown, heading string) (string, bool) {
	lines := strings.Split(markdown, "\n")
	start := -1
	for i, line := range lines {
		if strings.TrimSpace(line) == heading {
			start = i + 1
			break
		}
	}
	if start == -1 {
		return "", false
	}
	end := len(lines)
	for i := start; i < len(lines); i++ {
		trimmed := strings.TrimSpace(lines[i])
		if strings.HasPrefix(trimmed, "## ") || strings.HasPrefix(trimmed, "### ") {
			end = i
			break
		}
	}
	return strings.Join(lines[start:end], "\n"), true
}
