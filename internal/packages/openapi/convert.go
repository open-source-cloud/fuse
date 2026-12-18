// Package openapi turns an OpenAPI 3.x document into a FUSE package: one transport.REST function
// per operation, whose inputs are the operation's parameters, body fields and credentials.
package openapi

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"

	pkgtransport "github.com/open-source-cloud/fuse/pkg/transport"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"go.yaml.in/yaml/v3"
)

const (
	inputBaseURL = "baseUrl"
	inputHeaders = "headers"
	inputTimeout = "timeout"

	maxFlattenDepth = 32
	maxFlattenSteps = 100_000

	// A schema reached by $ref from many operations is expanded once per operation, so a small
	// document can describe a huge package. These caps bound the work and the package size.
	maxOperations = 1_000
	// maxBodyFields is the most body properties turned into separate inputs; a larger body is
	// one "body" input.
	maxBodyFields = 128
	maxInputs     = 50_000
)

var (
	// ErrInvalidDocument is returned when the document is not an OpenAPI 3.x document.
	ErrInvalidDocument = errors.New("openapi: invalid document")
	// ErrNoOperations is returned when no operation of the document could be converted.
	ErrNoOperations = errors.New("openapi: no operation could be converted")

	httpMethods  = []string{"get", "put", "post", "delete", "options", "head", "patch", "trace"}
	nonIDChars   = regexp.MustCompile(`[^A-Za-z0-9_\-]+`)
	nonSlugChars = regexp.MustCompile(`[^a-z0-9]+`)

	errTooComplex    = fmt.Errorf("%w: allOf composition is too deep or too large", ErrInvalidDocument)
	errTooManyOps    = fmt.Errorf("%w: more than %d operations", ErrInvalidDocument, maxOperations)
	errTooManyInputs = fmt.Errorf("%w: more than %d function inputs in total", ErrInvalidDocument, maxInputs)
)

type (
	// Options control a conversion.
	Options struct {
		// PackageID of the generated package. Defaults to a slug of info.title.
		PackageID string
		// BaseURL overrides the document's servers.
		BaseURL string
		// SourceURL is where the document was fetched from; relative server URLs resolve against it.
		SourceURL string
		// Operations keeps only these operation ids (after conversion). Empty keeps all.
		Operations []string
	}

	// Result is a converted package plus the operations that could not be converted.
	Result struct {
		Package *workflow.Package
		Skipped []SkippedOperation
	}

	// SkippedOperation names an operation left out of the package and why.
	SkippedOperation struct {
		Method string `json:"method"`
		Path   string `json:"path"`
		Reason string `json:"reason"`
	}

	document struct {
		root map[string]any

		flattened    map[string]map[string]any
		flattening   map[string]bool
		flattenSteps int
		err          error
	}
)

// Convert parses an OpenAPI 3.0 or 3.1 document (JSON or YAML) and builds the package. It stops
// early with ctx's error when ctx is done.
func Convert(ctx context.Context, raw []byte, opts Options) (*Result, error) {
	var decoded any
	if err := yaml.Unmarshal(raw, &decoded); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidDocument, err)
	}
	root := asMap(normalize(decoded))
	if root == nil {
		return nil, fmt.Errorf("%w: not an object", ErrInvalidDocument)
	}
	version, _ := root["openapi"].(string)
	if !strings.HasPrefix(version, "3.") {
		if _, isSwagger := root["swagger"]; isSwagger {
			return nil, fmt.Errorf("%w: Swagger 2.0 is not supported, convert it to OpenAPI 3 first", ErrInvalidDocument)
		}
		return nil, fmt.Errorf("%w: missing or unsupported \"openapi\" version %q", ErrInvalidDocument, version)
	}
	doc := &document{root: root}

	info := asMap(root["info"])
	packageID := opts.PackageID
	if packageID == "" {
		packageID = slug(asString(info["title"]))
	}
	if packageID == "" {
		return nil, fmt.Errorf("%w: packageId is required when info.title is empty", ErrInvalidDocument)
	}

	baseURL := opts.BaseURL
	if baseURL == "" {
		baseURL = serverURL(root["servers"], opts.SourceURL)
	}

	keep := make(map[string]bool, len(opts.Operations))
	for _, id := range opts.Operations {
		keep[id] = true
	}

	result := &Result{}
	functions := make([]*workflow.PackagedFunction, 0)
	usedIDs := newNameSet()
	operations, inputs := 0, 0
	paths := asMap(root["paths"])
	for _, path := range sortedKeys(paths) {
		item := doc.resolve(paths[path])
		pathBase := baseURL
		if override := serverURL(item["servers"], opts.SourceURL); override != "" && opts.BaseURL == "" {
			pathBase = override
		}
		for _, method := range httpMethods {
			rawOp, ok := item[method]
			if !ok {
				continue
			}
			if operations++; operations > maxOperations {
				return nil, errTooManyOps
			}
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			op := asMap(rawOp)
			fn, err := doc.convertOperation(method, path, item, op, pathBase)
			if doc.err != nil {
				return nil, doc.err
			}
			if fn != nil {
				if inputs += len(fn.Metadata.Input.Parameters); inputs > maxInputs {
					return nil, errTooManyInputs
				}
			}
			if err != nil {
				result.Skipped = append(result.Skipped, SkippedOperation{Method: strings.ToUpper(method), Path: path, Reason: err.Error()})
				continue
			}
			fn.ID = usedIDs.unique(fn.ID)
			if len(keep) > 0 && !keep[fn.ID] {
				continue
			}
			functions = append(functions, fn)
		}
	}
	if len(functions) == 0 {
		return result, ErrNoOperations
	}

	tags := map[string]string{"source": "openapi"}
	if title := asString(info["title"]); title != "" {
		tags["openapi.title"] = title
	}
	if v := asString(info["version"]); v != "" {
		tags["openapi.version"] = v
	}
	pkg := workflow.NewPackage(packageID, functions...)
	pkg.Tags = tags
	result.Package = pkg
	return result, nil
}

func (d *document) convertOperation(method, path string, item, op map[string]any, baseURL string) (*workflow.PackagedFunction, error) {
	if server := serverURL(op["servers"], ""); server != "" {
		baseURL = server
	}

	b := newInputBuilder()
	httpOp := &workflow.HTTPOperation{
		BaseURL: baseURL,
		Method:  strings.ToUpper(method),
		Path:    path,
	}

	params, err := d.parameters(item, op)
	if err != nil {
		return nil, err
	}
	for _, p := range params {
		in := asString(p["in"])
		name := asString(p["name"])
		schema := d.resolve(p["schema"])
		input := b.add(name, in, workflow.ParameterSchema{
			Type:        fuseType(schema),
			Required:    in == workflow.HTTPInPath || asBool(p["required"]),
			Description: describe(asString(p["description"]), schema),
			Default:     schema["default"],
		})
		explode := in == workflow.HTTPInQuery && (p["explode"] == nil || asBool(p["explode"]))
		httpOp.Parameters = append(httpOp.Parameters, workflow.HTTPParameter{Input: input, Name: name, In: in, Explode: explode})
	}

	if rawBody, ok := op["requestBody"]; ok {
		body, err := d.requestBody(d.resolve(rawBody), b)
		if err != nil {
			return nil, err
		}
		httpOp.Body = body
	}

	httpOp.Auth = d.auth(op, b)

	b.addReserved(inputBaseURL, workflow.ParameterSchema{
		Type:        "string",
		Required:    baseURL == "",
		Description: "API base URL; overrides the server from the OpenAPI document",
		Default:     nilIfEmpty(baseURL),
	})
	b.addReserved(inputHeaders, workflow.ParameterSchema{Type: "map", Description: "Extra request headers"})
	b.addReserved(inputTimeout, workflow.ParameterSchema{Type: "int", Description: "Request timeout in seconds", Default: 30})

	id := asString(op["operationId"])
	if id == "" {
		id = method + "-" + strings.Trim(nonIDChars.ReplaceAllString(strings.ReplaceAll(path, "/", "-"), ""), "-")
	}
	id = strings.Trim(nonIDChars.ReplaceAllString(id, "_"), "_")

	fnTags := map[string]string{"method": httpOp.Method, "path": path}
	if summary := asString(op["summary"]); summary != "" {
		fnTags["summary"] = summary
	}
	if asBool(op["deprecated"]) {
		fnTags["deprecated"] = "true"
	}

	fn := workflow.NewFunction(id, workflow.FunctionMetadata{
		Transport: pkgtransport.REST,
		Input: workflow.InputMetadata{
			Parameters: b.params,
			Edges:      workflow.InputEdgeMetadata{Parameters: []workflow.ParameterSchema{}},
		},
		Output: workflow.OutputMetadata{
			Parameters: d.outputParameters(op),
			Edges:      []workflow.OutputEdgeMetadata{},
		},
		HTTP: httpOp,
	}, nil)
	fn.Tags = fnTags
	return fn, nil
}

// parameters merges path-level and operation-level parameters; the operation wins on name+in.
func (d *document) parameters(item, op map[string]any) ([]map[string]any, error) {
	merged := make([]map[string]any, 0)
	index := make(map[string]int)
	for _, list := range []any{item["parameters"], op["parameters"]} {
		for _, raw := range asSlice(list) {
			p := d.resolve(raw)
			if p == nil {
				return nil, fmt.Errorf("unresolvable parameter reference")
			}
			in := asString(p["in"])
			if in != workflow.HTTPInPath && in != workflow.HTTPInQuery && in != workflow.HTTPInHeader && in != workflow.HTTPInCookie {
				return nil, fmt.Errorf("parameter %q has unsupported location %q", asString(p["name"]), in)
			}
			key := in + ":" + asString(p["name"])
			if i, seen := index[key]; seen {
				merged[i] = p
				continue
			}
			index[key] = len(merged)
			merged = append(merged, p)
		}
	}
	return merged, nil
}

func (d *document) requestBody(body map[string]any, b *inputBuilder) (*workflow.HTTPRequestBody, error) {
	content := asMap(body["content"])
	contentType := pickContentType(content)
	if contentType == "" {
		return nil, fmt.Errorf("request body has no content type")
	}
	if strings.HasPrefix(contentType, "multipart/") {
		return nil, fmt.Errorf("request body %s is not supported", contentType)
	}
	required := asBool(body["required"])
	schema := d.flatten(d.resolve(asMap(content[contentType])["schema"]))
	spec := &workflow.HTTPRequestBody{ContentType: contentType}

	props := asMap(schema["properties"])
	structured := contentType == "application/x-www-form-urlencoded" || isJSON(contentType)
	if structured && len(props) > 0 && len(props) <= maxBodyFields && schema["oneOf"] == nil && schema["anyOf"] == nil && !b.collides(sortedKeys(props)) {
		requiredFields := make(map[string]bool)
		for _, r := range asSlice(schema["required"]) {
			requiredFields[asString(r)] = true
		}
		for _, name := range sortedKeys(props) {
			prop := d.resolve(props[name])
			input := b.add(name, "", workflow.ParameterSchema{
				Type:        fuseType(prop),
				Required:    required && requiredFields[name],
				Description: describe(asString(prop["description"]), prop),
				Default:     prop["default"],
			})
			spec.Fields = append(spec.Fields, workflow.HTTPBodyField{Input: input, Name: name})
		}
		return spec, nil
	}

	spec.Input = b.add("body", "request", workflow.ParameterSchema{
		Type:        fuseType(schema),
		Required:    required,
		Description: describe(asString(body["description"]), schema),
	})
	return spec, nil
}

// auth adds one input per security scheme the operation accepts. The input is optional unless
// the operation has exactly one way to authenticate.
func (d *document) auth(op map[string]any, b *inputBuilder) []workflow.HTTPAuth {
	requirements, ok := op["security"]
	if !ok {
		requirements = d.root["security"]
	}
	alternatives := asSlice(requirements)
	schemes := asMap(asMap(d.root["components"])["securitySchemes"])

	seen := make(map[string]bool)
	auths := make([]workflow.HTTPAuth, 0)
	for _, alt := range alternatives {
		names := sortedKeys(asMap(alt))
		for _, name := range names {
			if seen[name] {
				continue
			}
			seen[name] = true
			scheme := d.resolve(schemes[name])
			auth, kind := securityAuth(scheme)
			if kind == "" {
				continue
			}
			auth.Input = b.add(name, "auth", workflow.ParameterSchema{
				Type:     "string",
				Required: len(alternatives) == 1 && len(names) == 1,
				Description: strings.TrimSpace(kind + ". Use a {{credential:ID.FIELD}} reference. " +
					asString(scheme["description"])),
			})
			auths = append(auths, auth)
		}
	}
	return auths
}

func securityAuth(scheme map[string]any) (workflow.HTTPAuth, string) {
	switch asString(scheme["type"]) {
	case "http":
		switch strings.ToLower(asString(scheme["scheme"])) {
		case "bearer":
			return workflow.HTTPAuth{Scheme: workflow.HTTPAuthBearer}, "Bearer token"
		case "basic":
			return workflow.HTTPAuth{Scheme: workflow.HTTPAuthBasic}, "Basic credentials as user:password"
		}
	case "apiKey":
		return workflow.HTTPAuth{
			Scheme: workflow.HTTPAuthAPIKey,
			In:     asString(scheme["in"]),
			Name:   asString(scheme["name"]),
		}, fmt.Sprintf("API key sent in %s %q", asString(scheme["in"]), asString(scheme["name"]))
	case "oauth2", "openIdConnect":
		return workflow.HTTPAuth{Scheme: workflow.HTTPAuthBearer}, "OAuth access token, sent as a bearer token"
	}
	return workflow.HTTPAuth{}, ""
}

func (d *document) outputParameters(op map[string]any) []workflow.ParameterSchema {
	bodyType, bodyDesc := "any", "Response body: parsed JSON, or text"
	responses := asMap(op["responses"])
	for _, code := range []string{"200", "201", "202", "203", "2XX", "default"} {
		resp := d.resolve(responses[code])
		if resp == nil {
			continue
		}
		content := asMap(resp["content"])
		if ct := pickContentType(content); ct != "" {
			schema := d.flatten(d.resolve(asMap(content[ct])["schema"]))
			bodyType = fuseType(schema)
			bodyDesc = describe(asString(resp["description"]), schema)
		}
		break
	}
	return []workflow.ParameterSchema{
		{Name: "status", Type: "int", Required: true, Description: "HTTP status code"},
		{Name: "headers", Type: "map", Required: true, Description: "Response headers"},
		{Name: "body", Type: bodyType, Description: bodyDesc},
		{Name: "truncated", Type: "bool", Description: "Set when the response body was over 10 MB and was cut; body is then raw text"},
	}
}

// resolve follows local $ref pointers (#/...). It returns nil for missing or external refs.
func (d *document) resolve(v any) map[string]any {
	m := asMap(v)
	for range 32 {
		ref, ok := m["$ref"].(string)
		if !ok {
			return m
		}
		if !strings.HasPrefix(ref, "#/") {
			return nil
		}
		var cur any = d.root
		for _, part := range strings.Split(ref[2:], "/") {
			part = strings.ReplaceAll(strings.ReplaceAll(part, "~1", "/"), "~0", "~")
			if unescaped, err := url.PathUnescape(part); err == nil {
				part = unescaped
			}
			cur = asMap(cur)[part]
		}
		m = asMap(cur)
		if m == nil {
			return nil
		}
	}
	return nil
}

// flatten merges allOf members into one object schema, which is how most specs compose bodies.
// The document is untrusted, so a $ref already being flattened is skipped (allOf cycles),
// flattened refs are memoized, and the total work is capped (errTooComplex).
func (d *document) flatten(schema map[string]any) map[string]any {
	if d.flattened == nil {
		d.flattened = make(map[string]map[string]any)
		d.flattening = make(map[string]bool)
	}
	return d.flattenSchema(schema, 0)
}

func (d *document) flattenSchema(schema map[string]any, depth int) map[string]any {
	parts := asSlice(schema["allOf"])
	if len(parts) == 0 || d.err != nil {
		return schema
	}
	d.flattenSteps++
	if depth > maxFlattenDepth || d.flattenSteps > maxFlattenSteps {
		d.err = errTooComplex
		return schema
	}
	merged := map[string]any{"type": "object"}
	for k, v := range schema {
		if k != "allOf" {
			merged[k] = v
		}
	}
	props := map[string]any{}
	required := []any{}
	for _, p := range parts {
		sub := d.flattenPart(p, depth)
		for k, v := range asMap(sub["properties"]) {
			props[k] = v
		}
		required = append(required, asSlice(sub["required"])...)
	}
	for k, v := range asMap(schema["properties"]) {
		props[k] = v
	}
	merged["properties"] = props
	merged["required"] = append(required, asSlice(schema["required"])...)
	return merged
}

func (d *document) flattenPart(part any, depth int) map[string]any {
	ref, isRef := asMap(part)["$ref"].(string)
	if !isRef {
		return d.flattenSchema(asMap(part), depth+1)
	}
	if d.flattening[ref] {
		return nil
	}
	if done, ok := d.flattened[ref]; ok {
		return done
	}
	d.flattening[ref] = true
	sub := d.flattenSchema(d.resolve(part), depth+1)
	delete(d.flattening, ref)
	d.flattened[ref] = sub
	return sub
}

// inputBuilder names function inputs and keeps them unique across parameter locations.
type inputBuilder struct {
	params []workflow.ParameterSchema
	names  *nameSet
}

func newInputBuilder() *inputBuilder {
	names := newNameSet()
	for _, reserved := range []string{inputBaseURL, inputHeaders, inputTimeout} {
		names.used[reserved] = true
	}
	return &inputBuilder{names: names}
}

// add registers an input named after name, prefixed with prefix when the name is taken.
func (b *inputBuilder) add(name, prefix string, schema workflow.ParameterSchema) string {
	input := inputName(name)
	if b.names.used[input] && prefix != "" {
		input = inputName(prefix + "_" + name)
	}
	input = b.names.unique(input)
	schema.Name = input
	b.params = append(b.params, schema)
	return input
}

func (b *inputBuilder) addReserved(name string, schema workflow.ParameterSchema) {
	schema.Name = name
	b.params = append(b.params, schema)
}

func (b *inputBuilder) collides(names []string) bool {
	for _, n := range names {
		if b.names.used[inputName(n)] {
			return true
		}
	}
	return false
}

// inputName keeps names readable but drops dots and spaces, which input mappings treat as paths.
func inputName(name string) string {
	n := strings.Trim(nonIDChars.ReplaceAllString(name, "_"), "_")
	if n == "" {
		return "value"
	}
	return n
}

// nameSet hands out unique names, adding _2, _3, ... to a taken one. It remembers the next
// suffix per name, so many copies of one name cost linear time, not quadratic.
type nameSet struct {
	used map[string]bool
	next map[string]int
}

func newNameSet() *nameSet {
	return &nameSet{used: make(map[string]bool), next: make(map[string]int)}
}

func (s *nameSet) unique(id string) string {
	candidate := id
	if s.used[candidate] {
		i := max(s.next[id], 2)
		for {
			candidate = fmt.Sprintf("%s_%d", id, i)
			i++
			if !s.used[candidate] {
				break
			}
		}
		s.next[id] = i
	}
	s.used[candidate] = true
	return candidate
}

func serverURL(servers any, sourceURL string) string {
	list := asSlice(servers)
	if len(list) == 0 {
		return ""
	}
	server := asMap(list[0])
	raw := asString(server["url"])
	for name, v := range asMap(server["variables"]) {
		raw = strings.ReplaceAll(raw, "{"+name+"}", asString(asMap(v)["default"]))
	}
	if strings.Contains(raw, "://") || sourceURL == "" {
		if strings.Contains(raw, "://") {
			return strings.TrimRight(raw, "/")
		}
		return ""
	}
	src, err := url.Parse(sourceURL)
	if err != nil {
		return ""
	}
	ref, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return strings.TrimRight(src.ResolveReference(ref).String(), "/")
}

func pickContentType(content map[string]any) string {
	keys := sortedKeys(content)
	for _, ct := range keys {
		if isJSON(ct) {
			return ct
		}
	}
	for _, ct := range keys {
		if ct == "application/x-www-form-urlencoded" {
			return ct
		}
	}
	if len(keys) > 0 {
		return keys[0]
	}
	return ""
}

func isJSON(contentType string) bool {
	ct := strings.ToLower(strings.TrimSpace(strings.Split(contentType, ";")[0]))
	return ct == "application/json" || strings.HasSuffix(ct, "+json")
}

// fuseType maps a JSON schema type to the FUSE parameter type names. 3.1 allows a type list.
func fuseType(schema map[string]any) string {
	t := schema["type"]
	if list := asSlice(t); len(list) > 0 {
		t = nil
		for _, item := range list {
			if asString(item) != "null" {
				t = item
				break
			}
		}
	}
	switch asString(t) {
	case "string":
		return "string"
	case "integer":
		return "int"
	case "number":
		return "float64"
	case "boolean":
		return "bool"
	case "array":
		return "[]any"
	case "object":
		return "map[string]any"
	}
	if schema["properties"] != nil {
		return "map[string]any"
	}
	return "any"
}

func describe(description string, schema map[string]any) string {
	desc := strings.TrimSpace(description)
	if desc == "" {
		desc = strings.TrimSpace(asString(schema["description"]))
	}
	if enum := asSlice(schema["enum"]); len(enum) > 0 {
		values := make([]string, len(enum))
		for i, v := range enum {
			values[i] = fmt.Sprint(v)
		}
		desc = strings.TrimSpace(desc + " One of: " + strings.Join(values, ", ") + ".")
	}
	return desc
}

func slug(s string) string {
	return strings.Trim(nonSlugChars.ReplaceAllString(strings.ToLower(s), "-"), "-")
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// normalize turns YAML maps with non-string keys (such as response codes written as 200) into
// map[string]any, so the rest of the converter sees one shape for JSON and YAML.
func normalize(v any) any {
	switch val := v.(type) {
	case map[string]any:
		for k, item := range val {
			val[k] = normalize(item)
		}
		return val
	case map[any]any:
		out := make(map[string]any, len(val))
		for k, item := range val {
			out[fmt.Sprint(k)] = normalize(item)
		}
		return out
	case []any:
		for i, item := range val {
			val[i] = normalize(item)
		}
		return val
	default:
		return v
	}
}

func asMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func asSlice(v any) []any {
	s, _ := v.([]any)
	return s
}

func asString(v any) string {
	s, _ := v.(string)
	return s
}

func asBool(v any) bool {
	b, _ := v.(bool)
	return b
}
