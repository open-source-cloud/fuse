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

	"github.com/open-source-cloud/fuse/internal/packages/transport"
	pkgtransport "github.com/open-source-cloud/fuse/pkg/transport"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	inputBaseURL = "baseUrl"
	inputHeaders = "headers"
	inputTimeout = "timeout"

	maxFlattenDepth = 32

	// maxOperations and maxInputs keep a package usable in an editor; the work and output
	// budgets in budget.go bound the cost of reaching them.
	maxOperations = 1_000
	// maxBodyFields is the most body properties turned into separate inputs; a larger body is
	// one "body" input.
	maxBodyFields = 128
	maxInputs     = 50_000

	// Rough serialized size of what every function carries besides its own names and texts
	// (reserved inputs, output parameters, tags), and of one input's fixed fields.
	functionOverheadBytes = 1280
	inputOverheadBytes    = 160
)

var (
	// ErrInvalidDocument is returned when the document is not an OpenAPI 3.x document, or is
	// too large or complex to convert.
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
		*budget
		root map[string]any

		refs       map[string]map[string]any
		flattened  map[string]map[string]any
		flattening map[string]bool
	}
)

// Convert parses an OpenAPI 3.0 or 3.1 document (JSON or YAML) and builds the package. Its work
// and the size of the package are bounded whatever the document (ErrInvalidDocument past the
// budget), and it stops early with ctx's error when ctx is done.
func Convert(ctx context.Context, raw []byte, opts Options) (*Result, error) {
	decoded, err := decodeDocument(raw)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidDocument, err)
	}
	root := asMap(decoded)
	if root == nil {
		return nil, fmt.Errorf("%w: not an object", ErrInvalidDocument)
	}
	version, _ := root["openapi"].(string)
	if !strings.HasPrefix(version, "3.") {
		if _, isSwagger := root["swagger"]; isSwagger {
			return nil, fmt.Errorf("%w: Swagger 2.0 is not supported, convert it to OpenAPI 3 first", ErrInvalidDocument)
		}
		return nil, fmt.Errorf("%w: missing or unsupported \"openapi\" version %q", ErrInvalidDocument, clip(version, maxReasonNameBytes))
	}
	doc := &document{
		budget:     &budget{ctx: ctx},
		root:       root,
		refs:       make(map[string]map[string]any),
		flattened:  make(map[string]map[string]any),
		flattening: make(map[string]bool),
	}

	info := asMap(root["info"])
	packageID := opts.PackageID
	if packageID == "" {
		packageID = slug(clip(asString(info["title"]), maxReasonNameBytes))
	}
	if packageID == "" {
		return nil, fmt.Errorf("%w: packageId is required when info.title is empty", ErrInvalidDocument)
	}

	baseURL := opts.BaseURL
	if baseURL == "" {
		baseURL = doc.serverURL(root["servers"], opts.SourceURL)
	}

	keep := make(map[string]bool, len(opts.Operations))
	for _, id := range opts.Operations {
		keep[id] = true
	}

	result := &Result{}
	functions, err := doc.convertPaths(asMap(root["paths"]), baseURL, opts, keep, result)
	if err != nil {
		return nil, err
	}
	if len(functions) == 0 {
		return result, ErrNoOperations
	}

	tags := map[string]string{"source": "openapi"}
	if title := asString(info["title"]); title != "" {
		tags["openapi.title"] = clip(title, maxDescriptionBytes)
	}
	if v := asString(info["version"]); v != "" {
		tags["openapi.version"] = clip(v, maxReasonNameBytes)
	}
	pkg := workflow.NewPackage(packageID, functions...)
	pkg.Tags = tags
	result.Package = pkg
	return result, nil
}

func (d *document) convertPaths(paths map[string]any, baseURL string, opts Options, keep map[string]bool, result *Result) ([]*workflow.PackagedFunction, error) {
	functions := make([]*workflow.PackagedFunction, 0)
	usedIDs := newNameSet()
	operations, inputs := 0, 0
	if !d.charge(len(paths)) {
		return nil, d.err
	}
	for _, path := range sortedKeys(paths) {
		if !d.checkCtx() || !d.charge(1) {
			return nil, d.err
		}
		item := d.resolve(paths[path])
		pathBase := baseURL
		if override := d.serverURL(item["servers"], opts.SourceURL); override != "" && opts.BaseURL == "" {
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
			fn, err := d.convertOperation(method, path, item, asMap(rawOp), pathBase)
			if d.err != nil {
				return nil, d.err
			}
			if err != nil {
				reason := err.Error()
				if !d.emit(inputOverheadBytes + len(path) + len(reason)) {
					return nil, d.err
				}
				result.Skipped = append(result.Skipped, SkippedOperation{Method: strings.ToUpper(method), Path: path, Reason: reason})
				continue
			}
			if inputs += len(fn.Metadata.Input.Parameters); inputs > maxInputs {
				return nil, errTooManyInputs
			}
			fn.ID = usedIDs.unique(fn.ID)
			if len(keep) > 0 && !keep[fn.ID] {
				continue
			}
			functions = append(functions, fn)
		}
	}
	return functions, nil
}

func (d *document) convertOperation(method, path string, item, op map[string]any, baseURL string) (*workflow.PackagedFunction, error) {
	if server := d.serverURL(op["servers"], ""); server != "" {
		baseURL = server
	}
	operationID := asString(op["operationId"])
	summary := clip(asString(op["summary"]), maxDescriptionBytes)
	if !d.emit(functionOverheadBytes + len(operationID) + 2*len(path) + 2*len(baseURL) + len(summary)) {
		return nil, nil
	}

	b := d.newInputBuilder()
	httpOp := &workflow.HTTPOperation{
		BaseURL: baseURL,
		Method:  strings.ToUpper(method),
		Path:    path,
	}

	params, err := d.parameters(item, op)
	if err != nil || d.err != nil {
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
			Default:     scalarDefault(schema["default"]),
		})
		if d.err != nil {
			return nil, nil
		}
		explode := in == workflow.HTTPInQuery && (p["explode"] == nil || asBool(p["explode"]))
		httpOp.Parameters = append(httpOp.Parameters, workflow.HTTPParameter{Input: input, Name: name, In: in, Explode: explode})
	}

	if rawBody, ok := op["requestBody"]; ok {
		body, err := d.requestBody(d.resolve(rawBody), b)
		if err != nil || d.err != nil {
			return nil, err
		}
		httpOp.Body = body
	}

	httpOp.Auth = d.auth(op, b)
	if d.err != nil {
		return nil, nil
	}

	b.addReserved(inputBaseURL, workflow.ParameterSchema{
		Type:        "string",
		Required:    baseURL == "",
		Description: "API base URL; overrides the server from the OpenAPI document",
		Default:     nilIfEmpty(baseURL),
	})
	b.addReserved(inputHeaders, workflow.ParameterSchema{Type: "map", Description: "Extra request headers"})
	if method == "post" || method == "patch" {
		b.addReserved(transport.InputIdempotencyHeader, transport.IdempotencyHeaderParameter())
	}
	b.addReserved(inputTimeout, workflow.ParameterSchema{Type: "int", Description: "Request timeout in seconds", Default: 30})

	id := operationID
	if id == "" {
		id = method + "-" + strings.Trim(nonIDChars.ReplaceAllString(strings.ReplaceAll(path, "/", "-"), ""), "-")
	}
	id = strings.Trim(nonIDChars.ReplaceAllString(id, "_"), "_")

	fnTags := map[string]string{"method": httpOp.Method, "path": path}
	if summary != "" {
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
			name := asString(p["name"])
			if !d.charge(1 + len(name)/64) {
				return nil, nil
			}
			if p == nil {
				return nil, fmt.Errorf("unresolvable parameter reference")
			}
			in := asString(p["in"])
			if in != workflow.HTTPInPath && in != workflow.HTTPInQuery && in != workflow.HTTPInHeader && in != workflow.HTTPInCookie {
				return nil, fmt.Errorf("parameter %q has unsupported location %q", clip(name, maxReasonNameBytes), clip(in, maxReasonNameBytes))
			}
			key := in + ":" + name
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

// Fuse parameter types used in more than one place.
const (
	typeAny    = "any"
	typeObject = "map[string]any"
)

const multipartFormData = "multipart/form-data"

const fileInputHelp = "A file: its key, or an object with file, content or contentBase64, and optionally filename and contentType."

// isBinary tells a file from text: format binary in OpenAPI 3.0, contentMediaType without an
// encoding in 3.1.
func isBinary(schema map[string]any) bool {
	return asString(schema["format"]) == "binary" ||
		(asString(schema["contentMediaType"]) != "" && asString(schema["contentEncoding"]) == "" && fuseType(schema) != typeObject)
}

func (d *document) requestBody(body map[string]any, b *inputBuilder) (*workflow.HTTPRequestBody, error) {
	content := asMap(body["content"])
	contentType := d.pickContentType(content)
	if contentType == "" {
		return nil, fmt.Errorf("request body has no content type")
	}
	mediaType := strings.ToLower(strings.TrimSpace(strings.Split(contentType, ";")[0]))
	if strings.HasPrefix(mediaType, "multipart/") && mediaType != multipartFormData {
		return nil, fmt.Errorf("request body %s is not supported", clip(contentType, maxReasonNameBytes))
	}
	if !d.emit(len(contentType)) {
		return nil, nil
	}
	required := asBool(body["required"])
	schema := d.schema(asMap(content[contentType])["schema"])
	spec := &workflow.HTTPRequestBody{ContentType: contentType}

	props := asMap(schema["properties"])
	structured := contentType == "application/x-www-form-urlencoded" || isJSON(contentType) || mediaType == multipartFormData
	if structured && len(props) > 0 && len(props) <= maxBodyFields && schema["oneOf"] == nil && schema["anyOf"] == nil && !b.collides(sortedKeys(props)) {
		requiredList := asSlice(schema["required"])
		if !d.charge(len(requiredList)) {
			return nil, nil
		}
		requiredFields := make(map[string]bool)
		for _, r := range requiredList {
			requiredFields[asString(r)] = true
		}
		for _, name := range sortedKeys(props) {
			prop := d.resolve(props[name])
			field := workflow.ParameterSchema{
				Type:        fuseType(prop),
				Required:    required && requiredFields[name],
				Description: describe(asString(prop["description"]), prop),
				Default:     scalarDefault(prop["default"]),
			}
			isFile := mediaType == multipartFormData && (isBinary(prop) || isBinary(d.resolve(prop["items"])))
			if isFile {
				field.Type, field.Description = typeAny, strings.TrimSpace(fileInputHelp+" "+asString(field.Description))
			}
			input := b.add(name, "", field)
			if d.err != nil {
				return nil, nil
			}
			spec.Fields = append(spec.Fields, workflow.HTTPBodyField{Input: input, Name: name, File: isFile})
		}
		return spec, nil
	}
	if mediaType == multipartFormData {
		return nil, fmt.Errorf("request body %s does not list its fields", multipartFormData)
	}

	whole := workflow.ParameterSchema{
		Type:        fuseType(schema),
		Required:    required,
		Description: describe(asString(body["description"]), schema),
	}
	if isBinary(schema) || (len(schema) == 0 && mediaType == "application/octet-stream") {
		spec.File = true
		whole.Type, whole.Description = typeAny, strings.TrimSpace(fileInputHelp+" "+whole.Description)
	}
	spec.Input = b.add("body", "request", whole)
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
		if !d.charge(1 + len(names)) {
			return nil
		}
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
			if !d.emit(len(auth.In) + len(auth.Name)) {
				return nil
			}
			auth.Input = b.add(name, "auth", workflow.ParameterSchema{
				Type:     "string",
				Required: len(alternatives) == 1 && len(names) == 1 && clientCredentialsFlow(scheme) == nil,
				Description: strings.TrimSpace(kind + ". Use a {{credential:ID.FIELD}} reference. " +
					clip(asString(scheme["description"]), maxDescriptionBytes)),
			})
			auths = append(auths, auth)
			if client := d.clientCredentials(scheme, asSlice(asMap(alt)[name]), b, name); client != nil {
				auths = append(auths, *client)
			}
		}
	}
	return auths
}

func clientCredentialsFlow(scheme map[string]any) map[string]any {
	if asString(scheme["type"]) != "oauth2" {
		return nil
	}
	flow := asMap(asMap(scheme["flows"])["clientCredentials"])
	if asString(flow["tokenUrl"]) == "" {
		return nil
	}
	return flow
}

// clientCredentials adds a second input for an OAuth scheme that gives out tokens to a client id and
// secret, so the node does not need a token that expires.
func (d *document) clientCredentials(scheme map[string]any, scopes []any, b *inputBuilder, name string) *workflow.HTTPAuth {
	flow := clientCredentialsFlow(scheme)
	if flow == nil {
		return nil
	}
	auth := &workflow.HTTPAuth{Scheme: workflow.HTTPAuthClientCredentials, TokenURL: asString(flow["tokenUrl"])}
	size := len(auth.TokenURL)
	if len(auth.TokenURL) > maxURLBytes || !d.charge(len(scopes)) {
		return nil
	}
	for _, scope := range scopes {
		auth.Scopes = append(auth.Scopes, asString(scope))
		size += len(asString(scope))
	}
	if !d.emit(size) {
		return nil
	}
	auth.Input = b.add(name+"Client", "auth", workflow.ParameterSchema{
		Type: "string",
		Description: "OAuth client as client_id:client_secret, instead of an access token. Fuse gets the token. " +
			"Use {{credential:ID.clientId}}:{{credential:ID.clientSecret}}",
	})
	return auth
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
		in, name := asString(scheme["in"]), asString(scheme["name"])
		return workflow.HTTPAuth{Scheme: workflow.HTTPAuthAPIKey, In: in, Name: name},
			fmt.Sprintf("API key sent in %s %q", clip(in, maxReasonNameBytes), clip(name, maxReasonNameBytes))
	case "oauth2", "openIdConnect":
		return workflow.HTTPAuth{Scheme: workflow.HTTPAuthBearer}, "OAuth access token, sent as a bearer token"
	}
	return workflow.HTTPAuth{}, ""
}

func (d *document) outputParameters(op map[string]any) []workflow.ParameterSchema {
	bodyType, bodyDesc := typeAny, "Response body: parsed JSON, or text"
	responses := asMap(op["responses"])
	for _, code := range []string{"200", "201", "202", "203", "2XX", "default"} {
		resp := d.resolve(responses[code])
		if resp == nil {
			continue
		}
		content := asMap(resp["content"])
		if ct := d.pickContentType(content); ct != "" {
			schema := d.schema(asMap(content[ct])["schema"])
			bodyType = fuseType(schema)
			bodyDesc = describe(asString(resp["description"]), schema)
		}
		break
	}
	d.emit(len(bodyDesc))
	return []workflow.ParameterSchema{
		{Name: "status", Type: "int", Required: true, Description: "HTTP status code"},
		{Name: "headers", Type: "map", Required: true, Description: "Response headers"},
		{Name: "body", Type: bodyType, Description: bodyDesc},
		{Name: "truncated", Type: "bool", Description: "Set when the response body was over 10 MB and was cut; body is then raw text"},
	}
}

// resolve follows local $ref pointers (#/...). It returns nil for missing, external or overlong
// refs, and for chains of more than 32 refs.
func (d *document) resolve(v any) map[string]any {
	m := asMap(v)
	for range 32 {
		if !d.charge(1) {
			return nil
		}
		ref, ok := m["$ref"].(string)
		if !ok {
			return m
		}
		if m = d.resolveRef(ref); m == nil {
			return nil
		}
	}
	return nil
}

// resolveRef looks up one JSON pointer, memoized: the same pointer is usually referenced from
// many operations.
func (d *document) resolveRef(ref string) map[string]any {
	if len(ref) > maxRefBytes || !strings.HasPrefix(ref, "#/") || strings.Count(ref, "/") > maxRefSegments {
		return nil
	}
	if m, ok := d.refs[ref]; ok {
		return m
	}
	var cur any = d.root
	for _, part := range strings.Split(ref[2:], "/") {
		part = strings.ReplaceAll(strings.ReplaceAll(part, "~1", "/"), "~0", "~")
		if unescaped, err := url.PathUnescape(part); err == nil {
			part = unescaped
		}
		if cur = asMap(cur)[part]; cur == nil {
			break
		}
	}
	m := asMap(cur)
	d.refs[ref] = m
	return m
}

// schema resolves and flattens a schema, memoizing the result when it is a $ref so a body or
// response shared by many operations is merged once.
func (d *document) schema(raw any) map[string]any {
	if _, isRef := asMap(raw)["$ref"].(string); isRef {
		return d.flattenPart(raw, -1)
	}
	return d.flattenSchema(asMap(raw), 0)
}

// flattenSchema merges allOf members into one object schema, which is how most specs compose
// bodies. The document is untrusted, so a $ref already being flattened is skipped (allOf
// cycles), flattened refs are memoized, every key and property copied is paid from the budget,
// and nesting is capped (errTooComplex).
func (d *document) flattenSchema(schema map[string]any, depth int) map[string]any {
	parts := asSlice(schema["allOf"])
	if len(parts) == 0 || d.err != nil {
		return schema
	}
	if depth > maxFlattenDepth {
		d.fail(errTooComplex)
		return schema
	}
	if !d.charge(len(schema) + len(parts)) {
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
		subProps, subRequired := asMap(sub["properties"]), asSlice(sub["required"])
		if !d.charge(len(subProps) + len(subRequired)) {
			return schema
		}
		for k, v := range subProps {
			props[k] = v
		}
		required = append(required, subRequired...)
	}
	ownProps, ownRequired := asMap(schema["properties"]), asSlice(schema["required"])
	if !d.charge(len(ownProps) + len(ownRequired)) {
		return schema
	}
	for k, v := range ownProps {
		props[k] = v
	}
	merged["properties"] = props
	merged["required"] = append(required, ownRequired...)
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

// inputBuilder names function inputs and keeps them unique across parameter locations, paying
// each input from the conversion budget.
type inputBuilder struct {
	*budget
	params []workflow.ParameterSchema
	names  *nameSet
}

func (d *document) newInputBuilder() *inputBuilder {
	names := newNameSet()
	for _, reserved := range []string{inputBaseURL, inputHeaders, inputTimeout} {
		names.used[reserved] = true
	}
	return &inputBuilder{budget: d.budget, names: names}
}

// add registers an input named after name, prefixed with prefix when the name is taken. Past
// the budget it records nothing and returns "", and the caller stops on the budget's error.
func (b *inputBuilder) add(name, prefix string, schema workflow.ParameterSchema) string {
	if !b.charge(1+len(name)/64) || !b.emit(inputOverheadBytes+2*len(name)+len(schema.Description)+defaultBytes(schema.Default)) {
		return ""
	}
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

// serverURL is the first server's URL with its variables set to their defaults. A URL longer
// than maxURLBytes, before or after substitution, fails the conversion: it would be copied into
// every function.
func (d *document) serverURL(servers any, sourceURL string) string {
	list := asSlice(servers)
	if len(list) == 0 {
		return ""
	}
	server := asMap(list[0])
	raw := asString(server["url"])
	variables := asMap(server["variables"])
	if !d.charge(1 + len(variables)) {
		return ""
	}
	if len(raw) > maxURLBytes {
		d.fail(errURLTooLong)
		return ""
	}
	for name, v := range variables {
		placeholder, value := "{"+name+"}", asString(asMap(v)["default"])
		n := strings.Count(raw, placeholder)
		if n == 0 {
			continue
		}
		if len(raw)+n*(len(value)-len(placeholder)) > maxURLBytes {
			d.fail(errURLTooLong)
			return ""
		}
		raw = strings.ReplaceAll(raw, placeholder, value)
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

func (d *document) pickContentType(content map[string]any) string {
	if !d.charge(len(content)) {
		return ""
	}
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
		return typeObject
	}
	if schema["properties"] != nil {
		return typeObject
	}
	return typeAny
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
