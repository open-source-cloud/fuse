package resend

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/internal/packages/functions/apikit"
	"github.com/open-source-cloud/fuse/internal/packages/functions/cloud"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	typeString  = apikit.TypeString
	typeInt     = apikit.TypeInt
	typeBool    = apikit.TypeBool
	typeMap     = apikit.TypeMap
	typeList    = apikit.TypeList
	typeStrings = apikit.TypeStrings
	typeAny     = apikit.TypeAny

	inputKey = "apiKey"
)

// ErrCredentialsRequired is returned when a node has no API key
var ErrCredentialsRequired = errors.New("apiKey is required: map it from a credential")

type place int

const (
	inPath  place = iota // fills {name} in the path
	inQuery              // sent in the query string, a list as comma separated text
	inBody               // sent as a field of the JSON body
	inCode               // read by the operation's own code
)

// param is one input of a function and where the API takes it
type param struct {
	workflow.ParameterSchema
	in place
	// as is the name the API uses
	as string
	// convert turns the input into what the API takes. Nil sends it as it is.
	convert func(c *call, v any) (any, error)
}

func path(name, description string) param {
	return param{ParameterSchema: cloud.Param(name, typeString, description, nil), in: inPath}.needed()
}

func query(name, typ, as, description string) param {
	return param{ParameterSchema: cloud.Param(name, typ, description, nil), in: inQuery, as: as}
}

func body(name, typ, as, description string) param {
	return param{ParameterSchema: cloud.Param(name, typ, description, nil), in: inBody, as: as}
}

func code(name, typ, description string) param {
	return param{ParameterSchema: cloud.Param(name, typ, description, nil), in: inCode}
}

// oneOf lists the only values that the API takes.
func (p param) oneOf(values ...string) param {
	p.ParameterSchema = p.OneOf(values...)
	return p
}

func (p param) needed() param {
	p.Required = true
	return p
}

func (p param) with(convert func(c *call, v any) (any, error)) param {
	p.convert = convert
	return p
}

// output is one output of a function. from is its place in the JSON answer.
type output struct {
	workflow.ParameterSchema
	from string
}

func out(name, typ, from, description string) output {
	return output{ParameterSchema: cloud.Param(name, typ, description, nil), from: from}
}

// operation describes one function over one API call. run is for the few that need code.
type operation struct {
	id, method, path string
	params           []param
	outputs          []output
	// once sends the key of the step, on the calls for which Resend takes one
	once bool
	// needsOne makes an update without any change an error here, with a clear text
	needsOne bool
	// payload builds the JSON body. Nil sends the body params.
	payload func(c *call) (any, error)
	// run replaces the single call.
	run func(c *call) (map[string]any, error)
}

// call is one run of a function
type call struct {
	*kit
	ctx  context.Context
	info *workflow.ExecutionInfo
	op   *operation
}

func (c *call) str(name string) string { return c.info.Input.GetStr(name) }

func (k *kit) function(op operation) *workflow.PackagedFunction {
	params := make([]workflow.ParameterSchema, 0, len(op.params)+1)
	for _, p := range op.params {
		params = append(params, p.ParameterSchema)
	}
	key := cloud.Param(inputKey, typeString, "Resend API key. Map it from a credential", nil)
	key.Required = true
	params = append(params, key)
	outputs := make([]workflow.ParameterSchema, 0, len(op.outputs))
	for _, o := range op.outputs {
		outputs = append(outputs, o.ParameterSchema)
	}
	return workflow.NewFunction(op.id, cloud.Metadata(params, outputs), func(info *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
		ctx, cancel := context.WithTimeout(info.Context(), k.timeout)
		defer cancel()
		result, err := (&call{kit: k, ctx: ctx, info: info, op: &op}).do()
		if err != nil {
			return workflow.NewFunctionResultError(err)
		}
		return workflow.NewFunctionResultSuccessWith(result), nil
	})
}

func (c *call) do() (map[string]any, error) {
	if c.str(inputKey) == "" {
		return nil, ErrCredentialsRequired
	}
	for _, p := range c.op.params {
		if p.Required && apikit.IsEmpty(c.info.Input.Get(p.Name)) {
			return nil, fmt.Errorf("%s is required", p.Name)
		}
	}
	if c.op.run != nil {
		return c.op.run(c)
	}
	address, err := apikit.Expand(c.op.path, c.str)
	if err != nil {
		return nil, err
	}
	values, err := c.query()
	if err != nil {
		return nil, err
	}
	payload, err := c.payload()
	if err != nil {
		return nil, err
	}
	r := request{method: c.op.method, path: address, query: values}
	if c.op.once {
		r.key = c.info.StepKey
	}
	answer, err := c.send(r, payload)
	if err != nil {
		return nil, err
	}
	return c.outputsFrom(answer), nil
}

// send makes one call with the API key of the step. A nil payload sends no body.
func (c *call) send(r request, payload any) (any, error) {
	r.apiKey = c.str(inputKey)
	if payload != nil {
		data, err := json.Marshal(payload)
		if err != nil {
			return nil, fmt.Errorf("encode body: %w", err)
		}
		r.body, r.contentType = data, jsonType
	}
	answer, err := c.client.send(c.ctx, r)
	if err != nil {
		return nil, err
	}
	return answer, nil
}

func (c *call) payload() (any, error) {
	if c.op.payload != nil {
		return c.op.payload(c)
	}
	if c.op.method != http.MethodPost && c.op.method != http.MethodPatch {
		return nil, nil
	}
	fields, err := c.fields(c.op.params, c.info.Input.Get)
	if err != nil {
		return nil, err
	}
	if c.op.needsOne && len(fields) == 0 {
		return nil, errors.New("nothing to change: set at least one of the optional inputs")
	}
	return fields, nil
}

// fields returns the body params that are set, under the names the API uses.
func (c *call) fields(params []param, get func(string) any) (map[string]any, error) {
	fields := map[string]any{}
	for _, p := range params {
		if p.in != inBody {
			continue
		}
		value, err := c.value(p, get(p.Name))
		if err != nil {
			return nil, err
		}
		if value != nil {
			fields[p.as] = value
		}
	}
	return fields, nil
}

func (c *call) value(p param, input any) (any, error) {
	value, err := apikit.Value(p.ParameterSchema, input)
	if err != nil || value == nil || p.convert == nil {
		return value, err
	}
	if value, err = p.convert(c, value); err != nil {
		return nil, fmt.Errorf("%s: %w", p.Name, err)
	}
	return value, nil
}

func (c *call) query() (url.Values, error) {
	values := url.Values{}
	for _, p := range c.op.params {
		if p.in != inQuery {
			continue
		}
		raw := c.info.Input.Get(p.Name)
		if text, ok := raw.(string); ok && p.Type == typeStrings && !strings.HasPrefix(text, "[") {
			raw = []any{text}
		}
		value, err := c.value(p, raw)
		if err != nil {
			return nil, err
		}
		if value == nil {
			continue
		}
		if p.Type != typeStrings {
			values.Set(p.as, fmt.Sprint(value))
			continue
		}
		items, err := texts(value)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", p.Name, err)
		}
		if len(items) > 0 {
			values.Set(p.as, strings.Join(items, ","))
		}
	}
	return values, nil
}

func (c *call) outputsFrom(answer any) map[string]any {
	hideSecrets(answer)
	result := make(map[string]any, len(c.op.outputs))
	for _, o := range c.op.outputs {
		if value := apikit.Lookup(answer, o.from); value != nil {
			result[o.Name] = value
		}
	}
	return result
}

// hideSecrets removes the signing secrets that Resend repeats in the answers about webhooks. What a
// step returns is stored with the execution.
func hideSecrets(answer any) {
	switch v := answer.(type) {
	case map[string]any:
		delete(v, "signing_secret")
		for _, item := range v {
			hideSecrets(item)
		}
	case []any:
		for _, item := range v {
			hideSecrets(item)
		}
	}
}

func (c *call) load() ([]byte, error) {
	return c.files.Load(c.ctx, c.str, files.Source{Key: "file", Text: "content", Base64: "contentBase64"})
}

// list is an operation that returns one page.
func list(id, address string, params ...param) operation {
	return operation{
		id: id, method: http.MethodGet, path: address,
		params: append(params,
			query("limit", typeInt, "limit", "How many to return, 1 to 100. Resend's default is 20"),
			query("after", typeString, "after", "Return the page after this id. Map it from next of the page before"),
			query("before", typeString, "before", "Return the page before this id"),
		),
		run: (*call).page,
		outputs: []output{
			out("items", typeList, "data", "The items, with the field names of Resend"),
			out("count", typeInt, "", "How many items this page has"),
			out("hasMore", typeBool, "has_more", "Whether there are more after this page"),
			out("next", typeString, "", "Id to give as after to get the next page. Empty on the last one"),
		},
	}
}

func (c *call) page() (map[string]any, error) {
	address, err := apikit.Expand(c.op.path, c.str)
	if err != nil {
		return nil, err
	}
	values, err := c.query()
	if err != nil {
		return nil, err
	}
	answer, err := c.send(request{method: http.MethodGet, path: address, query: values}, nil)
	if err != nil {
		return nil, err
	}
	hideSecrets(answer)
	items, _ := apikit.Lookup(answer, "data").([]any)
	if items == nil {
		items = []any{}
	}
	more, _ := apikit.Lookup(answer, "has_more").(bool)
	next := ""
	if more && len(items) > 0 {
		next, _ = apikit.Lookup(items[len(items)-1], "id").(string)
	}
	return map[string]any{"items": items, "count": len(items), "hasMore": more, "next": next}, nil
}

func idOutput(what string) output { return out("id", typeString, "id", "Id of the "+what) }

func remove(id, address, what string, params ...param) operation {
	return operation{
		id: id, method: http.MethodDelete, path: address, params: params,
		outputs: []output{idOutput(what), out("deleted", typeBool, "deleted", "Whether it was deleted")},
	}
}

func post(id, address, what string, params ...param) operation {
	return operation{id: id, method: http.MethodPost, path: address, params: params, outputs: []output{idOutput(what)}}
}

func patch(id, address, what string, params ...param) operation {
	return operation{id: id, method: http.MethodPatch, path: address, params: params, outputs: []output{idOutput(what)}, needsOne: true}
}

func get(id, address string, params []param, outputs ...output) operation {
	return operation{id: id, method: http.MethodGet, path: address, params: params, outputs: outputs}
}
