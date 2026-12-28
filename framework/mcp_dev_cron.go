package framework

import (
	"context"
	"errors"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/cron"
	"github.com/DonaldMurillo/gofastr/internal/devstate"
)

const devToolBudget = 25 * time.Second

func (a *App) devCronTools() []mcpToolSpec {
	return []mcpToolSpec{{
		name:        "dev_cron",
		description: "List the app's cron jobs with their schedule and next run, or pass `run` to run one now and get its error, how long it took and what the app printed meanwhile.",
		schema:      toolSchema(nil, map[string]any{"run": prop("string", "Name of the job to run once, now.")}),
		handler:     a.toolDevCron,
		hints:       actingToolHints(true),
	}}
}

func (a *App) toolDevCron(ctx context.Context, params map[string]any) (any, error) {
	var run string
	if err := devstate.Arg(params, "run", &run); err != nil {
		return nil, err
	}
	if run != "" {
		return a.runDevCron(ctx, run)
	}
	jobs := []map[string]any{}
	for _, raw := range a.crons {
		s, ok := raw.(*cron.Scheduler)
		if !ok {
			continue
		}
		for _, j := range s.Jobs() {
			job := map[string]any{"name": j.Name, "spec": j.Spec}
			if !j.Next.IsZero() {
				job["next"] = j.Next.Format(time.RFC3339)
			}
			jobs = append(jobs, job)
		}
	}
	return map[string]any{"jobs": jobs}, nil
}

func (a *App) runDevCron(ctx context.Context, name string) (any, error) {
	ctx, cancel := context.WithTimeout(ctx, devToolBudget)
	defer cancel()
	for _, raw := range a.crons {
		s, ok := raw.(*cron.Scheduler)
		if !ok {
			continue
		}
		mark, start := devstate.MarkOutput(a.devInspect.dir), time.Now()
		err := s.RunJob(ctx, name)
		if errors.Is(err, cron.ErrUnknownJob) {
			continue
		}
		out := map[string]any{"job": name, "ok": err == nil, "ms": millis(time.Since(start))}
		if err != nil {
			out["error"] = err.Error()
		}
		return devstate.Answer(out, devstate.Section{Title: "printed", Text: printedSince(ctx, a.devInspect.dir, mark, err != nil)})
	}
	return nil, cron.ErrUnknownJob
}
