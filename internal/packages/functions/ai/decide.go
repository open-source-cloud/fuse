package ai

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/rs/zerolog/log"

	"github.com/open-source-cloud/fuse/internal/llm"
	"github.com/open-source-cloud/fuse/internal/packages/transport"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// DecideFunctionID is the id of the ai/decide function.
const DecideFunctionID = "decide"

const (
	// maxQuestions caps the questions of one ai/decide node.
	maxQuestions = 50
	// answerYes and answerNo are the keys of a yes/no question's criteria.
	answerYes = "true"
	answerNo  = "false"
)

// Question types of ai/decide.
const (
	questionYesNo  = "yesno"
	questionChoice = "choice"
	questionScore  = "score"
)

// defaultDecisionModels are tried in order when the node names none.
var defaultDecisionModels = []string{"typesafe/jev-1.16", "google/gemini-decision-2"}

// ErrDecideInputRequired is returned when ai/decide gets nothing to decide about.
var ErrDecideInputRequired = errors.New("ai/decide: input is required")

// decisionParameters are the inputs of every function that asks a decision model.
func decisionParameters() []workflow.ParameterSchema {
	return []workflow.ParameterSchema{
		{Name: "zeroDataRetention", Type: "bool", Required: false, Default: true, Description: "Only for decision models: use only backends that do not keep the input nor train on it"},
	}
}

// DecideFunctionMetadata returns the metadata of ai/decide.
func DecideFunctionMetadata() workflow.FunctionMetadata {
	return workflow.FunctionMetadata{
		Transport: transport.Internal,
		Input: workflow.InputMetadata{
			Parameters: append([]workflow.ParameterSchema{
				{Name: "input", Type: "any", Required: true, Description: "What to decide about: text, an object or a list"},
				{Name: "questions", Type: "array", Required: true, Description: "Questions to answer: a list of {name, type, question, options, minProbability}. type is yesno (default), choice or score. options is {true, false} descriptions for yesno (optional), a list of labels or a map of label to description for choice, and a list from lowest to highest for score. minProbability (0 to 1) leaves the question undecided when the model is less sure than that"},
				{Name: "provider", Type: "string", Required: false, Default: llm.ProviderOpenRouter, Description: "Provider registry key. It must serve decision models, which only openrouter does"},
				{Name: "models", Type: "array", Required: false, Description: "Decision models, tried in order until one answers. Defaults to " + strings.Join(defaultDecisionModels, ", ")},
			}, decisionParameters()...),
			Edges: workflow.InputEdgeMetadata{Count: 0, Parameters: []workflow.ParameterSchema{}},
		},
		Output: workflow.OutputMetadata{
			Parameters: []workflow.ParameterSchema{
				{Name: "output", Type: "map", Required: true, Description: "By question name: {decided, answer, probability}. answer is a bool, a label or a position on the scale starting at 0, and is absent when decided is false. choice and score also have probabilities"},
				{Name: "model", Type: "string", Required: true, Description: "The model that answered"},
				{Name: "usage", Type: "map", Required: false, Description: "Token usage: promptTokens, completionTokens, totalTokens, cachedTokens"},
			},
			Edges:             []workflow.OutputEdgeMetadata{},
			ConditionalOutput: true,
		},
	}
}

// question is one entry of the questions input.
type question struct {
	name           string
	kind           string
	minProbability float64
	labels         []string // labels of a choice, or steps of a score
	ask            llm.Question
}

func makeDecideFunction(providers llm.Registry, usage UsageRecorder) workflow.Function {
	return func(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
		input := execInfo.Input
		state := input.Get("input")
		if text, isText := state.(string); state == nil || (isText && strings.TrimSpace(text) == "") {
			return workflow.NewFunctionResultError(ErrDecideInputRequired)
		}
		questions, err := parseQuestions(input.GetAnySliceOrDefault("questions", nil))
		if err != nil {
			return workflow.NewFunctionResultError(fmt.Errorf("ai/decide: %w", err))
		}
		models, err := decisionModels(input, "models")
		if err != nil {
			return workflow.NewFunctionResultError(fmt.Errorf("ai/decide: %w", err))
		}
		if len(models) == 0 {
			models = defaultDecisionModels
		}
		asked := make(map[string]llm.Question, len(questions))
		for _, q := range questions {
			asked[q.name] = q.ask
		}

		return runDecision(execInfo, providers, usage, decisionCall{
			function:  DecideFunctionID,
			models:    models,
			state:     state,
			questions: asked,
			output: func(answers map[string]llm.Answer) (map[string]any, error) {
				out := make(map[string]any, len(questions))
				for _, q := range questions {
					out[q.name] = q.result(answers[q.name])
				}
				return out, nil
			},
		})
	}
}

// decisionCall is one request to decision models.
type decisionCall struct {
	function  string
	models    []string
	state     any
	questions map[string]llm.Question
	// output shapes the node's output from the answers. An error makes the next model answer.
	output func(map[string]llm.Answer) (map[string]any, error)
}

// runDecision asks the models in order, off the worker pool, and finishes the node with the first that
// answers. One model answers every question, because each has its own idea of how sure 0.8 is.
func runDecision(execInfo *workflow.ExecutionInfo, providers llm.Registry, usage UsageRecorder, call decisionCall) (workflow.FunctionResult, error) {
	providerName := execInfo.Input.GetStr("provider")
	if providerName == "" {
		providerName = llm.ProviderOpenRouter
	}
	zeroRetention := true
	if keep, ok := execInfo.Input.Get("zeroDataRetention").(bool); ok {
		zeroRetention = keep
	}
	transport.Go(execInfo, func() {
		ctx := execInfo.Context()
		decider, err := resolveDecider(ctx, providers, execInfo.Environment, providerName)
		if err != nil {
			log.Error().Err(err).Str("function", call.function).Str("provider", providerName).Msg("ai decision provider resolution failed")
			execInfo.Finish(errorOutput(fmt.Sprintf("ai/%s: %v", call.function, err)))
			return
		}
		var total llm.Usage
		var failures []error
		for _, name := range call.models {
			decision, err := decideOnce(ctx, decider, llm.DecisionRequest{Model: name, State: call.state, Questions: call.questions, ZeroRetention: zeroRetention})
			recordDecision(usage, call.function, providerName, name, decision.Usage, err)
			total.Add(decision.Usage)
			var output map[string]any
			if err == nil {
				output, err = call.output(decision.Answers)
			}
			if err == nil {
				execInfo.Finish(outputWithUsage(output, name, total))
				return
			}
			log.Warn().Err(err).Str("function", call.function).Str("model", name).Msg("ai decision model did not answer")
			failures = append(failures, fmt.Errorf("%s: %w", name, err))
			if ctx.Err() != nil {
				break
			}
		}
		execInfo.Finish(failedOutput(call.function, errors.Join(failures...), total))
	})
	return workflow.NewFunctionResultAsync(), nil
}

func resolveDecider(ctx context.Context, providers llm.Registry, environment, name string) (llm.Decider, error) {
	provider, err := providers.Get(ctx, environment, name)
	if err != nil {
		return nil, err
	}
	decider, ok := provider.(llm.Decider)
	if !ok {
		return nil, fmt.Errorf("%w: %q", llm.ErrDecisionsNotSupported, name)
	}
	return decider, nil
}

func decideOnce(ctx context.Context, decider llm.Decider, req llm.DecisionRequest) (llm.Decision, error) {
	ctx, cancel := context.WithTimeout(ctx, chatTimeout)
	defer cancel()
	return decider.Decide(ctx, req)
}

func recordDecision(recorder UsageRecorder, function, provider, model string, u llm.Usage, err error) {
	if err != nil {
		recorder.RecordCall(function, provider, model, callStatusError)
		return
	}
	recorder.RecordCall(function, provider, model, callStatusSuccess)
	recorder.RecordUsage(function, provider, model, u)
}

// decisionModels reads an optional list of model ids.
func decisionModels(input *workflow.FunctionInput, key string) ([]string, error) {
	raw := input.Get(key)
	if raw == nil {
		return nil, nil
	}
	models, ok := stringSlice(raw)
	if !ok {
		return nil, fmt.Errorf("%s must be a list of model ids", key)
	}
	for _, m := range models {
		if strings.TrimSpace(m) == "" {
			return nil, fmt.Errorf("%s has an empty model id", key)
		}
	}
	return models, nil
}

func parseQuestions(raw []any) ([]question, error) {
	if len(raw) == 0 || len(raw) > maxQuestions {
		return nil, fmt.Errorf("questions must be a list of 1 to %d questions", maxQuestions)
	}
	out := make([]question, 0, len(raw))
	seen := make(map[string]bool, len(raw))
	for i, item := range raw {
		m, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("questions[%d] must be an object", i)
		}
		q, err := parseQuestion(m)
		if err != nil {
			return nil, fmt.Errorf("questions[%d]: %w", i, err)
		}
		if seen[q.name] {
			return nil, fmt.Errorf("questions[%d]: duplicate name %q", i, q.name)
		}
		seen[q.name] = true
		out = append(out, q)
	}
	return out, nil
}

func parseQuestion(m map[string]any) (question, error) {
	name, _ := m["name"].(string)
	text, _ := m["question"].(string)
	if strings.TrimSpace(name) == "" || strings.TrimSpace(text) == "" {
		return question{}, errors.New("name and question are required")
	}
	q := question{name: name, ask: llm.Question{Instructions: text}}
	q.kind, _ = m["type"].(string)
	if q.kind == "" {
		q.kind = questionYesNo
	}
	if raw := m["minProbability"]; raw != nil {
		minimum, ok := toFloat(raw)
		if !ok || minimum < 0 || minimum > 1 {
			return question{}, errors.New("minProbability must be a number from 0 to 1")
		}
		q.minProbability = minimum
	}
	return q, q.setOptions(m["options"])
}

func (q *question) setOptions(options any) error {
	switch q.kind {
	case questionYesNo:
		q.ask.Type = llm.QuestionYesNo
		return q.setYesNoCriteria(options)
	case questionChoice:
		criteria, labels, err := choiceCriteria(options)
		if err != nil {
			return err
		}
		q.ask.Type, q.ask.Criteria, q.labels = llm.QuestionChoice, criteria, labels
		return nil
	case questionScore:
		steps, ok := stringSlice(options)
		if !ok || len(steps) < 2 {
			return errors.New("options of a score must be a list of at least two descriptions, from lowest to highest")
		}
		q.ask.Type, q.ask.Criteria, q.labels = llm.QuestionScore, steps, steps
		return nil
	default:
		return fmt.Errorf("unknown type %q (want %s, %s or %s)", q.kind, questionYesNo, questionChoice, questionScore)
	}
}

func (q *question) setYesNoCriteria(options any) error {
	if options == nil {
		return nil
	}
	m, _ := options.(map[string]any)
	yes, hasYes := m[answerYes].(string)
	no, hasNo := m[answerNo].(string)
	if !hasYes || !hasNo || len(m) != 2 {
		return errors.New("options of a yesno question must describe both true and false")
	}
	q.ask.Criteria = map[string]string{answerYes: yes, answerNo: no}
	return nil
}

// choiceCriteria reads the options of a choice: labels, or a map from label to description.
func choiceCriteria(options any) (map[string]string, []string, error) {
	criteria := map[string]string{}
	if labels, ok := stringSlice(options); ok {
		for _, label := range labels {
			criteria[label] = label
		}
	} else if m, ok := options.(map[string]any); ok {
		for label, v := range m {
			description, isText := v.(string)
			if !isText {
				return nil, nil, fmt.Errorf("the description of option %q must be text", label)
			}
			if description == "" {
				description = label
			}
			criteria[label] = description
		}
	}
	if len(criteria) < 2 {
		return nil, nil, errors.New("options of a choice must be at least two different labels, or a map of label to description")
	}
	labels := make([]string, 0, len(criteria))
	for label := range criteria {
		if strings.TrimSpace(label) == "" {
			return nil, nil, errors.New("options of a choice must not be empty")
		}
		labels = append(labels, label)
	}
	sort.Strings(labels)
	return criteria, labels, nil
}

// result shapes one answer. A refused, missing or unexpected answer is undecided, so a workflow never
// takes a branch the model did not pick.
func (q *question) result(a llm.Answer) map[string]any {
	answer, probability, ok := q.pick(a)
	out := map[string]any{"decided": ok && probability >= q.minProbability}
	if !ok {
		return out
	}
	out["probability"] = probability
	if q.kind != questionYesNo && len(a.Probabilities) > 0 {
		out["probabilities"] = a.Probabilities
	}
	if out["decided"] == true {
		out["answer"] = answer
	}
	return out
}

// pick returns the most likely answer and its probability.
func (q *question) pick(a llm.Answer) (answer any, probability float64, ok bool) {
	switch q.kind {
	case questionYesNo:
		if a.Yes == nil || *a.Yes < 0 || *a.Yes > 1 {
			return nil, 0, false
		}
		return *a.Yes >= 0.5, math.Max(*a.Yes, 1-*a.Yes), true
	case questionChoice:
		if a.Choice == nil {
			return nil, 0, false
		}
		label, known := matchClass(q.labels, *a.Choice)
		p, given := a.Probabilities[*a.Choice]
		return label, p, known && given
	default:
		if a.Score == nil {
			return nil, 0, false
		}
		step := int(math.Round(*a.Score))
		p, given := a.Probabilities[strconv.Itoa(step)]
		return step, p, given && step >= 0 && step < len(q.labels)
	}
}

func toFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	default:
		return 0, false
	}
}
