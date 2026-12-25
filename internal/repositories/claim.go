package repositories

import "time"

// ClaimedWorkflow represents a workflow claimed by an HA node.
type ClaimedWorkflow struct {
	WorkflowID string
	SchemaID   string
	State      string
}

// NodeAddress is where other nodes reach a node.
type NodeAddress struct {
	Host string
	Port uint16
}

// ClaimRepository manages HA workflow claiming and node heartbeats.
type ClaimRepository interface {
	// ClaimWorkflows atomically claims unclaimed workflows, and those of nodes that died, for the
	// given node. A node is taken for dead when it has not sent a heartbeat for the lease timeout.
	// A freshly created untriggered workflow is left to the node that created it until the
	// lease timeout passes; after that it is claimable, including by its own node when the
	// trigger that should have started it was lost. Returns up to limit claimed workflows.
	ClaimWorkflows(nodeID string, limit int) ([]ClaimedWorkflow, error)

	// ClaimWorkflow atomically claims a single workflow for nodeID. It returns true when this node
	// now owns the workflow (it was unclaimed, already this node's, or the previous owner
	// died) and false when another live node owns it. Used by a node to claim a workflow it is
	// about to run, so the sweep on other nodes cannot steal it (ADR-0018).
	ClaimWorkflow(nodeID, workflowID string) (bool, error)

	// OpenWorkflows returns the running and sleeping workflows that nodeID claimed.
	OpenWorkflows(nodeID string) ([]string, error)

	// ReleaseWorkflows releases all workflows claimed by the given node.
	ReleaseWorkflows(nodeID string) error

	// Heartbeat upserts the node's heartbeat record.
	Heartbeat(nodeID string, host string, port int) error

	// LiveNodes returns the nodes with a heartbeat within the given timeout that accept
	// connections from other nodes, that is, whose heartbeat carries a port.
	LiveNodes(timeout time.Duration) ([]NodeAddress, error)

	// FindStaleNodes returns node IDs whose last heartbeat is older than the given timeout.
	FindStaleNodes(timeout time.Duration) ([]string, error)

	// ReassignFromStaleNodes releases workflows claimed by stale nodes so they can be reclaimed.
	// Returns the number of workflows released.
	ReassignFromStaleNodes(staleNodeIDs []string) (int, error)

	// RemoveNodes deletes the heartbeat records of nodes that are gone.
	RemoveNodes(nodeIDs []string) error

	// CanIdle reports whether nodeID is the only registered node and no workflow is open, so
	// nothing can need a claim until this node starts a workflow itself (ADR-0051).
	CanIdle(nodeID string) (bool, error)
}
