package ai

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/llm"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// fakeDecider is an openrouter provider whose decision models are scripted by model id.
type fakeDecider struct {
	fakeModel
	answers  map[string]map[string]llm.Answer
	requests []llm.DecisionRequest
}

func (f *fakeDecider) Decide(_ context.Context, req llm.DecisionRequest) (llm.Decision, error) {
	f.requests = append(f.requests, req)
	answers, ok := f.answers[req.Model]
	if !ok {
		return llm.Decision{}, errors.New("model is down")
	}
	return llm.Decision{Answers: answers, Usage: llm.Usage{PromptTokens: 5, CompletionTokens: 1, TotalTokens: 6}}, nil
}

func ptr[T any](v T) *T { return &v }

func runDecide(t *testing.T, fn func(llm.Registry, UsageRecorder) workflow.Function, d *fakeDecider, input map[string]any) (bool, workflow.FunctionOutput) {
	t.Helper()
	registry := llm.NewStaticRegistry(map[string]llm.Provider{llm.ProviderOpenRouter: d, "chat": &fakeModel{}}, "chat")
	return runFunction(t, fn(registry, NopUsageRecorder{}), "", input)
}

func TestDecide_AnswersEachQuestion(t *testing.T) {
	const jev = "typesafe/jev-1.16"
	tests := []struct {
		name     string
		question map[string]any
		answer   llm.Answer
		want     map[string]any
	}{
		{name: "yes", question: map[string]any{}, answer: llm.Answer{Yes: ptr(0.9)}, want: map[string]any{"decided": true, "answer": true, "probability": 0.9}},
		{name: "no", question: map[string]any{}, answer: llm.Answer{Yes: ptr(0.25)}, want: map[string]any{"decided": true, "answer": false, "probability": 0.75}},
		{name: "not sure enough", question: map[string]any{"minProbability": 0.8}, answer: llm.Answer{Yes: ptr(0.6)}, want: map[string]any{"decided": false, "probability": 0.6}},
		{name: "refused", question: map[string]any{}, answer: llm.Answer{Type: "refusal"}, want: map[string]any{"decided": false}},
		{name: "impossible probability", question: map[string]any{}, answer: llm.Answer{Yes: ptr(1.5)}, want: map[string]any{"decided": false}},
		{
			name:     "choice",
			question: map[string]any{"type": "choice", "options": []any{"refund", "exchange"}},
			answer:   llm.Answer{Choice: ptr("refund"), Probabilities: map[string]float64{"refund": 0.7, "exchange": 0.3}},
			want:     map[string]any{"decided": true, "answer": "refund", "probability": 0.7, "probabilities": map[string]float64{"refund": 0.7, "exchange": 0.3}},
		},
		{
			name:     "choice outside the options",
			question: map[string]any{"type": "choice", "options": map[string]any{"refund": "money back", "exchange": ""}},
			answer:   llm.Answer{Choice: ptr("other"), Probabilities: map[string]float64{"other": 1}},
			want:     map[string]any{"decided": false},
		},
		{
			name:     "score",
			question: map[string]any{"type": "score", "options": []any{"calm", "annoyed", "furious"}},
			answer:   llm.Answer{Score: ptr(2.0), Probabilities: map[string]float64{"0": 0.1, "1": 0.1, "2": 0.8}},
			want:     map[string]any{"decided": true, "answer": 2, "probability": 0.8, "probabilities": map[string]float64{"0": 0.1, "1": 0.1, "2": 0.8}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.question["name"], tt.question["question"] = "q", "What now?"
			d := &fakeDecider{answers: map[string]map[string]llm.Answer{jev: {"q": tt.answer}}}

			async, out := runDecide(t, makeDecideFunction, d, map[string]any{"input": map[string]any{"text": "broken box"}, "questions": []any{tt.question}})

			assert.True(t, async)
			require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
			assert.Equal(t, map[string]any{"q": tt.want}, out.Data["output"])
			assert.Equal(t, jev, out.Data["model"])
			require.Len(t, d.requests, 1)
			assert.True(t, d.requests[0].ZeroRetention, "the input is not kept unless the node allows it")
		})
	}
}

func TestDecide_TriesTheNextModel(t *testing.T) {
	d := &fakeDecider{answers: map[string]map[string]llm.Answer{"second": {"q": {Yes: ptr(1.0)}}}}

	_, out := runDecide(t, makeDecideFunction, d, map[string]any{
		"input": "x", "models": []any{"first", "second"}, "zeroDataRetention": false,
		"questions": []any{map[string]any{"name": "q", "question": "Is it?"}},
	})

	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	assert.Equal(t, "second", out.Data["model"])
	require.Len(t, d.requests, 2)
	assert.False(t, d.requests[1].ZeroRetention)
}

func TestDecide_Failures(t *testing.T) {
	yesNo := map[string]any{"name": "q", "question": "Is it?"}
	with := func(key string, value any) map[string]any {
		q := map[string]any{"name": "q", "question": "Is it?"}
		q[key] = value
		return q
	}
	choice := func(options any) map[string]any {
		return map[string]any{"name": "q", "question": "Which?", "type": "choice", "options": options}
	}
	tests := []struct {
		name  string
		input map[string]any
		async bool
		want  string
	}{
		{name: "no input", input: map[string]any{"input": " "}, want: "input is required"},
		{name: "no questions", input: map[string]any{"questions": nil}, want: "1 to 50"},
		{name: "no name", input: map[string]any{"questions": []any{with("name", "")}}, want: "name and question"},
		{name: "duplicate", input: map[string]any{"questions": []any{yesNo, yesNo}}, want: "duplicate name"},
		{name: "unknown type", input: map[string]any{"questions": []any{with("type", "essay")}}, want: "unknown type"},
		{name: "half described", input: map[string]any{"questions": []any{with("options", map[string]any{"true": "yes"})}}, want: "both true and false"},
		{name: "probability", input: map[string]any{"questions": []any{with("minProbability", 80)}}, want: "from 0 to 1"},
		{name: "one option", input: map[string]any{"questions": []any{choice([]any{"a"})}}, want: "at least two"},
		{name: "one step", input: map[string]any{"questions": []any{map[string]any{"name": "q", "question": "How?", "type": "score", "options": []any{"a"}}}}, want: "at least two"},
		{name: "bad models", input: map[string]any{"models": "jev"}, want: "list of model ids"},
		{name: "provider without decisions", input: map[string]any{"provider": "chat"}, async: true, want: "no decision models"},
		{name: "every model down", input: map[string]any{"models": []any{"a", "b"}}, async: true, want: "b: model is down"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			input := map[string]any{"input": "x", "questions": []any{yesNo}}
			for k, v := range tt.input {
				input[k] = v
			}

			async, out := runDecide(t, makeDecideFunction, &fakeDecider{}, input)

			assert.Equal(t, tt.async, async)
			require.Equal(t, workflow.FunctionError, out.Status)
			assert.Contains(t, out.Data["error"], tt.want)
		})
	}
}

func TestClassify_DecisionModels(t *testing.T) {
	d := &fakeDecider{answers: map[string]map[string]llm.Answer{
		"refuses": {"class": {Type: "refusal"}},
		"jev":     {"class": {Choice: ptr("praise"), Probabilities: map[string]float64{"praise": 0.6, "complaint": 0.4}}},
	}}

	_, out := runDecide(t, makeClassifyFunction, d, map[string]any{
		"input":          "not bad",
		"classes":        []any{map[string]any{"label": "praise", "description": "The customer is happy"}, "complaint"},
		"decisionModels": []any{"refuses", "jev"},
		"minConfidence":  0.8,
		"fallbackLabel":  "review",
	})

	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	assert.Equal(t, map[string]any{
		"label": "review", "suggestedLabel": "praise", "accepted": false, "confidence": 0.6,
		"probabilities": map[string]float64{"praise": 0.6, "complaint": 0.4},
	}, out.Data["output"])
	assert.Equal(t, "jev", out.Data["model"])
	assert.Equal(t, map[string]string{"praise": "The customer is happy", "complaint": "complaint"}, d.requests[1].Questions["class"].Criteria)
}

func TestClassify_MinConfidence(t *testing.T) {
	tests := []struct {
		name     string
		fallback string
		want     map[string]any
	}{
		{name: "without fallback label", want: map[string]any{"label": "positive", "confidence": 0.5, "accepted": false}},
		{name: "with fallback label", fallback: "review", want: map[string]any{"label": "review", "suggestedLabel": "positive", "confidence": 0.5, "accepted": false}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := &fakeModel{replies: respond(`{"label":"positive","confidence":0.5}`)}

			_, out := runDataFn(t, makeClassifyFunction, m, map[string]any{
				"input": "fine", "classes": []any{map[string]any{"label": "positive", "description": "likes it"}, "negative"},
				"instructions": "Irony is negative.", "minConfidence": 0.7, "fallbackLabel": tt.fallback,
			})

			require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
			assert.Equal(t, tt.want, out.Data["output"])
			assert.Contains(t, m.requests[0].lastText(), "positive: likes it")
			assert.Contains(t, m.requests[0].system, "Irony is negative.")
		})
	}
}

func TestMetadata_EdgesCanBranchOnTheAnswer(t *testing.T) {
	// The engine only looks at the conditions of edges that leave a function with a conditional output.
	assert.True(t, DecideFunctionMetadata().Output.ConditionalOutput)
	assert.True(t, ClassifyFunctionMetadata().Output.ConditionalOutput)
	assert.Equal(t, "output.label", ClassifyFunctionMetadata().Output.ConditionalOutputField)
}
