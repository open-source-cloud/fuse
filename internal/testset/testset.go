// Package testset runs the AI steps of a workflow on saved examples and scores the answers
// (ADR-0083). A run happens outside the workflow engine: it writes no execution, and a step with
// effects on the outside world is never called.
package testset

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

const (
	// MaxExamples is how many examples a test set can have.
	MaxExamples = 5000
	// MaxExamplesPerRequest is how many examples one call can save.
	MaxExamplesPerRequest = 500
	// MaxExampleBytes caps the JSON of one example.
	MaxExampleBytes = 1 << 20
	maxChecks       = 20
	maxNameLength   = 200
)

var (
	// ErrInvalid is wrapped by every error that the caller can fix by changing the request.
	ErrInvalid = errors.New("invalid test set request")
	// ErrNotFound is returned when a test set, an example or a run does not exist.
	ErrNotFound = errors.New("not found")
)

var idPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,99}$`)

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))
}

// CheckKind says how an answer is compared with the expected one.
type CheckKind string

const (
	// CheckLabel compares one label, or a list of labels in any order, and counts false positives
	// and false negatives for each label.
	CheckLabel CheckKind = "label"
	// CheckEquals compares any JSON value.
	CheckEquals CheckKind = "equals"
	// CheckNumber compares numbers, allowing a tolerance.
	CheckNumber CheckKind = "number"
	// CheckContains looks for the expected text inside the answer, ignoring case.
	CheckContains CheckKind = "contains"
)

// Check is one thing to compare in each example.
type Check struct {
	// Name identifies the check. An example gives its expected value under this name.
	Name string `json:"name"`
	// Field is where the answer is. In the test of a step it is a path in the step's output, such as
	// output.label. In the test of a workflow it starts with the id of a step, such as sort.output.label.
	Field string    `json:"field"`
	Kind  CheckKind `json:"kind"`
	// Tolerance is the largest difference a number check accepts.
	Tolerance float64 `json:"tolerance,omitempty"`
}

// Mocks holds, by step id, the output a step gives in a test instead of running.
type Mocks map[string]map[string]any

// TestSet is what to test and how to score it. Its examples are saved apart.
type TestSet struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	SchemaID string `json:"schemaId"`
	// Step is the id of the step to test. Empty tests the whole workflow.
	Step   string  `json:"step,omitempty"`
	Checks []Check `json:"checks"`
	// Mocks apply to every example. An example can replace them with its own.
	Mocks     Mocks     `json:"mocks,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
	// MocksHash names the stored mocks.
	MocksHash string `json:"-"`
}

// Validate checks the test set and fills in the name.
func (s *TestSet) Validate() error {
	if !idPattern.MatchString(s.ID) {
		return invalid("the id must have 1 to 100 letters, digits, dots, dashes or underscores")
	}
	if s.Name = strings.TrimSpace(s.Name); s.Name == "" {
		s.Name = s.ID
	}
	if len(s.Name) > maxNameLength {
		return invalid("name is longer than %d bytes", maxNameLength)
	}
	if s.SchemaID == "" {
		return invalid("schemaId is required")
	}
	if len(s.Checks) == 0 || len(s.Checks) > maxChecks {
		return invalid("checks must have 1 to %d entries", maxChecks)
	}
	seen := make(map[string]bool, len(s.Checks))
	for _, c := range s.Checks {
		if err := c.validate(s.Step == ""); err != nil {
			return err
		}
		if seen[c.Name] {
			return invalid("two checks are named %q", c.Name)
		}
		seen[c.Name] = true
	}
	return nil
}

func (c Check) validate(ofWorkflow bool) error {
	if !idPattern.MatchString(c.Name) {
		return invalid("the name of a check must have 1 to 100 letters, digits, dots, dashes or underscores")
	}
	switch c.Kind {
	case CheckLabel, CheckEquals, CheckNumber, CheckContains:
	default:
		return invalid("check %q: kind must be label, equals, number or contains", c.Name)
	}
	if c.Field == "" || len(c.Field) > maxNameLength {
		return invalid("check %q: field is required, up to %d bytes", c.Name, maxNameLength)
	}
	if ofWorkflow && !strings.Contains(c.Field, ".") {
		return invalid("check %q: the field of a workflow test starts with a step id, such as classify.output.label", c.Name)
	}
	if c.Tolerance < 0 || (c.Tolerance > 0 && c.Kind != CheckNumber) {
		return invalid("check %q: tolerance is a positive number, for number checks only", c.Name)
	}
	return nil
}

// locate splits the field into the step that gives the answer and the path in its output.
func (c Check) locate(step string) (stepID, path string) {
	if step != "" {
		return step, c.Field
	}
	stepID, path, _ = strings.Cut(c.Field, ".")
	return stepID, path
}

// Example is one input with the answers a person expects.
type Example struct {
	// ID identifies the example in its set. Without one it is made from the content.
	ID string `json:"id,omitempty"`
	// Input is what the step receives, by input name, or what triggers the workflow.
	Input map[string]any `json:"input"`
	// Expected holds the expected value of each check, by check name. A check without one is not
	// scored for this example. For a label check, null or an empty list expects no label.
	Expected map[string]any `json:"expected"`
	Mocks    Mocks          `json:"mocks,omitempty"`
}

// content is what is stored of an example, and what its hash covers.
type content struct {
	Input    map[string]any `json:"input"`
	Expected map[string]any `json:"expected"`
	Mocks    Mocks          `json:"mocks,omitempty"`
}

// prepare validates the example and returns its stored form.
func (e *Example) prepare(checks []Check) (ref ExampleRef, raw []byte, err error) {
	if e.ID != "" && !idPattern.MatchString(e.ID) {
		return ref, nil, invalid("example %q: the id must have 1 to 100 letters, digits, dots, dashes or underscores", e.ID)
	}
	if len(e.Expected) == 0 {
		return ref, nil, invalid("example %q: expected is required", e.ID)
	}
	byName := make(map[string]Check, len(checks))
	for _, c := range checks {
		byName[c.Name] = c
	}
	for name, value := range e.Expected {
		c, ok := byName[name]
		if !ok {
			return ref, nil, invalid("example %q: expected names %q, which is not a check of this test set", e.ID, name)
		}
		if err := c.validateExpected(value); err != nil {
			return ref, nil, invalid("example %q: check %q: %s", e.ID, name, err)
		}
	}
	if raw, err = json.Marshal(content{Input: e.Input, Expected: e.Expected, Mocks: e.Mocks}); err != nil {
		return ref, nil, invalid("example %q: %s", e.ID, err)
	}
	if len(raw) > MaxExampleBytes {
		return ref, nil, invalid("example %q is larger than %d bytes", e.ID, MaxExampleBytes)
	}
	hash := hashOf(raw)
	if e.ID == "" {
		e.ID = hash[:16]
	}
	return ExampleRef{ID: e.ID, Hash: hash}, raw, nil
}

func (c Check) validateExpected(value any) error {
	switch c.Kind {
	case CheckLabel:
		if _, ok := labelsOf(value); !ok {
			return errors.New("expected a label or a list of labels")
		}
	case CheckNumber:
		if _, ok := numberOf(value); !ok {
			return errors.New("expected a number")
		}
	case CheckContains:
		if text, ok := value.(string); !ok || strings.TrimSpace(text) == "" {
			return errors.New("expected a text that is not empty")
		}
	}
	return nil
}

func hashOf(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// ExampleRef names an example and the version of its content.
type ExampleRef struct {
	ID   string
	Hash string
}

// RunStatus is the state of a test run.
type RunStatus string

const (
	// RunRunning is a run in progress.
	RunRunning RunStatus = "running"
	// RunFinished is a run that went through every example.
	RunFinished RunStatus = "finished"
	// RunFailed is a run that stopped before the end. Its error says why.
	RunFailed RunStatus = "failed"
	// RunCancelled is a run a person stopped.
	RunCancelled RunStatus = "cancelled"
)

// Run is one pass of the examples through the step or workflow.
type Run struct {
	ID            string     `json:"id"`
	TestSetID     string     `json:"testSetId"`
	Name          string     `json:"name"`
	Status        RunStatus  `json:"status"`
	SchemaVersion int        `json:"schemaVersion"`
	Error         string     `json:"error,omitempty"`
	CreatedAt     time.Time  `json:"createdAt"`
	FinishedAt    *time.Time `json:"finishedAt,omitempty"`
	// PlanHash names the stored plan.
	PlanHash string `json:"-"`
}

// Override replaces an input of a step for one run, to try another prompt or model without saving the
// workflow.
type Override struct {
	Step  string `json:"step"`
	Input string `json:"input"`
	Value any    `json:"value"`
}

// ResultStatus is the outcome of one example.
type ResultStatus string

const (
	// ResultPending is an example that has not run yet.
	ResultPending ResultStatus = "pending"
	// ResultPassed is an example whose checks all passed.
	ResultPassed ResultStatus = "passed"
	// ResultFailed is an example with a wrong answer.
	ResultFailed ResultStatus = "failed"
	// ResultError is an example that gave no answer to compare.
	ResultError ResultStatus = "error"
)

// Result is what one example gave in a run.
type Result struct {
	Position         int
	Example          ExampleRef
	Status           ResultStatus
	Error            string
	PromptTokens     int
	CompletionTokens int
	// CostNanoUSD is the cost the provider reported, in billionths of a dollar. Nil when it is unknown.
	CostNanoUSD *int64
	Duration    time.Duration
	// DetailHash names the stored answers.
	DetailHash string
	Scores     []Score
}

// Score is the outcome of one check on one example. Expected and Actual are only set for label checks.
type Score struct {
	Check    string
	Passed   bool
	Expected []string
	Actual   []string
}

// Store keeps test sets, runs and scores. The content of examples, plans and answers is in the object
// store.
type Store interface {
	// SaveSet creates or replaces a test set and its checks. The examples stay.
	SaveSet(s *TestSet) error
	FindSet(id string) (*TestSet, error)
	ListSets() ([]*TestSet, error)
	// DeleteSet deletes a test set with its examples and runs.
	DeleteSet(id string) error

	// SaveExamples adds examples or replaces the ones with the same id.
	SaveExamples(setID string, examples []ExampleRef) error
	// ListExamples returns the examples in the order they were added.
	ListExamples(setID string) ([]ExampleRef, error)
	DeleteExample(setID, exampleID string) error

	// CreateRun stores a run, with a pending result for each example.
	CreateRun(r *Run, examples []ExampleRef) error
	FindRun(id string) (*Run, error)
	// ListRuns returns the runs of a test set, newest first.
	ListRuns(setID string) ([]*Run, error)
	// ClaimRun makes owner the one that executes the run. It returns false when the run has ended, or
	// when another owner gave a sign of life after staleBefore.
	ClaimRun(runID, owner string, now, staleBefore time.Time) (bool, error)
	// Heartbeat is the owner's sign of life. It returns false when the run is no longer the owner's.
	Heartbeat(runID, owner string, now time.Time) (bool, error)
	// ReleaseRun lets another owner claim the run at once.
	ReleaseRun(runID, owner string) error
	// UnownedRuns returns the running runs without a sign of life after staleBefore.
	UnownedRuns(staleBefore time.Time) ([]string, error)
	// FinishRun ends a run of the owner. It returns false when the run is no longer the owner's.
	FinishRun(runID, owner string, status RunStatus, message string, at time.Time) (bool, error)
	// CancelRun ends a run whoever owns it. It returns false when the run had already ended.
	CancelRun(runID string, at time.Time) (bool, error)

	// SaveResult stores the outcome of a pending example. It returns false, changing nothing, when the
	// example already has one.
	SaveResult(runID string, r *Result) (bool, error)
	// ListResults returns every result of a run in order, with its scores.
	ListResults(runID string) ([]*Result, error)
}
