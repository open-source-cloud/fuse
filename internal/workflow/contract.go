package workflow

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"

	"github.com/open-source-cloud/fuse/pkg/store"
)

// RespondFunctionID is the function whose output is the reply to whoever waits for the workflow.
const RespondFunctionID = "system/respond"

// HTTPRequestKey is where the trigger input has the headers and the query of a webhook request.
const HTTPRequestKey = "httpRequest"

// ErrInvalidContract is returned when the input, output or webhook of a schema cannot be served.
var ErrInvalidContract = errors.New("invalid workflow contract")

// DataContract says what a piece of data must look like: a saved data model (ADR-0060) or a JSON
// Schema written in place.
type DataContract struct {
	// Model is the reference of a data model, such as "order" (its latest version) or "order@2".
	Model string `json:"model,omitempty" example:"order@2"`
	// Schema is a JSON Schema, used instead of Model.
	Schema json.RawMessage `json:"schema,omitempty" swaggertype:"object"`
	// Strict refuses fields the schema does not list, at every level. It is on unless set to false.
	// Wrong types are always refused.
	Strict *bool `json:"strict,omitempty"`
}

// IsStrict reports whether unknown fields are refused.
func (c *DataContract) IsStrict() bool { return c.Strict == nil || *c.Strict }

func (c *DataContract) clone() *DataContract {
	if c == nil {
		return nil
	}
	clone := *c
	clone.Schema = append(json.RawMessage(nil), c.Schema...)
	if c.Strict != nil {
		strict := *c.Strict
		clone.Strict = &strict
	}
	return &clone
}

// OutputContract says what the result of a workflow is and what it must look like.
type OutputContract struct {
	DataContract
	// Value is where the result is, as in a flow mapping: "node" or "node.field". Empty means the
	// body of a system/respond node, or the output of the nodes with nothing after them.
	Value string `json:"value,omitempty" example:"total.order"`
}

func (c *OutputContract) clone() *OutputContract {
	if c == nil {
		return nil
	}
	return &OutputContract{DataContract: *c.DataContract.clone(), Value: c.Value}
}

// Declared reports whether the contract has a schema to check against. An output may only have a Value.
func (c *DataContract) Declared() bool { return c != nil && (c.Model != "" || len(c.Schema) > 0) }

// Response is what a system/respond node answers with.
type Response struct {
	Status  int
	Headers map[string]string
	Body    any
	HasBody bool
}

// Failed reports whether the reply says that something went wrong, so its body is not the result.
func (r *Response) Failed() bool { return r.Status >= 400 }

// ResponseFrom reads the output of a system/respond node.
func ResponseFrom(output map[string]any) *Response {
	r := &Response{Status: 200, Headers: map[string]string{}}
	switch status := output["status"].(type) {
	case int:
		r.Status = status
	case int64:
		r.Status = int(status)
	case float64:
		r.Status = int(status)
	}
	switch headers := output["headers"].(type) {
	case map[string]string:
		r.Headers = headers
	case map[string]any:
		for name, value := range headers {
			r.Headers[name] = fmt.Sprint(value)
		}
	}
	r.Body, r.HasBody = output["body"]
	return r
}

// HasRespondNode reports whether the schema has a system/respond node.
func (f *GraphSchema) HasRespondNode() bool {
	for _, node := range f.Nodes {
		if node != nil && node.Function == RespondFunctionID {
			return true
		}
	}
	return false
}

// Response returns what a system/respond node answered, given the outputs of an execution, or nil
// when none ran.
func (f *GraphSchema) Response(outputs map[string]any) *Response {
	for _, node := range f.Nodes {
		if node.Function != RespondFunctionID {
			continue
		}
		// A node that failed has an error instead of a status.
		if output, _ := outputs[node.ID].(map[string]any); output["status"] != nil {
			return ResponseFrom(output)
		}
	}
	return nil
}

// Result returns the result of an execution that finished, given the outputs of its nodes: the value
// the output contract names, the body of a system/respond node, or the output of the last nodes. When
// several branches ended the workflow, it is an object with each output under the id of its node.
func (f *GraphSchema) Result(outputs map[string]any) any {
	if f.Output != nil && f.Output.Value != "" {
		values := store.New()
		for node, output := range outputs {
			values.Set(node, output)
		}
		return values.Get(f.Output.Value)
	}
	if response := f.Response(outputs); response != nil {
		return response.Body
	}
	last := f.lastOutputs(outputs)
	if len(last) == 1 {
		for _, output := range last {
			return output
		}
	}
	if len(last) == 0 {
		return nil
	}
	return last
}

// AnsweredFailure reports whether the workflow answered with an error status, such as a 404. That
// body is not the result, so the output contract is not about it.
func (f *GraphSchema) AnsweredFailure(outputs map[string]any) bool {
	if f.Output != nil && f.Output.Value != "" {
		return false
	}
	response := f.Response(outputs)
	return response != nil && response.Failed()
}

// lastOutputs returns the outputs of the nodes that ran and had nothing after them. A node that
// failed and was handled by an error edge is not one of them.
func (f *GraphSchema) lastOutputs(outputs map[string]any) map[string]any {
	continued := make(map[string]bool, len(f.Edges))
	for _, edge := range f.Edges {
		if _, handled := outputs[edge.To]; !edge.OnError || handled {
			continued[edge.From] = true
		}
	}
	last := make(map[string]any)
	for _, node := range f.Nodes {
		if output, ran := outputs[node.ID]; ran && output != nil && !continued[node.ID] {
			last[node.ID] = output
		}
	}
	return last
}

// ContractInput returns the part of a trigger input that the input contract is about, without what
// the engine adds: the request of a webhook, and the mark of a failure notice.
func (f *GraphSchema) ContractInput(input map[string]any) map[string]any {
	own := make(map[string]any, len(input))
	maps.Copy(own, input)
	delete(own, FailureNoticeInputKey)
	if webhook := f.webhook(); webhook != nil && webhook.Request != nil {
		delete(own, HTTPRequestKey)
	}
	return own
}

func (f *GraphSchema) webhook() *WebhookConfig {
	if f.TriggerConfig == nil || f.TriggerConfig.Type != TriggerWebhook {
		return nil
	}
	return f.TriggerConfig.Webhook
}

// CheckContract refuses an input, output or webhook block that cannot work, so the mistake shows when
// the schema is saved. The JSON Schemas themselves are checked where the data models are known.
func (f *GraphSchema) CheckContract() error {
	if f.Input != nil {
		if err := f.Input.check("input"); err != nil {
			return err
		}
	}
	if f.Output != nil {
		if err := f.checkOutput(); err != nil {
			return err
		}
	}
	if webhook := f.webhook(); webhook != nil {
		return webhook.checkAPI(f.Input != nil)
	}
	return nil
}

func (f *GraphSchema) checkOutput() error {
	if !f.Output.Declared() && f.Output.Value == "" {
		return fmt.Errorf("%w: output needs a value, a model or a schema", ErrInvalidContract)
	}
	if f.Output.Declared() {
		if err := f.Output.check("output"); err != nil {
			return err
		}
	}
	if f.Output.Value == "" {
		return nil
	}
	id, _, _ := strings.Cut(f.Output.Value, ".")
	for _, node := range f.Nodes {
		if node != nil && node.ID == id {
			return nil
		}
	}
	return fmt.Errorf("%w: output.value names node %q, which does not exist", ErrInvalidContract, id)
}

func (c *DataContract) check(name string) error {
	if (c.Model != "") == (len(c.Schema) > 0) {
		return fmt.Errorf("%w: %s needs either a model or a schema", ErrInvalidContract, name)
	}
	return nil
}
