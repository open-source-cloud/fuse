package workflow

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/open-source-cloud/fuse/internal/packages"
	"github.com/open-source-cloud/fuse/internal/workflow/workflowactions"
	"github.com/open-source-cloud/fuse/pkg/secrets"
	pkgworkflow "github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/require"
)

const secretEnv = "default"

func secretStore(t *testing.T, values map[string]string) *secrets.MemorySecretStore {
	t.Helper()
	store := secrets.NewMemorySecretStore()
	for name, value := range values {
		require.NoError(t, store.Set(context.Background(), secrets.Scope{Environment: secretEnv}, name, value))
	}
	return store
}

func secretWorkflow(t *testing.T, schema *GraphSchema, store secrets.SecretStore) *Workflow {
	t.Helper()
	graph, err := NewGraph(schema)
	require.NoError(t, err)
	for _, node := range schema.Nodes {
		require.NoError(t, graph.UpdateNodeMetadata(node.ID, &packages.FunctionMetadata{
			Input: packages.FunctionInputMetadata{CustomParameters: true},
		}))
	}
	w := New(pkgworkflow.NewID(), graph, secretEnv)
	w.SetSecretResolver(secrets.NewResolver(store, secretEnv))
	return w
}

// restarted stores the journal and loads it in a new workflow, as an engine does after a restart.
func restarted(t *testing.T, w *Workflow, store secrets.SecretStore) *Workflow {
	t.Helper()
	stored, err := json.Marshal(w.Journal().Entries())
	require.NoError(t, err)
	require.NotContains(t, string(stored), "KEY", "the journal never has the value of a secret")
	var entries []JournalEntry
	require.NoError(t, json.Unmarshal(stored, &entries))
	resumed := New(w.ID(), w.Graph(), secretEnv)
	resumed.SetSecretResolver(secrets.NewResolver(store, secretEnv))
	resumed.Journal().LoadFrom(entries)
	return resumed
}

func failStep(w *Workflow, action *workflowactions.RunFunctionAction) {
	failed := pkgworkflow.FunctionResult{Output: pkgworkflow.FunctionOutput{Status: pkgworkflow.FunctionError}}
	w.SetResultFor(action.FunctionExecID, &failed)
}

func retryStep(t *testing.T, w *Workflow, execID pkgworkflow.ExecID) *workflowactions.RunFunctionAction {
	t.Helper()
	w.SetState(StateError)
	action, err := w.RetryNode(execID)
	require.NoError(t, err)
	return action.(*workflowactions.RunFunctionAction)
}

func oneStepSchema(inputs ...InputMapping) *GraphSchema {
	return &GraphSchema{
		ID: "secret", Name: "secret",
		Nodes: []*NodeSchema{
			{ID: "start", Function: "fn/start"},
			{ID: "call", Function: "fn/call", Retry: &RetryPolicy{MaxAttempts: 3, Backoff: BackoffConfig{Type: BackoffFixed}}},
		},
		Edges: []*EdgeSchema{{ID: "e", From: "start", To: "call", Input: inputs}},
	}
}

func revealed(t *testing.T, value any) string {
	t.Helper()
	secret, ok := value.(secrets.SecretValue)
	require.True(t, ok, "expected a secret, got %v", value)
	return secret.Reveal()
}

func TestRestart_StepsRunAgainWithTheirSecrets(t *testing.T) {
	credential := secrets.CredentialSecretName("api", "token")
	inputs := []InputMapping{
		fromSchema("Bearer {{secret:key}}", "header"),
		{Source: SourceSecret, Variable: "key", MapTo: "key"},
		{Source: SourceCredential, Variable: "api.token", MapTo: "token"},
		fromStartOut("order"),
	}
	runAgain := map[string]func(*testing.T, *Workflow, *workflowactions.RunFunctionAction) map[string]any{
		"step cut off by the restart": func(_ *testing.T, w *Workflow, _ *workflowactions.RunFunctionAction) map[string]any {
			return w.Resume().(*workflowactions.RunFunctionAction).Args
		},
		"automatic retry": func(_ *testing.T, w *Workflow, first *workflowactions.RunFunctionAction) map[string]any {
			w.Resume()
			failStep(w, first)
			return w.HandleNodeFailure(first.ThreadID, first.FunctionExecID).(*workflowactions.RetryFunctionAction).Args
		},
		"manual retry": func(t *testing.T, w *Workflow, first *workflowactions.RunFunctionAction) map[string]any {
			w.Resume()
			failStep(w, first)
			return retryStep(t, w, first.FunctionExecID).Args
		},
	}
	for name, run := range runAgain {
		t.Run(name, func(t *testing.T) {
			first := secretWorkflow(t, oneStepSchema(inputs...), secretStore(t, map[string]string{"key": "OLD-KEY", credential: "TOKEN-KEY"}))
			action := runToSum(t, first, map[string]any{"out": 42})
			w := restarted(t, first, secretStore(t, map[string]string{"key": "NEW-KEY", credential: "TOKEN-KEY"}))

			args := run(t, w, action)

			require.Equal(t, "Bearer NEW-KEY", revealed(t, args["header"]))
			require.Equal(t, "NEW-KEY", revealed(t, args["key"]))
			require.Equal(t, "TOKEN-KEY", revealed(t, args["token"]))
			require.EqualValues(t, 42, args["order"])
			restarted(t, w, secretStore(t, nil)) // checks the journal
		})
	}
}

func TestRetryNode_SecretThatCannotBeRead(t *testing.T) {
	schema := oneStepSchema(InputMapping{Source: SourceSecret, Variable: "key", MapTo: "key"})
	first := secretWorkflow(t, schema, secretStore(t, map[string]string{"key": "OLD-KEY"}))
	action := runToSum(t, first, nil)
	failStep(first, action)

	empty := secretStore(t, nil)
	w := restarted(t, first, empty)
	w.Resume()
	retry := retryStep(t, w, action.FunctionExecID)
	require.Contains(t, w.InputError(retry.FunctionExecID), `secret not available: node "call": input "key"`)

	failStep(w, retry)
	require.NoError(t, empty.Set(context.Background(), secrets.Scope{Environment: secretEnv}, "key", "NEW-KEY"))
	again := retryStep(t, w, retry.FunctionExecID)
	require.Empty(t, w.InputError(again.FunctionExecID), "the secret is back, so the step can run")
	require.Equal(t, "NEW-KEY", revealed(t, again.Args["key"]))
}

func TestRetryNode_SecretAddedAfterTheFirstRun(t *testing.T) {
	store := secretStore(t, nil)
	w := secretWorkflow(t, oneStepSchema(InputMapping{Source: SourceSecret, Variable: "key", MapTo: "key"}), store)
	action := runToSum(t, w, nil)
	require.NotContains(t, action.Args, "key")
	failStep(w, action)
	require.NoError(t, store.Set(context.Background(), secrets.Scope{Environment: secretEnv}, "key", "NEW-KEY"))

	require.Equal(t, "NEW-KEY", revealed(t, retryStep(t, w, action.FunctionExecID).Args["key"]))
}

// Outside a loop a node with two input edges is a join, which takes the inputs of both.
func TestRetryNode_UsesTheSecretOfTheEdgeTakenInALoop(t *testing.T) {
	secretEdge := func(id, from, secret string, onError bool) *EdgeSchema {
		return &EdgeSchema{ID: id, From: from, To: "call", OnError: onError,
			Input: []InputMapping{{Source: SourceSecret, Variable: secret, MapTo: "key"}}}
	}
	schema := &GraphSchema{
		ID: "edges", Name: "edges",
		Nodes: []*NodeSchema{{ID: "loop", Function: "system/foreach"}, {ID: "start", Function: "fn/start"}, {ID: "call", Function: "fn/call"}},
		Edges: []*EdgeSchema{{ID: "each", From: "loop", To: "start", Conditional: &EdgeCondition{Name: "each"}}, secretEdge("ok", "start", "main", false), secretEdge("bad", "start", "backup", true)},
	}
	store := secretStore(t, map[string]string{"main": "MAIN-KEY", "backup": "BACKUP-KEY"})
	for name, want := range map[string]string{"success": "MAIN-KEY", "error": "BACKUP-KEY"} {
		t.Run(name, func(t *testing.T) {
			first := secretWorkflow(t, schema, store)
			first.Trigger()
			start, _, err := first.StartForEachIteration("", 0, "loop", map[string]any{"item": "x"})
			require.NoError(t, err)
			var next workflowactions.Action
			if name == "error" {
				failStep(first, start)
				next = first.HandleNodeFailure(start.ThreadID, start.FunctionExecID)
			} else {
				result := pkgworkflow.NewFunctionResultSuccessWith(nil)
				first.SetResultFor(start.FunctionExecID, &result)
				next = first.Next(start.ThreadID)
			}
			call := next.(*workflowactions.RunFunctionAction)
			require.Equal(t, want, revealed(t, call.Args["key"]))
			failStep(first, call)

			w := restarted(t, first, store)
			w.Resume()
			retry := retryStep(t, w, call.FunctionExecID)
			require.Equal(t, want, revealed(t, retry.Args["key"]))
			failStep(w, retry)
			w = restarted(t, w, store)
			w.Resume()
			require.Equal(t, want, revealed(t, retryStep(t, w, retry.FunctionExecID).Args["key"]), "a retry of a retry")
		})
	}
}

func TestRetryNode_SecretsOfAJoin(t *testing.T) {
	secretFrom := func(id, from, secret string) *EdgeSchema {
		return &EdgeSchema{ID: id, From: from, To: "call",
			Input: []InputMapping{{Source: SourceSecret, Variable: secret, MapTo: "key"}}}
	}
	for strategy, keys := range map[MergeStrategyType]func(map[string]any) []any{
		MergeAppend: func(args map[string]any) []any { return args["key"].([]any) },
		MergeKeyed: func(args map[string]any) []any {
			return []any{args["a-call"].(map[string]any)["key"], args["b-call"].(map[string]any)["key"]}
		},
	} {
		t.Run(string(strategy), func(t *testing.T) {
			store := secretStore(t, map[string]string{"a": "A-KEY", "b": "B-KEY"})
			first := secretWorkflow(t, &GraphSchema{
				ID: "join", Name: "join",
				Nodes: []*NodeSchema{
					{ID: "start", Function: "fn/start"}, {ID: "a", Function: "fn/a"}, {ID: "b", Function: "fn/b"},
					{ID: "call", Function: "fn/call", Merge: &MergeConfig{Strategy: strategy}},
				},
				Edges: []*EdgeSchema{
					{ID: "start-a", From: "start", To: "a"}, {ID: "start-b", From: "start", To: "b"},
					secretFrom("a-call", "a", "a"), secretFrom("b-call", "b", "b"),
				},
			}, store)
			start := first.Trigger().(*workflowactions.RunFunctionAction)
			result := pkgworkflow.NewFunctionResultSuccessWith(nil)
			first.SetResultFor(start.FunctionExecID, &result)
			var call *workflowactions.RunFunctionAction
			for _, branch := range first.Next(start.ThreadID).(*workflowactions.RunParallelFunctionsAction).Actions {
				first.SetResultFor(branch.FunctionExecID, &result)
				call, _ = first.Next(branch.ThreadID).(*workflowactions.RunFunctionAction)
			}
			require.NotNil(t, call)
			failStep(first, call)

			w := restarted(t, first, store)
			w.Resume()
			got := keys(retryStep(t, w, call.FunctionExecID).Args)

			require.Equal(t, []string{"A-KEY", "B-KEY"}, []string{revealed(t, got[0]), revealed(t, got[1])})
		})
	}
}

func TestRetryNode_SecretsOfALoopStep(t *testing.T) {
	store := secretStore(t, map[string]string{"key": "LOOP-KEY"})
	first := secretWorkflow(t, &GraphSchema{
		ID: "loop", Name: "loop",
		Nodes: []*NodeSchema{{ID: "loop", Function: "system/foreach"}, {ID: "call", Function: "fn/call"}},
		Edges: []*EdgeSchema{{ID: "each", From: "loop", To: "call", Conditional: &EdgeCondition{Name: "each"},
			Input: []InputMapping{{Source: SourceSecret, Variable: "key", MapTo: "key"}}}},
	}, store)
	first.Trigger()
	call, _, err := first.StartForEachIteration("", 0, "loop", map[string]any{"item": "x"})
	require.NoError(t, err)
	failStep(first, call)

	w := restarted(t, first, store)
	w.Resume()
	args := retryStep(t, w, call.FunctionExecID).Args

	require.Equal(t, "LOOP-KEY", revealed(t, args["key"]))
	require.Equal(t, "x", args["item"])
}
