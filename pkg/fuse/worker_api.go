package fuse

import (
	"context"
	"encoding/json"
	"net/http"
	"time"
)

// TransportPull is the transport of functions whose steps a worker takes from the engine. The worker
// needs no address that the engine can reach.
const TransportPull = "pull"

type (
	// TakeWorkerTasksRequest asks for steps to do. Durations are texts such as "20s".
	TakeWorkerTasksRequest struct {
		PackageID string `json:"packageId"`
		// FunctionIDs limits the steps to some functions of the package. Empty means all.
		FunctionIDs []string `json:"functionIds,omitempty"`
		// Max is how many steps to take at most: 1 when not set, 100 at most.
		Max int `json:"max,omitempty"`
		// Wait is how long to wait for a step when there is none.
		Wait string `json:"wait,omitempty"`
		// Lease is how long the worker has each step before it must send a heartbeat or the result.
		Lease string `json:"lease,omitempty"`
		// Worker names the program that asks.
		Worker string `json:"worker,omitempty"`
	}

	// WorkerTask is one try of a step, for a worker to do.
	WorkerTask struct {
		TaskID string `json:"taskId"`
		// LeaseToken proves that the worker has the step.
		LeaseToken     string    `json:"leaseToken"`
		LeaseExpiresAt time.Time `json:"leaseExpiresAt"`
		PackageID      string    `json:"packageId"`
		FunctionID     string    `json:"functionId"`
		WorkflowID     string    `json:"workflowId"`
		// ExecID is the same in every automatic try of the step.
		ExecID string `json:"execId"`
		// StepKey is the same each time the step runs again, also after a restart or a retry by hand, so
		// it is the key against doing the work twice.
		StepKey     string `json:"stepKey"`
		Environment string `json:"environment"`
		// Input has the values of secrets. Do not log it.
		Input map[string]any `json:"input"`
		// Retry counts how many times the step failed before.
		Retry int `json:"retry"`
		// Delivery counts how many workers got this try of the step, this one included.
		Delivery int `json:"delivery"`
		// AcceptsFiles is false for a step that cannot save files.
		AcceptsFiles bool `json:"acceptsFiles"`
	}

	// TakeWorkerTasksResponse has the steps that the worker got, or none.
	TakeWorkerTasksResponse struct {
		// Lease is how long the worker has the steps, such as "1m0s".
		Lease string       `json:"lease"`
		Tasks []WorkerTask `json:"tasks"`
	}

	// WorkerHeartbeatRequest keeps a step.
	WorkerHeartbeatRequest struct {
		LeaseToken string `json:"leaseToken"`
		Lease      string `json:"lease,omitempty"`
	}

	// WorkerHeartbeatResponse says how long the worker still has the step.
	WorkerHeartbeatResponse struct {
		LeaseExpiresAt time.Time `json:"leaseExpiresAt"`
	}

	// WorkerResultRequest is the result of a step.
	WorkerResultRequest struct {
		LeaseToken string `json:"leaseToken"`
		// Status is OutputSuccess, also when empty, or OutputError.
		Status string `json:"status,omitempty"`
		// Data is the output of the step. For an error, its "error" is the message.
		Data  map[string]any     `json:"data"`
		Files []WorkerResultFile `json:"files,omitempty"`
	}

	// WorkerResultFile is a file to save in the engine, under a key that the input of the step has.
	WorkerResultFile struct {
		File          string `json:"file"`
		ContentBase64 []byte `json:"contentBase64"`
	}

	// WorkerReleaseRequest gives a step back.
	WorkerReleaseRequest struct {
		LeaseToken string `json:"leaseToken"`
	}
)

// DecodeInput reads the input into a struct or map, by its JSON names.
func (t *WorkerTask) DecodeInput(into any) error {
	raw, err := json.Marshal(t.Input)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, into)
}

// TakeWorkerTasks asks for steps to do (POST /v1/worker/take). Most programs use NewWorker instead.
// The wait must be shorter than the timeout of the client.
func (c *Client) TakeWorkerTasks(ctx context.Context, req TakeWorkerTasksRequest) (*TakeWorkerTasksResponse, error) {
	var out TakeWorkerTasksResponse
	if err := c.do(ctx, http.MethodPost, "/v1/worker/take", nil, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// HeartbeatWorkerTask keeps a step (POST /v1/worker/tasks/{taskID}/heartbeat). IsLeaseLost tells when
// the worker has to stop.
func (c *Client) HeartbeatWorkerTask(ctx context.Context, taskID string, req WorkerHeartbeatRequest) (*WorkerHeartbeatResponse, error) {
	var out WorkerHeartbeatResponse
	if err := c.do(ctx, http.MethodPost, workerTaskPath(taskID, "heartbeat"), nil, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// SendWorkerResult sends the result of a step (POST /v1/worker/tasks/{taskID}/result). It is safe to
// repeat.
func (c *Client) SendWorkerResult(ctx context.Context, taskID string, req WorkerResultRequest) error {
	return c.do(ctx, http.MethodPost, workerTaskPath(taskID, "result"), nil, req, nil)
}

// ReleaseWorkerTask gives a step back for another worker (POST /v1/worker/tasks/{taskID}/release).
func (c *Client) ReleaseWorkerTask(ctx context.Context, taskID string, req WorkerReleaseRequest) error {
	return c.do(ctx, http.MethodPost, workerTaskPath(taskID, "release"), nil, req, nil)
}

func workerTaskPath(taskID, action string) string {
	return pathEscape("v1", "worker", "tasks", taskID, action)
}

// IsLeaseLost reports whether err says that a worker does not have a step any more.
func IsLeaseLost(err error) bool { return StatusCode(err) == http.StatusConflict }
