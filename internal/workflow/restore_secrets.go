package workflow

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/open-source-cloud/fuse/pkg/secrets"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// errSecretUnavailable is returned when a step runs again and one of its secrets cannot be read.
// It is not journaled as an input error, because the next retry may find the secret.
var errSecretUnavailable = errors.New("secret not available")

func isSecretUnavailable(message string) bool {
	return strings.HasPrefix(message, errSecretUnavailable.Error())
}

// restoreSecrets returns the input of a step that runs again, with its secrets read again from the
// store. The journal only has the redaction marker in their place. Every other value stays as it was
// when the step first ran. A secret that cannot be read is an error, unless its value is still in memory.
func (w *Workflow) restoreSecrets(execID workflow.ExecID, node *Node, input map[string]any) (map[string]any, error) {
	refs := secretInputs(node)
	if len(refs) == 0 {
		return input, nil
	}
	restored, _ := withSecretsFrom(w.mappedInput(execID, node), input).(map[string]any)

	var errs []error
	for _, ref := range refs {
		if hasMarker(restored[ref.MapTo]) || hasMarkerInBranch(node, restored, ref.MapTo) {
			errs = append(errs, w.secretUnavailable(node, ref))
		}
	}
	return restored, errors.Join(errs...)
}

// secretUnavailable names the input and the secret, never the value.
func (w *Workflow) secretUnavailable(node *Node, ref InputMapping) error {
	var err error
	switch ref.Source {
	case SourceSecret:
		_, err = w.resolveSecret(ref.Variable)
	case SourceCredential:
		_, err = w.resolveCredential(ref.Variable)
	default:
		_, err = w.resolveSchemaValue(ref.Value)
	}
	if err == nil {
		err = errors.New("the step does not say which of its edges the value came from")
	}
	return fmt.Errorf("%w: node %q: input %q: %w", errSecretUnavailable, node.ID(), ref.MapTo, err)
}

// secretInputs returns the input mappings of a node that read a secret, one for each input.
func secretInputs(node *Node) []InputMapping {
	var refs []InputMapping
	for _, edge := range node.InputEdges() {
		for _, mapping := range edge.Input() {
			known := slices.ContainsFunc(refs, func(ref InputMapping) bool { return ref.MapTo == mapping.MapTo })
			if mapping.readsSecret() && !known {
				refs = append(refs, mapping)
			}
		}
	}
	return refs
}

func (m InputMapping) readsSecret() bool {
	switch m.Source {
	case SourceSecret, SourceCredential:
		return true
	case SourceSchema:
		s, ok := m.Value.(string)
		return ok && (secrets.HasSecretRef(s) || secrets.HasCredentialRef(s))
	default:
		return false
	}
}

// mappedInput maps the input of a step that already started again, the way it was mapped then.
// Errors are left out: only the secrets of the result are used.
func (w *Workflow) mappedInput(execID workflow.ExecID, node *Node) map[string]any {
	edge, join := w.edgeTakenTo(execID, node)
	if join {
		input, _ := w.resolveJoinInputs(node)
		return input
	}
	if edge == nil {
		return nil
	}
	input, _ := w.inputMapping(edge, edge.Input())
	return input
}

// edgeTakenTo reads from the journal how a step was reached: over one edge from the step before it
// on its thread, from the loop that started its iteration, or, when it started its own thread, over
// all the edges of the node together (join).
func (w *Workflow) edgeTakenTo(execID workflow.ExecID, node *Node) (edge *Edge, join bool) {
	entries := w.journal.Entries()
	first := firstExecOf(entries, execID.String())
	started := slices.IndexFunc(entries, func(e JournalEntry) bool {
		return e.Type == JournalStepStarted && e.ExecID == first
	})
	var ended JournalEntryType // how the step before it ended, after its automatic retries
	for i := started - 1; i >= 0; i-- {
		entry := entries[i]
		if entry.ThreadID != entries[started].ThreadID {
			continue
		}
		switch entry.Type {
		case JournalThreadCreated:
			return nil, true
		case JournalForEachIterationStarted:
			return firstEdgeInto(node, func(e *Edge) bool { return e.Condition() != nil && e.Condition().Name == "each" }), false
		case JournalStepCompleted, JournalStepFailed:
			if ended == "" {
				ended = entry.Type
			}
		case JournalStepStarted:
			return w.edgeFrom(entry, node, ended == JournalStepFailed), false
		}
	}
	return nil, false
}

// edgeFrom returns the edge a step follows to node when it ends, the first one when several match.
func (w *Workflow) edgeFrom(source JournalEntry, node *Node, failed bool) *Edge {
	sourceNode, err := w.graph.FindNode(source.FunctionNodeID)
	if err != nil {
		return nil
	}
	followed := w.findErrorEdges(sourceNode)
	if !failed {
		outputs := w.aggregatedOutput
		if t := w.threads.Get(source.ThreadID); t != nil {
			outputs = w.outputsFor(t)
		}
		followed = successEdges(sourceNode)
		if len(followed) > 1 {
			followed = w.filterOutputEdgesByConditionals(sourceNode, outputs)
		}
	}
	return firstEdgeInto(node, func(e *Edge) bool { return slices.Contains(followed, e) })
}

func firstEdgeInto(node *Node, taken func(*Edge) bool) *Edge {
	for _, edge := range node.InputEdges() {
		if taken(edge) {
			return edge
		}
	}
	return nil
}

// firstExecOf follows manual retries back to the execution that had its input mapped.
func firstExecOf(entries []JournalEntry, execID string) string {
	for i := len(entries) - 1; i >= 0; i-- {
		if entries[i].Type == JournalStepManualRetry && entries[i].ExecID == execID {
			if previous, ok := entries[i].Data["previousExecId"].(string); ok {
				execID = previous
			}
		}
	}
	return execID
}

// withSecretsFrom returns saved with each secret of mapped put where saved has a secret or its
// marker, or has nothing because the secret was missing when the step ran.
func withSecretsFrom(mapped, saved any) any {
	switch fresh := mapped.(type) {
	case secrets.SecretValue:
		if _, inMemory := saved.(secrets.SecretValue); inMemory || saved == nil || saved == secrets.RedactedMarker {
			return fresh
		}
	case map[string]any:
		old, ok := saved.(map[string]any)
		if !ok {
			return saved
		}
		restored := make(map[string]any, len(old))
		maps.Copy(restored, old)
		for key, value := range fresh {
			before, exists := old[key]
			_, isSecret := value.(secrets.SecretValue)
			if exists || isSecret {
				restored[key] = withSecretsFrom(value, before)
			}
		}
		return restored
	case []any:
		old, ok := saved.([]any)
		if !ok || len(old) != len(fresh) {
			return saved
		}
		restored := make([]any, len(old))
		for i := range old {
			restored[i] = withSecretsFrom(fresh[i], old[i])
		}
		return restored
	}
	return saved
}

func hasMarker(value any) bool {
	if list, ok := value.([]any); ok {
		return slices.ContainsFunc(list, hasMarker)
	}
	return value == secrets.RedactedMarker
}

// hasMarkerInBranch looks for the input where the keyed merge strategy puts it, under its edge.
func hasMarkerInBranch(node *Node, input map[string]any, name string) bool {
	return slices.ContainsFunc(node.InputEdges(), func(edge *Edge) bool {
		branch, ok := input[edge.ID()].(map[string]any)
		return ok && hasMarker(branch[name])
	})
}
