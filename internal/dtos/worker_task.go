package dtos

import "time"

type (
	// TakeWorkerTasksRequest is the body of POST /v1/worker/take.
	TakeWorkerTasksRequest struct {
		PackageID string `json:"packageId" example:"acme/erp"`
		// FunctionIDs limits the steps to some functions of the package. Empty means all.
		FunctionIDs []string `json:"functionIds,omitempty" example:"find-order"`
		// Max is how many steps to take at most: 1 when not set, 100 at most.
		Max int `json:"max,omitempty" example:"5"`
		// Wait is how long to wait for a step when there is none. SYNC_MAX_WAIT caps it.
		Wait string `json:"wait,omitempty" example:"20s"`
		// Lease is how long the worker has each step before it must send a heartbeat or the result:
		// from 1s to 1h, WORKER_TASKS_LEASE when not set.
		Lease string `json:"lease,omitempty" example:"1m"`
		// Worker names the program that asks, to find it later. Any text.
		Worker string `json:"worker,omitempty" example:"erp-server-1"`
	}

	// WorkerTaskDTO is one try of a step, for a worker to do.
	WorkerTaskDTO struct {
		TaskID string `json:"taskId" example:"42"`
		// LeaseToken proves that the worker has the step. Heartbeat, result and release need it.
		LeaseToken     string    `json:"leaseToken"`
		LeaseExpiresAt time.Time `json:"leaseExpiresAt"`
		PackageID      string    `json:"packageId" example:"acme/erp"`
		FunctionID     string    `json:"functionId" example:"find-order"`
		WorkflowID     string    `json:"workflowId"`
		// ExecID is the same in every automatic try of the step.
		ExecID string `json:"execId"`
		// StepKey is the same each time the step runs again, also after a restart or a retry by hand, so
		// it is the key against doing the work twice.
		StepKey     string         `json:"stepKey"`
		Environment string         `json:"environment" example:"production"`
		Input       map[string]any `json:"input"`
		// Retry counts how many times the step failed before.
		Retry int `json:"retry" example:"0"`
		// Delivery counts how many workers got this try of the step, this one included.
		Delivery int `json:"delivery" example:"1"`
		// AcceptsFiles is false for a step that cannot save files.
		AcceptsFiles bool `json:"acceptsFiles"`
	}

	// TakeWorkerTasksResponse has the steps that the worker got, or none.
	TakeWorkerTasksResponse struct {
		// Lease is how long the worker has the steps, such as "1m0s".
		Lease string          `json:"lease" example:"1m0s"`
		Tasks []WorkerTaskDTO `json:"tasks"`
	}

	// WorkerHeartbeatRequest is the body of POST /v1/worker/tasks/{taskID}/heartbeat.
	WorkerHeartbeatRequest struct {
		LeaseToken string `json:"leaseToken"`
		// Lease is how long the worker needs from now on, as in the request that took the step.
		Lease string `json:"lease,omitempty" example:"1m"`
	}

	// WorkerHeartbeatResponse says how long the worker still has the step.
	WorkerHeartbeatResponse struct {
		LeaseExpiresAt time.Time `json:"leaseExpiresAt"`
	}

	// WorkerResultRequest is the body of POST /v1/worker/tasks/{taskID}/result.
	WorkerResultRequest struct {
		LeaseToken string `json:"leaseToken"`
		// Status is "success", also when empty, or "error".
		Status string `json:"status,omitempty" example:"success" enums:"success,error"`
		// Data is the output of the step. For an error, its "error" is the message.
		Data map[string]any `json:"data"`
		// Files are saved in the engine under a key that the input of the step has.
		Files []WorkerResultFile `json:"files,omitempty"`
	}

	// WorkerResultFile is a file that a worker returns.
	WorkerResultFile struct {
		File          string `json:"file" example:"reports/orders.csv"`
		ContentBase64 []byte `json:"contentBase64" swaggertype:"string" format:"base64"`
	}

	// WorkerReleaseRequest is the body of POST /v1/worker/tasks/{taskID}/release.
	WorkerReleaseRequest struct {
		LeaseToken string `json:"leaseToken"`
	}
)
