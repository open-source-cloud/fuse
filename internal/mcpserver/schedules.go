package mcpserver

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/open-source-cloud/fuse/internal/dtos"
)

type (
	pauseScheduleInput struct {
		SchemaID string `json:"schemaId" jsonschema:"the workflow schema id, from list_schedules"`
		Reason   string `json:"reason,omitempty" jsonschema:"why the schedule is paused"`
	}
	resumeScheduleInput struct {
		SchemaID  string `json:"schemaId" jsonschema:"the workflow schema id, from list_schedules"`
		RunMissed bool   `json:"runMissed,omitempty" jsonschema:"also run the times that passed while the schedule was paused"`
	}
	listScheduleRunsInput struct {
		SchemaID string `json:"schemaId" jsonschema:"the workflow schema id, from list_schedules"`
		Page     int    `json:"page,omitempty" jsonschema:"the page, from 1; lastPage in the answer tells how many there are"`
		Size     int    `json:"size,omitempty" jsonschema:"runs per page, 20 when left out"`
	}
	backfillScheduleInput struct {
		SchemaID    string `json:"schemaId" jsonschema:"the workflow schema id, from list_schedules"`
		From        string `json:"from" jsonschema:"the start of the period: a date in the timezone of the schedule, for example 2026-12-01, or an RFC 3339 time"`
		To          string `json:"to,omitempty" jsonschema:"the end of the period and part of it; the same as from when left out"`
		Rerun       bool   `json:"rerun,omitempty" jsonschema:"also run the times that already ran"`
		Concurrency int    `json:"concurrency,omitempty" jsonschema:"how many runs may be open at once, 1 when left out"`
	}
	cancelBackfillInput struct {
		SchemaID   string `json:"schemaId" jsonschema:"the workflow schema id"`
		BackfillID string `json:"backfillId" jsonschema:"the backfill id, from backfill_schedule or list_backfills"`
	}
)

// maxOpenBackfillRuns is the limit of the API, shown to an agent before it calls.
const maxOpenBackfillRuns = 50

func (in listScheduleRunsInput) query() string {
	q := url.Values{}
	for key, value := range map[string]int{"page": in.Page, "size": in.Size} {
		if value > 0 {
			q.Set(key, strconv.Itoa(value))
		}
	}
	return q.Encode()
}

// limitedSchema is the inferred input schema of T with the range of some numbers, from 1 to max.
// A max of 0 leaves the number without an upper limit.
func limitedSchema[T any](maxima map[string]float64) *jsonschema.Schema {
	schema, err := jsonschema.For[T](nil)
	if err != nil {
		panic(fmt.Sprintf("mcpserver: input schema of %T: %v", *new(T), err)) // fixed Go type: only a programming error gets here
	}
	for name, maximum := range maxima {
		schema.Properties[name].Minimum = ptr(1.0)
		if maximum > 0 {
			schema.Properties[name].Maximum = ptr(maximum)
		}
	}
	return schema
}

func schedulePath(schemaID, rest string) string {
	return "/v1/schemas/" + url.PathEscape(schemaID) + "/schedule" + rest
}

// registerSchedules adds the tools that follow and control cron triggers.
func (t *tools) registerSchedules(s *mcp.Server, readOnly *mcp.ToolAnnotations) {
	change := &mcp.ToolAnnotations{IdempotentHint: true, DestructiveHint: ptr(false), OpenWorldHint: ptr(false)}
	start := &mcp.ToolAnnotations{DestructiveHint: ptr(false), OpenWorldHint: ptr(true)}

	mcp.AddTool(s, &mcp.Tool{
		Name: "list_schedules",
		Description: "List the workflow schemas that run on a schedule, with the cron expression, whether the schedule " +
			"is paused and its next runs.",
		Annotations: readOnly,
	}, func(ctx context.Context, req *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
		return t.call(ctx, req, http.MethodGet, "/v1/schedules", nil)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name: "list_schedule_runs",
		Description: "List the runs of a schedule, latest first, with the time each one stands for, its workflow id and " +
			"state. Use it to find the days that failed or did not run.",
		InputSchema: limitedSchema[listScheduleRunsInput](map[string]float64{"page": 0, "size": maxListedWorkflows}),
		Annotations: readOnly,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in listScheduleRunsInput) (*mcp.CallToolResult, any, error) {
		return t.call(ctx, req, http.MethodGet, schedulePath(in.SchemaID, "/runs?"+in.query()), nil)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name: "pause_schedule",
		Description: "Pause a schedule, so it starts nothing until resume_schedule. Runs in progress go on: stop them " +
			"with cancel_workflow.",
		Annotations: change,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in pauseScheduleInput) (*mcp.CallToolResult, any, error) {
		return t.call(ctx, req, http.MethodPost, schedulePath(in.SchemaID, "/pause"), dtos.PauseScheduleRequest{Reason: in.Reason})
	})

	mcp.AddTool(s, &mcp.Tool{
		Name: "resume_schedule",
		Description: "Resume a paused schedule from now on. With runMissed it also runs the times that passed while it " +
			"was paused, oldest first.",
		Annotations: start,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in resumeScheduleInput) (*mcp.CallToolResult, any, error) {
		return t.call(ctx, req, http.MethodPost, schedulePath(in.SchemaID, "/resume"), dtos.ResumeScheduleRequest{RunMissed: in.RunMissed})
	})

	mcp.AddTool(s, &mcp.Tool{
		Name: "backfill_schedule",
		Description: "Run a past period of a schedule: one run for each of its times between from and to, which gets the " +
			"time it stands for. Times that already ran are left out, except the ones that failed or were cancelled. " +
			"The answer has the backfill id and slots, the number of runs. A long period can start many workflows, so " +
			"check the period with the person first.",
		InputSchema: limitedSchema[backfillScheduleInput](map[string]float64{"concurrency": maxOpenBackfillRuns}),
		Annotations: start,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in backfillScheduleInput) (*mcp.CallToolResult, any, error) {
		return t.call(ctx, req, http.MethodPost, schedulePath(in.SchemaID, "/backfills"),
			dtos.CreateBackfillRequest{From: in.From, To: in.To, Rerun: in.Rerun, Concurrency: in.Concurrency})
	})

	mcp.AddTool(s, &mcp.Tool{
		Name: "list_backfills",
		Description: "List the past periods of a schedule that run or ran, latest first, with their status and how many " +
			"runs they started. An origin of catch-up or resume means the engine created it for missed runs.",
		Annotations: readOnly,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in schemaRef) (*mcp.CallToolResult, any, error) {
		return t.call(ctx, req, http.MethodGet, schedulePath(in.SchemaID, "/backfills"), nil)
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "cancel_backfill",
		Description: "Stop a backfill, so it starts no more runs. It cannot go on later, and the runs that started go on.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: ptr(true), IdempotentHint: true, OpenWorldHint: ptr(false)},
	}, func(ctx context.Context, req *mcp.CallToolRequest, in cancelBackfillInput) (*mcp.CallToolResult, any, error) {
		return t.call(ctx, req, http.MethodPost, schedulePath(in.SchemaID, "/backfills/"+url.PathEscape(in.BackfillID)+"/cancel"), nil)
	})
}
