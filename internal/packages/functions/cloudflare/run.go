package cloudflare

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/open-source-cloud/fuse/internal/packages/functions/apikit"
	"github.com/open-source-cloud/fuse/internal/packages/functions/cloud"
)

var (
	// ErrBadPath is returned by request for a path outside Cloudflare's API
	ErrBadPath = errors.New("path must start with / and stay inside Cloudflare's API, such as /accounts/{accountId}/pages/projects")
	// ErrBadMethod is returned by request for an HTTP method the API does not use
	ErrBadMethod = errors.New("method must be GET, POST, PUT, PATCH or DELETE")

	formatClause = regexp.MustCompile(`(?i)\bformat\s+\w+\s*;?\s*$`)
)

func workflowsOperations() []operation {
	const instances = "/accounts/{accountId}/workflows/{workflow}/instances"
	name := pathParam("workflow", "Name of the Cloudflare workflow")
	instance := pathParam("instanceId", "Id of the instance")
	return []operation{
		{
			id: "start", method: http.MethodPost, path: instances,
			params: []param{
				name,
				bodyParam("instanceId", typeString, "instance_id", "Id to give the instance. Set it so that a node that runs again does not start a second one"),
				codeParam("params", typeAny, "Event the workflow receives, sent as JSON"),
			},
			payload: func(c *call) (payload, error) {
				fields, err := c.bodyFields()
				if err != nil {
					return payload{}, err
				}
				if params := apikit.Reveal(c.input.Get("params")); params != nil {
					// The API takes the event as JSON text inside the JSON body.
					encoded, err := json.Marshal(params)
					if err != nil {
						return payload{}, fmt.Errorf("encode params: %w", err)
					}
					fields["params"] = string(encoded)
				}
				return jsonPayload(fields)
			},
			outputs: []output{
				out("instanceId", typeString, "result.id", "Id of the instance"),
				out("status", typeString, "result.status", "queued, running, paused, waiting, errored, terminated or complete"),
			},
		},
		{
			id: "status", method: http.MethodGet, path: instances + "/{instanceId}", params: []param{name, instance},
			outputs: []output{
				out("status", typeString, "result.status", "queued, running, paused, waiting, errored, terminated or complete"),
				out("output", typeAny, "result.output", "What the workflow returned"),
				out("error", typeMap, "result.error", "name and message of the error"),
				out("steps", typeList, "result.steps", "Steps that ran"),
			},
		},
		{
			id: "send-event", method: http.MethodPost, path: instances + "/{instanceId}/events/{eventType}",
			params:  []param{name, instance, pathParam("eventType", "Type the workflow waits for"), codeParam("payload", typeMap, "Data of the event")},
			payload: objectBody("payload"),
		},
		{
			id: "set-status", method: http.MethodPatch, path: instances + "/{instanceId}/status",
			params:  []param{name, instance, bodyParam("action", typeString, "status", "pause, resume, terminate or restart").oneOf("pause", "resume", "terminate", "restart").needed()},
			outputs: []output{out("status", typeString, "result.status", "Status after the change")},
		},
	}
}

// objectBody sends one map input as the whole body.
func objectBody(name string) func(c *call) (payload, error) {
	return func(c *call) (payload, error) {
		value, err := c.object(name)
		if err != nil {
			return payload{}, err
		}
		if value == nil {
			value = map[string]any{}
		}
		return jsonPayload(value)
	}
}

// streamHost builds the address of a product that gives each stream its own host. The id must be
// one host label, or it could send the token to another server.
func streamHost(domain string) func(c *call) (string, error) {
	return func(c *call) (string, error) {
		id := c.str("streamId")
		if !hostLabel.MatchString(id) {
			return "", fmt.Errorf("streamId: %w", ErrInvalidID)
		}
		return "https://" + id + "." + domain, nil
	}
}

func pipelinesOperations() []operation {
	return []operation{{
		id: "send", method: http.MethodPost, base: streamHost("ingest.cloudflare.com"),
		params: []param{
			codeParam("streamId", typeString, "Id of the stream, the first part of its HTTP endpoint").needed(),
			codeParam("records", typeList, "Records to add, one object each").needed(),
		},
		payload: func(c *call) (payload, error) {
			records, err := c.list("records")
			if err != nil {
				return payload{}, err
			}
			if len(records) == 0 {
				return payload{}, errors.New("records is empty")
			}
			return jsonPayload(records)
		},
	}}
}

func k2Operations() []operation {
	return []operation{{
		id: "send", method: http.MethodPost, path: "/produce", base: streamHost("k2.cloudflarestorage.com"),
		params: []param{
			codeParam("streamId", typeString, "Id of the stream, the first part of its endpoint").needed(),
			codeParam("records", typeList, "Records to add: text is stored as is, anything else as JSON").needed(),
			codeParam("headers", typeMap, "Text headers to put on every record"),
		},
		payload: k2Records,
	}}
}

func k2Records(c *call) (payload, error) {
	items, err := c.list("records")
	if err != nil {
		return payload{}, err
	}
	if len(items) == 0 {
		return payload{}, errors.New("records is empty")
	}
	headers, err := c.object("headers")
	if err != nil {
		return payload{}, err
	}
	records := make([]any, len(items))
	for i, item := range items {
		content, err := cloud.Body(item)
		if err != nil {
			return payload{}, fmt.Errorf("record %d: %w", i, err)
		}
		record := map[string]any{"content": base64.StdEncoding.EncodeToString(content)}
		if len(headers) > 0 {
			record["headers"] = headers
		}
		records[i] = record
	}
	return jsonPayload(map[string]any{"records": records})
}

func basinSQLOperations() []operation {
	return []operation{{
		id: "query", method: http.MethodPost, path: "/accounts/{accountId}/basin-sql/query/{bucket}",
		base: func(*call) (string, error) { return "https://api.sql.cloudflarestorage.com/api/v1", nil },
		params: []param{
			pathParam("bucket", "R2 bucket of the catalog"),
			bodyParam("sql", typeString, "query", "Query to run on the Iceberg tables").needed(),
		},
		// Cloudflare does not document the answer's fields, so it is passed on whole.
		outputs: []output{out("response", typeMap, "", "Answer of Basin SQL, as Cloudflare returns it")},
	}}
}

func analyticsOperations() []operation {
	return []operation{
		{
			id: "sql", method: http.MethodPost, path: "/accounts/{accountId}/analytics_engine/sql",
			params: []param{codeParam("sql", typeString, "Query on Workers Analytics Engine datasets").needed()},
			payload: func(c *call) (payload, error) {
				sql := strings.TrimRight(strings.TrimSpace(c.str("sql")), "; \n\t")
				// Without a format the answer is one JSON object per line.
				if !formatClause.MatchString(sql) {
					sql += "\nFORMAT JSON"
				}
				return payload{data: []byte(sql), contentType: "text/plain"}, nil
			},
			outputs: []output{
				out("rows", typeList, "data", "Rows, one object each"),
				out("columns", typeList, "meta", "Columns: name and type"),
				out("count", typeInt, "rows", "Number of rows"),
			},
		},
		{
			id: "graphql", method: http.MethodPost, path: "/graphql",
			params: []param{
				bodyParam("query", typeString, "query", "GraphQL query on Cloudflare's analytics").needed(),
				bodyParam("variables", typeMap, "variables", "Variables of the query"),
			},
			outputs: []output{out("data", typeMap, "data", "Answer of the query")},
			result: func(c *call, r *response) (map[string]any, error) {
				answer, err := r.decode()
				if err != nil {
					return nil, err
				}
				// GraphQL reports a failed query with HTTP 200.
				if failures, ok := apikit.Lookup(answer, "errors").([]any); ok && len(failures) > 0 {
					return nil, newAPIError(r.status, r.body)
				}
				return c.outputsFrom(answer), nil
			},
		},
	}
}

func flagshipOperations() []operation {
	return []operation{{
		id: "evaluate", method: http.MethodPost, path: "/accounts/{accountId}/flagship/apps/{appId}/evaluate",
		params: []param{
			pathParam("appId", "Id of the Flagship app"),
			bodyParam("flag", typeString, "flagKey", "Key of the flag").needed(),
			bodyParam("context", typeMap, "context", "What the rules look at, such as targetingKey, plan or country"),
		},
		outputs: []output{
			out("value", typeAny, "value", "Value of the flag"),
			out("variant", typeString, "variant", "Name of the variant"),
			out("reason", typeString, "reason", "Why this value: STATIC, TARGETING_MATCH, SPLIT, DEFAULT or DISABLED"),
		},
	}}
}

// apiOperations has the one function that reaches every product without its own package.
func apiOperations() []operation {
	account := cloud.Param(inputAccount, typeString, "Cloudflare account id, needed when the path has {accountId}", nil)
	return []operation{{
		id: "request",
		params: []param{
			codeParam("method", typeString, "GET, POST, PUT, PATCH or DELETE (default GET)").oneOf(http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete),
			codeParam("path", typeString, "Path of the API, such as /accounts/{accountId}/pages/projects").needed(),
			codeParam("query", typeMap, "Query parameters"),
			codeParam("body", typeAny, "Body, sent as JSON"),
			codeParam(inputFile, typeString, "Object store key to save the answer to, for files"),
			{ParameterSchema: account, in: inCode},
		},
		outputs: append([]output{
			out("result", typeAny, "", "result of the answer, or the whole answer when it has none"),
			out("resultInfo", typeMap, "", "Paging of the answer: page, per_page, total_count, cursor"),
		}, contentOutputs()...),
		prepare: apiRequest,
		limit: func(c *call) int64 {
			if c.str(inputFile) == "" {
				return maxJSON
			}
			return c.files.MaxSize()
		},
		result: apiResult,
	}}
}

func apiRequest(c *call, r *request) error {
	r.method = strings.ToUpper(orDefault(c.str("method"), http.MethodGet))
	switch r.method {
	case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
	default:
		return ErrBadMethod
	}
	path, err := apiPath(c)
	if err != nil {
		return err
	}
	r.url = apiBase + path
	query, err := c.object("query")
	if err != nil {
		return err
	}
	r.query = url.Values{}
	for name, value := range query {
		r.query.Set(name, fmt.Sprint(value))
	}
	r.body, r.contentType = nil, ""
	if body := apikit.Reveal(c.input.Get("body")); !apikit.IsEmpty(body) {
		var encoded payload
		if text, ok := body.(string); ok && json.Valid([]byte(text)) {
			encoded = payload{data: []byte(text), contentType: jsonType}
		} else if encoded, err = jsonPayload(body); err != nil {
			return err
		}
		r.body, r.contentType = encoded.data, encoded.contentType
	}
	return nil
}

// apiPath checks that a path cannot leave the API, and fills in the account id.
func apiPath(c *call) (string, error) {
	path := c.str("path")
	if account := "{" + inputAccount + "}"; strings.Contains(path, account) {
		id, err := apikit.Expand(account, c.str)
		if err != nil {
			return "", err
		}
		path = strings.ReplaceAll(path, account, id)
	}
	if !strings.HasPrefix(path, "/") || strings.ContainsAny(path, "?#\\{}") {
		return "", ErrBadPath
	}
	for _, segment := range strings.Split(path[1:], "/") {
		plain, err := url.PathUnescape(segment)
		if err != nil || plain == "" || plain == "." || plain == ".." {
			return "", ErrBadPath
		}
	}
	return path, nil
}

func apiResult(c *call, r *response) (map[string]any, error) {
	if c.str(inputFile) != "" || !r.isJSON() {
		return c.content(r)
	}
	answer, err := r.decode()
	if err != nil {
		return nil, err
	}
	result := map[string]any{"result": answer}
	if object, ok := answer.(map[string]any); ok {
		if inner, has := object["result"]; has {
			result["result"] = inner
		}
		if info, has := object["result_info"]; has {
			result["resultInfo"] = info
		}
	}
	return result, nil
}
