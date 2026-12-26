package workflow

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"

	"github.com/open-source-cloud/fuse/internal/packages"
)

// ProblemSeverity says what a problem means for a save.
type ProblemSeverity string

const (
	// SeverityError is a problem that makes a save fail.
	SeverityError ProblemSeverity = "error"
	// SeverityWarning is a problem a save accepts, but the workflow will not run as written.
	SeverityWarning ProblemSeverity = "warning"
)

// Codes of the problems a schema check reports.
const (
	ProblemInvalidJSON       = "invalid_json"
	ProblemWrongType         = "wrong_type"
	ProblemInvalidValue      = "invalid_value"
	ProblemUnknownField      = "unknown_field"
	ProblemDuplicateID       = "duplicate_id"
	ProblemUnknownNode       = "unknown_node"
	ProblemUnknownFunction   = "unknown_function"
	ProblemInputNotAllowed   = "input_not_allowed"
	ProblemInvalidA2A        = "invalid_a2a"
	ProblemInvalidContract   = "invalid_contract"
	ProblemInvalidChat       = "invalid_chat"
	ProblemInvalidQueueing   = "invalid_queueing"
	ProblemInvalidUndo       = "invalid_undo"
	ProblemInvalidMetadata   = "invalid_run_metadata"
	ProblemInvalidGraph      = "invalid_graph"
	ProblemUnreachableNode   = "unreachable_node"
	ProblemInvalidMapping    = "invalid_mapping"
	ProblemUnknownInput      = "unknown_input"
	ProblemInputTypeMismatch = "input_type_mismatch"
	ProblemMissingInput      = "missing_input"
	ProblemUnknownOutput     = "unknown_output"
	ProblemOutputNotReady    = "output_not_ready"
	ProblemConditionIgnored  = "condition_ignored"
	ProblemInvalidCondition  = "invalid_condition"
	ProblemInvalidLoop       = "invalid_loop"
	ProblemInvalidWait       = "invalid_wait"
	ProblemInvalidTrigger    = "invalid_trigger"
	ProblemUnknownSchema     = "unknown_schema"
)

type (
	// SchemaProblem is one thing wrong with a workflow schema, and where it is.
	SchemaProblem struct {
		// Severity is error (a save refuses the schema) or warning (a save accepts it, but it will
		// not run as written)
		Severity ProblemSeverity `json:"severity" swaggertype:"string" enums:"error,warning" example:"warning"`
		// Code names the kind of problem
		Code string `json:"code" example:"unknown_input"`
		// Path is the place in the JSON, empty for the whole document
		Path string `json:"path" example:"edges[0].input[1].mapTo"`
		// Node is the id of the node at Path, if there is one
		Node string `json:"node,omitempty" example:"sum"`
		// Edge is the id of the edge at Path, if there is one
		Edge string `json:"edge,omitempty" example:"start-to-sum"`
		// Message says what is wrong and what happens because of it
		Message string `json:"message"`
	}

	// SchemaLookups is what a schema check asks the engine. A nil lookup skips its checks.
	SchemaLookups struct {
		// Function returns the metadata of a function, or an error when nodes cannot use it.
		Function func(functionID string) (*packages.FunctionMetadata, error)
		// SchemaExists reports whether a workflow schema is saved.
		SchemaExists func(schemaID string) (bool, error)
		// Contracts is the check a save makes of the input, the output and the webhook of a schema.
		// Without it only what needs no data model is checked.
		Contracts func(schema *GraphSchema) error
	}
)

// HasSchemaErrors reports whether a save would refuse the schema these problems belong to.
func HasSchemaErrors(problems []SchemaProblem) bool {
	return slices.ContainsFunc(problems, func(p SchemaProblem) bool { return p.Severity == SeverityError })
}

// CheckSchema checks the JSON of a workflow schema without saving it and returns every problem it
// finds, errors first. schemaID, when set, replaces the id in the JSON, as a save does. The error
// is only for a lookup that failed.
func CheckSchema(schemaID string, raw []byte, lookups SchemaLookups) ([]SchemaProblem, error) {
	c := &schemaChecker{lookups: lookups, reported: map[string]bool{}, before: map[string]map[string]bool{}}
	c.schema = c.decode(raw)
	if c.schema == nil {
		return c.problems, nil
	}
	if schemaID != "" {
		c.schema.ID = schemaID
	}

	c.index()
	c.checkRules()
	c.checkEdgeEnds()
	c.checkFunctions()
	c.checkStaticInputs()
	c.checkUndo()
	c.checkA2A()
	if err := c.checkContracts(); err != nil {
		return nil, err
	}
	c.checkScheduleInput()
	c.checkChat()
	c.checkQueueing()
	c.checkRunMetadata()
	if !HasSchemaErrors(c.problems) {
		// The same call a save makes, so a rule added there is never missed here.
		if _, err := NewGraph(c.schema); err != nil {
			c.fail(ProblemInvalidGraph, "", "%s", err)
		}
	}

	c.checkReachability()
	c.checkMappings()
	c.checkRequiredInputs()
	c.checkUndoInputs()
	c.checkConditions()
	c.checkWaits()
	c.checkLoops()
	c.checkTrigger()
	if err := c.checkSubWorkflows(); err != nil {
		return nil, err
	}

	c.locate()
	slices.SortStableFunc(c.problems, func(a, b SchemaProblem) int {
		return severityRank(a.Severity) - severityRank(b.Severity)
	})
	return c.problems, nil
}

func severityRank(s ProblemSeverity) int {
	if s == SeverityError {
		return 0
	}
	return 1
}

// schemaChecker collects the problems of one schema.
type schemaChecker struct {
	lookups  SchemaLookups
	schema   *GraphSchema
	problems []SchemaProblem
	reported map[string]bool // paths that already have an error

	nodes     map[string]*NodeSchema                // by id
	functions map[string]*packages.FunctionMetadata // by node id, only the ones found
	edges     []checkedEdge                         // edges whose two ends exist
	undos     []checkedEdge                         // edges that carry the input of an undo
	before    map[string]map[string]bool            // answers of mayRunBefore, by node id
}

// checkedEdge is an edge and its place in the JSON.
type checkedEdge struct {
	*EdgeSchema
	path string
}

// fail reports a problem that makes a save fail. A path gets one error: the first says enough.
func (c *schemaChecker) fail(code, path, format string, args ...any) {
	if c.reported[path] {
		return
	}
	c.reported[path] = true
	c.add(SeverityError, code, path, format, args...)
}

// warn reports a problem that a save accepts.
func (c *schemaChecker) warn(code, path, format string, args ...any) {
	if c.reported[path] {
		return
	}
	c.add(SeverityWarning, code, path, format, args...)
}

func (c *schemaChecker) add(severity ProblemSeverity, code, path, format string, args ...any) {
	c.problems = append(c.problems, SchemaProblem{
		Severity: severity, Code: code, Path: path, Message: fmt.Sprintf(format, args...),
	})
}

var problemOwner = regexp.MustCompile(`^(nodes|edges)\[(\d+)\]`)

// locate fills in the node or edge id of each problem from its path.
func (c *schemaChecker) locate() {
	for i := range c.problems {
		p := &c.problems[i]
		owner := problemOwner.FindStringSubmatch(p.Path)
		if owner == nil {
			continue
		}
		at, err := strconv.Atoi(owner[2])
		if err != nil {
			continue
		}
		switch {
		case owner[1] == "nodes" && at < len(c.schema.Nodes) && c.schema.Nodes[at] != nil:
			p.Node = c.schema.Nodes[at].ID
		case owner[1] == "edges" && at < len(c.schema.Edges) && c.schema.Edges[at] != nil:
			p.Edge = c.schema.Edges[at].ID
		}
	}
}
