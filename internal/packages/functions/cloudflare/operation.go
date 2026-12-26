package cloudflare

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/internal/packages/functions/apikit"
	"github.com/open-source-cloud/fuse/internal/packages/functions/cloud"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	inputAccount = "accountId"
	inputToken   = "apiToken"
	inputFile    = "file"
	maxInline    = 1 << 20

	typeString  = apikit.TypeString
	typeInt     = apikit.TypeInt
	typeFloat   = apikit.TypeFloat
	typeBool    = apikit.TypeBool
	typeMap     = apikit.TypeMap
	typeList    = apikit.TypeList
	typeStrings = apikit.TypeStrings
	typeAny     = apikit.TypeAny
)

var (
	// ErrCredentialsRequired is returned when a node has no API token
	ErrCredentialsRequired = errors.New("apiToken is required: map it from a credential")
	// ErrInvalidID is returned for an id that would change the address of a call
	ErrInvalidID = apikit.ErrInvalidID

	hostLabel = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,62}$`)
)

type place int

const (
	inPath  place = iota // fills {name} in the path
	inQuery              // sent in the query string
	inBody               // sent as a field of the JSON body
	inCode               // read by the operation's own code
)

// param is one input of a function and where the API takes it
type param struct {
	workflow.ParameterSchema
	in place
	// as is the name the API uses
	as string
}

func pathParam(name, description string) param {
	p := param{ParameterSchema: cloud.Param(name, typeString, description, nil), in: inPath}
	p.Required = true
	return p
}

func queryParam(name, typ, as, description string) param {
	return param{ParameterSchema: cloud.Param(name, typ, description, nil), in: inQuery, as: as}
}

func bodyParam(name, typ, as, description string) param {
	return param{ParameterSchema: cloud.Param(name, typ, description, nil), in: inBody, as: as}
}

func codeParam(name, typ, description string) param {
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

// output is one output of a function. from is its place in the JSON answer, as in "result.0.meta".
type output struct {
	workflow.ParameterSchema
	from string
}

func out(name, typ, from, description string) output {
	return output{ParameterSchema: cloud.Param(name, typ, description, nil), from: from}
}

type payload struct {
	data        []byte
	contentType string
}

// operation describes one function over one API call. Most need only the fields; payload and
// result are for the ones whose body or answer is not plain JSON.
type operation struct {
	id, method, path string
	params           []param
	outputs          []output
	// base returns the address the path is added to. Nil means Cloudflare's API.
	base func(c *call) (string, error)
	// prepare replaces method, address, query and body, for a function that takes them as inputs.
	prepare func(c *call, r *request) error
	// payload builds the body. Nil sends the body params as JSON.
	payload func(c *call) (payload, error)
	// result reads the answer. Nil takes each output from its place in the JSON.
	result func(c *call, r *response) (map[string]any, error)
	// recover may turn a failed call into an output. It returns the error to keep it.
	recover func(err *APIError) (map[string]any, error)
	// binary marks an answer that is a file: it adds the file input and the content outputs.
	binary bool
	// limit caps the answer. Nil means maxJSON.
	limit func(c *call) int64
	// noToken is for services that take another credential.
	noToken bool
}

// call is one run of a function
type call struct {
	ctx    context.Context
	input  *workflow.FunctionInput
	files  *files.Store
	client *http.Client
	op     *operation
}

func (c *call) str(name string) string { return c.input.GetStr(name) }

func (k *kit) function(op operation) *workflow.PackagedFunction {
	if op.binary {
		op.params = append(op.params, codeParam(inputFile, typeString, "Object store key to save the content to. When empty it is returned inline (up to 1 MiB)"))
		op.outputs = append(op.outputs, contentOutputs()...)
		op.limit = (*call).contentLimit
		if op.result == nil {
			op.result = (*call).content
		}
	}
	params := make([]workflow.ParameterSchema, 0, len(op.params)+2)
	for _, p := range op.params {
		params = append(params, p.ParameterSchema)
	}
	if !op.noToken {
		if strings.Contains(op.path, "{"+inputAccount+"}") {
			params = append(params, accountParam())
		}
		params = append(params, tokenParam())
	}
	outputs := make([]workflow.ParameterSchema, 0, len(op.outputs))
	for _, o := range op.outputs {
		outputs = append(outputs, o.ParameterSchema)
	}
	return workflow.NewFunction(op.id, cloud.Metadata(params, outputs), func(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
		ctx, cancel := context.WithTimeout(execInfo.Context(), k.timeout)
		defer cancel()
		result, err := (&call{ctx: ctx, input: execInfo.Input, files: k.files, client: k.client, op: &op}).run()
		if err != nil {
			return workflow.NewFunctionResultError(err)
		}
		return workflow.NewFunctionResultSuccessWith(result), nil
	})
}

func accountParam() workflow.ParameterSchema {
	p := cloud.Param(inputAccount, typeString, "Cloudflare account id", nil)
	p.Required = true
	return p
}

func tokenParam() workflow.ParameterSchema {
	p := cloud.Param(inputToken, typeString, "Cloudflare API token. Map it from a credential", nil)
	p.Required = true
	return p
}

func contentOutputs() []output {
	return []output{
		out("file", typeString, "", "Object store key the content was saved to"),
		out("content", typeString, "", "The content as text, when no file was given and it is UTF-8"),
		out("contentBase64", typeString, "", "The content as base64, when no file was given and it is binary"),
		out("contentType", typeString, "", "Content type"),
		out("size", typeInt, "", "Size in bytes"),
	}
}

func (c *call) run() (map[string]any, error) {
	r, err := c.request()
	if err != nil {
		return nil, err
	}
	resp, err := send(c.ctx, c.client, r)
	if errors.Is(err, ErrResponseTooLarge) && c.op.binary && c.str(inputFile) == "" {
		return nil, cloud.ErrTooLargeInline
	}
	var failed *APIError
	if errors.As(err, &failed) && c.op.recover != nil {
		return c.op.recover(failed)
	}
	if err != nil {
		return nil, err
	}
	if c.op.result != nil {
		return c.op.result(c, resp)
	}
	answer, err := resp.decode()
	if err != nil {
		return nil, err
	}
	return c.outputsFrom(answer), nil
}

func (c *call) outputsFrom(answer any) map[string]any {
	result := make(map[string]any, len(c.op.outputs))
	for _, o := range c.op.outputs {
		if value := apikit.Lookup(answer, o.from); value != nil {
			result[o.Name] = value
		}
	}
	return result
}

func (c *call) request() (request, error) {
	r := request{method: c.op.method}
	if !c.op.noToken {
		if r.token = c.str(inputToken); r.token == "" {
			return request{}, ErrCredentialsRequired
		}
	}
	for _, p := range c.op.params {
		if p.Required && apikit.IsEmpty(c.input.Get(p.Name)) {
			return request{}, fmt.Errorf("%s is required", p.Name)
		}
	}
	if c.op.limit != nil {
		r.limit = c.op.limit(c)
	}
	if c.op.prepare != nil {
		err := c.op.prepare(c, &r)
		return r, err
	}
	base := apiBase
	if c.op.base != nil {
		var err error
		if base, err = c.op.base(c); err != nil {
			return request{}, err
		}
	}
	path, err := apikit.Expand(c.op.path, c.str)
	if err != nil {
		return request{}, err
	}
	r.url = base + path
	if r.query, err = c.query(); err != nil {
		return request{}, err
	}
	body, err := c.body()
	if err != nil {
		return request{}, err
	}
	r.body, r.contentType = body.data, body.contentType
	return r, nil
}

func (c *call) query() (url.Values, error) {
	query := url.Values{}
	for _, p := range c.op.params {
		if p.in != inQuery {
			continue
		}
		value, err := c.value(p.ParameterSchema)
		if err != nil {
			return nil, err
		}
		if !apikit.IsEmpty(value) {
			query.Set(p.as, fmt.Sprint(value))
		}
	}
	return query, nil
}

func (c *call) body() (payload, error) {
	if c.op.payload != nil {
		return c.op.payload(c)
	}
	fields, err := c.bodyFields()
	if err != nil {
		return payload{}, err
	}
	if len(fields) == 0 && (c.op.method == http.MethodGet || c.op.method == http.MethodDelete) {
		return payload{}, nil
	}
	return jsonPayload(fields)
}

// bodyFields returns the body params that are set, under the names the API uses.
func (c *call) bodyFields() (map[string]any, error) {
	fields := map[string]any{}
	for _, p := range c.op.params {
		if p.in != inBody {
			continue
		}
		value, err := c.value(p.ParameterSchema)
		if err != nil {
			return nil, err
		}
		if !apikit.IsEmpty(value) {
			fields[p.as] = value
		}
	}
	return fields, nil
}

func jsonPayload(v any) (payload, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return payload{}, fmt.Errorf("encode body: %w", err)
	}
	return payload{data: data, contentType: jsonType}, nil
}

func (c *call) value(p workflow.ParameterSchema) (any, error) {
	return apikit.Value(p, c.input.Get(p.Name))
}

func (c *call) object(name string) (map[string]any, error) {
	v, err := c.value(cloud.Param(name, typeMap, "", nil))
	if err != nil || v == nil {
		return nil, err
	}
	object, ok := v.(map[string]any)
	if !ok {
		object = map[string]any{}
		for key, text := range c.input.GetMapStr(name) {
			object[key] = text
		}
	}
	return object, nil
}

func (c *call) list(name string) ([]any, error) {
	v, err := c.value(cloud.Param(name, typeList, "", nil))
	if err != nil || v == nil {
		return nil, err
	}
	return apikit.List(v)
}

func (c *call) contentLimit() int64 {
	if c.str(inputFile) == "" {
		return maxInline
	}
	return c.files.MaxSize()
}

// content returns a file answer: saved under the file key, or inline.
func (c *call) content(r *response) (map[string]any, error) {
	return c.deliver(r.body, r.contentType)
}

func (c *call) deliver(data []byte, contentType string) (map[string]any, error) {
	result := map[string]any{"contentType": contentType, "size": len(data)}
	key := c.str(inputFile)
	switch {
	case key != "":
		saved, err := c.files.Put(c.ctx, key, data)
		if err != nil {
			return nil, err
		}
		result["file"] = saved
	case len(data) > maxInline:
		return nil, cloud.ErrTooLargeInline
	case utf8.Valid(data):
		result["content"] = string(data)
	default:
		result["contentBase64"] = base64.StdEncoding.EncodeToString(data)
	}
	return result, nil
}

// upload are the inputs of a function that sends a file
func upload() []param {
	return []param{
		codeParam(inputFile, typeString, "Object store key of the data to send"),
		codeParam("content", typeString, "Inline text to send, used when file is not set"),
		codeParam("contentBase64", typeString, "Inline base64 to send, used when file and content are not set"),
	}
}

func (c *call) load() ([]byte, error) {
	return c.files.Load(c.ctx, c.input.GetStr, files.Source{Key: inputFile, Text: "content", Base64: "contentBase64"})
}
