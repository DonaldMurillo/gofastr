package builtins

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/ids"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/tool"
)

// TaskItem is one entry in the plan.
type TaskItem struct {
	Content    string `json:"content"`
	Status     string `json:"status"`
	ActiveForm string `json:"activeForm,omitempty"`
}

var (
	taskMu    sync.RWMutex
	taskStore = map[ids.SessionID][]TaskItem{}
	taskUpd   = map[ids.SessionID]time.Time{}
	taskMarks = map[string]string{"pending": "○", "in_progress": "▸", "completed": "✓"}
)

// TaskListSnapshot returns a copy of a session's task list and when it was last written.
func TaskListSnapshot(sess ids.SessionID) ([]TaskItem, time.Time) {
	taskMu.RLock()
	defer taskMu.RUnlock()
	return slices.Clone(taskStore[sess]), taskUpd[sess]
}

// ResetTasks clears a session's task list.
func ResetTasks(sess ids.SessionID) {
	taskMu.Lock()
	delete(taskStore, sess)
	delete(taskUpd, sess)
	taskMu.Unlock()
}

// TaskList replaces the calling session's task list, the session read from the dispatch context.
type TaskList struct{}

func (TaskList) Name() string   { return "TaskList" }
func (TaskList) Mutating() bool { return false }
func (TaskList) Description() string {
	return "Write or rewrite the agent's task plan. Pass the FULL list every call: it replaces, not appends. Use to break a multi-step task into trackable items, mark the current one in_progress, and mark items completed as you finish them. Each item: content (imperative, what TODO), status (pending|in_progress|completed), activeForm (optional, present-progressive description of the in-flight work)."
}
func (TaskList) InputSchema() []byte {
	return []byte(`{"type":"object","properties":{"tasks":{"type":"array","items":{"type":"object","properties":{"content":{"type":"string","description":"Imperative description: 'Read x.go and find the bug'"},"status":{"type":"string","enum":["pending","in_progress","completed"]},"activeForm":{"type":"string","description":"Optional present-progressive label shown to the user, e.g. 'Reading x.go'"}},"required":["content","status"],"additionalProperties":false}}},"required":["tasks"],"additionalProperties":false}`)
}
func (TaskList) Run(ctx context.Context, call tool.ToolCall, _ tool.EventSink) (*tool.ToolResult, error) {
	sess, ok := tool.SessionFromContext(ctx)
	if !ok {
		return errorResult("TaskList: no session in dispatch context"), nil
	}
	args, err := decodeArgs[struct{ Tasks []TaskItem }]("TaskList", call.Input)
	if err != nil {
		return nil, err
	}
	lines, counts := make([]string, len(args.Tasks)), map[string]int{}
	for i, t := range args.Tasks {
		if t.Content == "" {
			return errf("TaskList: tasks[%d].content is required", i)
		}
		mark, ok := taskMarks[t.Status]
		if !ok {
			return errf("TaskList: tasks[%d].status = %q (must be pending|in_progress|completed)", i, t.Status)
		}
		counts[t.Status]++
		lines[i] = fmt.Sprintf("  %s %d. %s", mark, i+1, t.Content)
	}
	taskMu.Lock()
	taskStore[sess], taskUpd[sess] = slices.Clone(args.Tasks), time.Now()
	taskMu.Unlock()
	return textf("plan updated: %d task%s (%d pending, %d in progress, %d completed)\n%s",
		len(args.Tasks), plural(len(args.Tasks)), counts["pending"], counts["in_progress"], counts["completed"], strings.Join(lines, "\n"))
}
