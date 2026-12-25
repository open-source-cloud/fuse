package repositories

// SlotRequest asks for one of the Limit places that a schema gives to each key value (ADR-0084).
type SlotRequest struct {
	WorkflowID string
	SchemaID   string
	// Key is the value of the concurrency key, or "" for a schema without one.
	Key   string
	Limit int
	// Priority puts the workflow in the queue as if it had arrived that many minutes earlier, or
	// later when it is negative (ADR-0094).
	Priority int
}

// SlotRepository counts the workflows that run under a concurrency limit, and keeps those that
// wait in order. A slot belongs to a workflow and not to a replica: when a replica dies, the
// workflow keeps its slot until it ends on the replica that takes it over.
type SlotRepository interface {
	// Acquire gives the workflow a slot, or puts it in the queue of its group and returns
	// false. Asking again changes nothing and returns whether it has its slot by now. The
	// workflow must be saved.
	Acquire(req SlotRequest) (bool, error)
	// Take gives the workflow a slot without waiting, even above the limit. It is for a workflow
	// that already started.
	Take(req SlotRequest) error
	// Release frees the slot of a workflow, or takes it out of the queue.
	Release(workflowID string) error
	// Leave takes a waiting workflow out of the queue and claims it for nodeID, which must end it. It
	// returns false when the workflow does not wait.
	Leave(nodeID, workflowID string) (bool, error)
	// SchemasWaiting returns the schemas that have workflows in a queue.
	SchemasWaiting() ([]string, error)
	// Admit gives the free slots of a schema to the workflows whose turn it is, claims them for
	// nodeID and returns their ids. A limit of 0 admits all of them. It returns a part of them when
	// there are many, so call it until it returns none.
	Admit(nodeID, schemaID string, limit int) ([]string, error)
}

// MaxAdmitGroups and MaxAdmitPerGroup bound what one Admit call does.
const (
	MaxAdmitGroups   = 50
	MaxAdmitPerGroup = 50
)
