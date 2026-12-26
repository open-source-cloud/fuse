package services

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/signals"
	"github.com/open-source-cloud/fuse/internal/workertask"
	"github.com/open-source-cloud/fuse/internal/workflow"
)

// Answer is data for the workflows that wait for a key (ADR-0109).
type Answer struct {
	Environment string
	Key         string
	Data        map[string]any
	// All gives the answer to everyone who waits for the key, and not only to the one that began last.
	All bool
	// From names who gives the answer. The same name with the same key gives it once: a second call finds
	// what the first one did. Empty when the caller does not repeat a call.
	From string
	// Since is when the caller first gave the answer. With All, a second call goes on with the waits that
	// were there then and that the first one did not reach.
	Since time.Time
}

// AwakeableResolver ends waits and tells their workflows.
type AwakeableResolver struct {
	awakeables repositories.AwakeableRepository
	signals    repositories.SignalRepository
}

// NewAwakeableResolver creates an AwakeableResolver. signalStore is nil with the memory driver.
func NewAwakeableResolver(awakeables repositories.AwakeableRepository, signalStore repositories.SignalRepository) *AwakeableResolver {
	return &AwakeableResolver{awakeables: awakeables, signals: signalStore}
}

// Answer gives an answer to the workflows that wait for its key and accept it, and returns their waits.
// None is not an error.
func (r *AwakeableResolver) Answer(sender workertask.Sender, answer Answer) ([]*workflow.Awakeable, error) {
	answered, err := r.answeredBefore(sender, answer)
	if err != nil {
		return nil, err
	}
	again := len(answered) > 0
	if again && (!answer.All || answer.Since.IsZero()) {
		return answered, nil
	}
	waiting, err := r.awakeables.FindWaiting(answer.Environment, answer.Key)
	if err != nil {
		return nil, err
	}
	for _, awakeable := range waiting {
		if (again && awakeable.CreatedAt.After(answer.Since)) || awakeable.Accepts(answer.Data) != nil {
			continue
		}
		err := r.awakeables.Resolve(awakeable.ID, answer.Data, answer.From)
		if errors.Is(err, repositories.ErrAwakeableNotFound) {
			continue // somebody else answered it, or its time passed
		}
		if err != nil {
			return nil, err
		}
		if err := r.Tell(sender, awakeable, answer.Data); err != nil {
			return nil, err
		}
		answered = append(answered, awakeable)
		if !answer.All {
			break
		}
	}
	return answered, nil
}

// answeredBefore returns the waits that an earlier call of the same caller ended. It tells their
// workflows again, because that call may have stopped before it did.
func (r *AwakeableResolver) answeredBefore(sender workertask.Sender, answer Answer) ([]*workflow.Awakeable, error) {
	if answer.From == "" {
		return nil, nil
	}
	answered, err := r.awakeables.FindResolvedBy(answer.Environment, answer.Key, answer.From)
	if err != nil {
		return nil, err
	}
	for _, awakeable := range answered {
		stored, err := r.awakeables.FindByID(awakeable.ID)
		if err != nil {
			return nil, err
		}
		if err := r.Tell(sender, awakeable, stored.Result); err != nil {
			return nil, err
		}
	}
	return slices.Clip(answered), nil
}

// Tell gives a workflow the data that ended its wait, wherever the workflow runs. A workflow ignores it
// the second time.
func (r *AwakeableResolver) Tell(sender workertask.Sender, awakeable *workflow.Awakeable, data map[string]any) error {
	sig, err := signals.NewAwakeableResolved(awakeable.WorkflowID, awakeable.ID, awakeable.ExecID, awakeable.ThreadID, data)
	if err != nil {
		return err
	}
	if r.signals != nil {
		inserted, err := r.signals.Enqueue(sig)
		if err != nil {
			return fmt.Errorf("store the answer for workflow %s: %w", awakeable.WorkflowID, err)
		}
		if !inserted {
			return nil
		}
	}
	_, err = ForwardSignal(sender, r.signals, sig)
	return err
}
