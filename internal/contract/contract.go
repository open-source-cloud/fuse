// Package contract checks what goes into a workflow and what comes out of it against the types its
// schema declares (ADR-0082).
package contract

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/open-source-cloud/fuse/internal/datamodel"
	"github.com/open-source-cloud/fuse/internal/workflow"
)

// inlineID names a schema written in place. No saved model can have it, so it cannot hide one.
const inlineID = "_inline"

// ErrUnavailable is returned when a data model could not be read, which says nothing about the data.
// A later attempt may work.
var ErrUnavailable = errors.New("the data model could not be read")

// Checker checks data against the contracts of workflow schemas.
type Checker struct {
	models *datamodel.Registry
}

// NewChecker returns a Checker that finds data models in the registry.
func NewChecker(models *datamodel.Registry) *Checker {
	return &Checker{models: models}
}

// Load prepares the schema of a contract.
func (c *Checker) Load(contract *workflow.DataContract) (*datamodel.Compiled, error) {
	model := &datamodel.Model{ID: inlineID, Schema: contract.Schema}
	if contract.Model != "" {
		saved, err := c.models.Load(contract.Model)
		if err != nil {
			return nil, err
		}
		if !contract.IsStrict() {
			return saved, nil
		}
		model = saved.Model
	}
	if contract.IsStrict() {
		return c.models.CompileStrict(model)
	}
	return c.models.Compile(model)
}

// CheckSchema refuses a workflow schema whose contracts cannot be used, so the mistake shows when it
// is saved.
func (c *Checker) CheckSchema(schema *workflow.GraphSchema) error {
	if err := schema.CheckContract(); err != nil {
		return err
	}
	type named struct {
		name       string
		contract   *workflow.DataContract
		objectOnly bool
	}
	contracts := []named{{"input", schema.Input, true}}
	if schema.Output != nil {
		contracts = append(contracts, named{"output", &schema.Output.DataContract, false})
	}
	if request := requestOf(schema); request != nil {
		contracts = append(contracts, named{"webhook request.query", request.Query, true})
		if request.Headers != nil {
			contracts = append(contracts, named{"webhook request.headers", &request.Headers.DataContract, true})
		}
	}
	for _, n := range contracts {
		if !n.contract.Declared() {
			continue
		}
		compiled, err := c.Load(n.contract)
		if isAuthorError(err) {
			return fmt.Errorf("%w: %s: %w", workflow.ErrInvalidContract, n.name, err)
		}
		if err != nil {
			return err
		}
		if n.objectOnly && !compiled.IsObject() {
			return fmt.Errorf(`%w: %s must describe an object: give its schema "type": "object"`, workflow.ErrInvalidContract, n.name)
		}
	}
	return nil
}

// isAuthorError tells a wrong schema from a store that does not answer.
func isAuthorError(err error) bool {
	return errors.Is(err, datamodel.ErrInvalidSchema) || errors.Is(err, datamodel.ErrInvalidReference) || errors.Is(err, datamodel.ErrNotFound)
}

func requestOf(schema *workflow.GraphSchema) *workflow.WebhookRequest {
	if schema.TriggerConfig == nil || schema.TriggerConfig.Webhook == nil {
		return nil
	}
	return schema.TriggerConfig.Webhook.Request
}

// Input checks the trigger input of a workflow. The error is datamodel.Problems when the input is at
// fault, and ErrUnavailable when a data model cannot be read now.
func (c *Checker) Input(schema *workflow.GraphSchema, input map[string]any) error {
	if !schema.Input.Declared() {
		return nil
	}
	own := schema.ContractInput(input)
	if own == nil {
		own = map[string]any{}
	}
	return c.check(schema.Input, own)
}

// Output checks the result of a workflow, or the body of a reply sent before it ended.
func (c *Checker) Output(schema *workflow.GraphSchema, result any) error {
	if schema.Output == nil || !schema.Output.Declared() {
		return nil
	}
	return c.check(&schema.Output.DataContract, result)
}

func (c *Checker) check(contract *workflow.DataContract, value any) error {
	compiled, err := c.Load(contract)
	if err != nil && !isAuthorError(err) {
		return fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	if err != nil {
		return err
	}
	plain, err := datamodel.Plain(value)
	if err != nil {
		return err
	}
	return asError(compiled.Check(plain))
}

func asError(problems datamodel.Problems) error {
	if len(problems) == 0 {
		return nil
	}
	return problems
}

// Query reads the query parameters of a request as the types the webhook declares. Without a
// declaration they are all text. A parameter that may carry a credential is left out.
func (c *Checker) Query(request *workflow.WebhookRequest, query map[string][]string) (map[string]any, error) {
	return c.text(request.Query, withoutCredentials(query))
}

// Headers picks the headers of a request that the webhook passes on, under lower case names.
func (c *Checker) Headers(request *workflow.WebhookRequest, header http.Header) (map[string]any, error) {
	if request.Headers == nil {
		return map[string]any{}, nil
	}
	picked := make(map[string][]string, len(request.Headers.Names))
	for _, name := range request.Headers.Names {
		if values := header.Values(name); len(values) > 0 && !workflow.IsSensitiveName(name) {
			picked[strings.ToLower(name)] = []string{strings.Join(values, ", ")}
		}
	}
	return c.text(&request.Headers.DataContract, picked)
}

func withoutCredentials(query map[string][]string) map[string][]string {
	kept := make(map[string][]string, len(query))
	for name, values := range query {
		if !workflow.IsSensitiveName(name) {
			kept[name] = slices.Clone(values)
		}
	}
	return kept
}

func (c *Checker) text(contract *workflow.DataContract, values map[string][]string) (map[string]any, error) {
	if !contract.Declared() {
		plain := make(map[string]any, len(values))
		for name, texts := range values {
			if len(texts) == 1 {
				plain[name] = texts[0]
				continue
			}
			list := make([]any, len(texts))
			for i, text := range texts {
				list[i] = text
			}
			plain[name] = list
		}
		return plain, nil
	}
	compiled, err := c.Load(contract)
	if err != nil {
		return nil, err
	}
	read := compiled.FromText(values)
	return read, asError(compiled.Check(read))
}
