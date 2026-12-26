package cloudflare

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"

	"github.com/open-source-cloud/fuse/internal/packages/functions/apikit"
)

const (
	defaultEmbedModel = "@cf/baai/bge-m3"
	defaultGateway    = "default"
)

// ErrFileField is returned when run gets a file and no name for the model's file input
var ErrFileField = errors.New("inputFileField is required with inputFile: it names the model's input, such as audio or image")

func aiOperations() []operation {
	const account = "/accounts/{accountId}/ai"
	return []operation{
		{
			id: "run", method: http.MethodPost, path: account + "/run",
			params: []param{
				codeParam("model", typeString, "Model id, such as @cf/openai/gpt-oss-120b").needed(),
				codeParam("input", typeMap, "Input of the model, as its page in Cloudflare's catalog describes"),
				codeParam("inputFile", typeString, "Object store key of a file to add to the input as base64"),
				codeParam("inputFileField", typeString, "Name of the model input that takes the file, such as audio or image"),
				codeParam("gatewayId", typeString, "AI Gateway to send the call through"),
				codeParam(inputFile, typeString, "Object store key to save an image or audio answer to"),
			},
			payload: aiRun,
			outputs: append([]output{out("result", typeAny, "", "Answer of the model, when it is not a file")}, contentOutputs()...),
			limit:   func(c *call) int64 { return c.files.MaxSize() },
			result:  aiResult,
		},
		{
			id: "embed", method: http.MethodPost, path: account + "/run",
			params: []param{
				codeParam("texts", typeStrings, "Texts to turn into vectors").needed(),
				codeParam("model", typeString, "Embedding model (default "+defaultEmbedModel+")"),
				codeParam("gatewayId", typeString, "AI Gateway to send the call through"),
			},
			payload: aiEmbed,
			outputs: []output{
				out("vectors", typeList, "result.data", "One vector per text, in the same order"),
				out("shape", typeList, "result.shape", "Number of vectors and their size"),
			},
		},
		{
			id: "to-markdown", method: http.MethodPost, path: account + "/tomarkdown",
			params: append(upload(), codeParam("name", typeString, "File name with its extension, which tells the format (default from file)")),
			payload: func(c *call) (payload, error) {
				data, err := c.load()
				if err != nil {
					return payload{}, err
				}
				return formPayload(apikit.Form{Field: "files", Name: c.fileName(), Data: data})
			},
			outputs: []output{
				out("markdown", typeString, "result.0.data", "The file as Markdown"),
				out("tokens", typeInt, "result.0.tokens", "Estimated tokens of the Markdown"),
				out("contentType", typeString, "result.0.mimeType", "Content type Cloudflare found"),
			},
			result: markdownResult,
		},
		{
			id: "web-search", method: http.MethodPost, path: account + "/websearch",
			params: []param{
				codeParam("query", typeString, "What to search for").needed(),
				codeParam("limit", typeInt, "Results to return, 1 to 10"),
				codeParam("gatewayId", typeString, "AI Gateway to send the search through (default "+defaultGateway+")"),
			},
			payload: func(c *call) (payload, error) {
				body := map[string]any{"query": c.str("query"), "options": gatewayOptions(orDefault(c.str("gatewayId"), defaultGateway))}
				if limit := c.input.GetInt("limit"); limit > 0 {
					body["limit"] = limit
				}
				return jsonPayload(body)
			},
			outputs: []output{out("items", typeList, "items", "Results: title, url, description, lastModifiedDate")},
		},
	}
}

func orDefault(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

func gatewayOptions(id string) map[string]any {
	return map[string]any{"gateway": map[string]any{"id": id}}
}

func aiBody(c *call, model string, input map[string]any) (payload, error) {
	body := map[string]any{"model": model, "input": input}
	if gateway := c.str("gatewayId"); gateway != "" {
		body["options"] = gatewayOptions(gateway)
	}
	return jsonPayload(body)
}

func aiRun(c *call) (payload, error) {
	given, err := c.object("input")
	if err != nil {
		return payload{}, err
	}
	input := make(map[string]any, len(given)+1)
	for name, value := range given {
		input[name] = value
	}
	if key := c.str("inputFile"); key != "" {
		field := c.str("inputFileField")
		if field == "" {
			return payload{}, ErrFileField
		}
		data, err := c.files.Get(c.ctx, key)
		if err != nil {
			return payload{}, err
		}
		input[field] = base64.StdEncoding.EncodeToString(data)
	}
	return aiBody(c, c.str("model"), input)
}

func aiEmbed(c *call) (payload, error) {
	texts, err := c.list("texts")
	if err != nil {
		return payload{}, err
	}
	if len(texts) == 0 {
		return payload{}, errors.New("texts is empty")
	}
	return aiBody(c, orDefault(c.str("model"), defaultEmbedModel), map[string]any{"text": texts})
}

// aiResult returns what the model answered. Image and speech models answer with the bytes, or with
// base64 inside the JSON; with a file key both are saved.
func aiResult(c *call, r *response) (map[string]any, error) {
	if !r.isJSON() {
		return c.deliver(r.body, r.contentType)
	}
	answer, err := r.decode()
	if err != nil {
		return nil, err
	}
	result := apikit.Lookup(answer, "result")
	if c.str(inputFile) == "" {
		return map[string]any{"result": result}, nil
	}
	for _, field := range []string{"image", "audio"} {
		encoded, ok := apikit.Lookup(result, field).(string)
		if !ok {
			continue
		}
		data, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			return nil, fmt.Errorf("the model's %s is not base64: %w", field, err)
		}
		return c.deliver(data, http.DetectContentType(data))
	}
	return nil, errors.New("the model did not answer with an image or audio to save: leave file empty")
}

func markdownResult(c *call, r *response) (map[string]any, error) {
	answer, err := r.decode()
	if err != nil {
		return nil, err
	}
	// A file it cannot convert comes back inside a successful answer.
	if apikit.Lookup(answer, "result.0.format") == "error" {
		return nil, fmt.Errorf("cloudflare could not convert the file: %v", apikit.Lookup(answer, "result.0.error"))
	}
	return c.outputsFrom(answer), nil
}

func aiSearchOperations() []operation {
	const instance = "/accounts/{accountId}/ai-search/namespaces/{namespace}/instances/{instance}"
	name := pathParam("instance", "Name of the AI Search instance")
	namespace := pathParam("namespace", "Namespace of the instance. Cloudflare creates one named default")
	filter := []param{
		codeParam("maxResults", typeInt, "Maximum passages to use"),
		codeParam("filters", typeMap, "Filter on the metadata of the items"),
		codeParam("options", typeMap, "Other ai_search_options, as Cloudflare's API describes"),
	}
	chunks := "Passages found: id, score, text, item"
	return []operation{
		{
			id: "search", method: http.MethodPost, path: instance + "/search",
			params:  append([]param{name, namespace, bodyParam("query", typeString, "query", "What to search for").needed()}, filter...),
			payload: aiSearchBody,
			outputs: []output{out("chunks", typeList, "result.chunks", chunks)},
		},
		{
			id: "chat", method: http.MethodPost, path: instance + "/chat/completions",
			params: append([]param{
				name, namespace,
				bodyParam("messages", typeList, "messages", "Conversation: role and content of each message").needed(),
				bodyParam("model", typeString, "model", "Model that writes the answer (default from the instance)"),
			}, filter...),
			payload: aiSearchBody,
			outputs: []output{
				out("answer", typeString, "choices.0.message.content", "The answer"),
				out("chunks", typeList, "chunks", chunks),
			},
		},
		{
			id: "upload", method: http.MethodPost, path: instance + "/items",
			params: append([]param{name, namespace}, append(upload(),
				codeParam("name", typeString, "File name with its extension (default from file)"),
				codeParam("metadata", typeMap, "Metadata to filter searches by"),
				codeParam("wait", typeBool, "Wait until the file can be searched (default false)"))...),
			payload: aiSearchUpload,
			outputs: []output{
				out("itemId", typeString, "result.id", "Id of the item"),
				out("status", typeString, "result.status", "queued, running, completed, error, skipped or outdated"),
			},
		},
		{
			id: "delete-item", method: http.MethodDelete, path: instance + "/items/{itemId}",
			params: []param{name, namespace, pathParam("itemId", "Id of the item, from upload")},
		},
	}
}

func aiSearchBody(c *call) (payload, error) {
	body, err := c.bodyFields()
	if err != nil {
		return payload{}, err
	}
	given, err := c.object("options")
	if err != nil {
		return payload{}, err
	}
	filters, err := c.object("filters")
	if err != nil {
		return payload{}, err
	}
	options := map[string]any{}
	for name, value := range given {
		options[name] = value
	}
	retrieval := map[string]any{}
	if set, ok := options["retrieval"].(map[string]any); ok {
		for name, value := range set {
			retrieval[name] = value
		}
	}
	if limit := c.input.GetInt("maxResults"); limit > 0 {
		retrieval["max_num_results"] = limit
	}
	if filters != nil {
		retrieval["filters"] = filters
	}
	if len(retrieval) > 0 {
		options["retrieval"] = retrieval
	}
	if len(options) > 0 {
		body["ai_search_options"] = options
	}
	return jsonPayload(body)
}

func aiSearchUpload(c *call) (payload, error) {
	data, err := c.load()
	if err != nil {
		return payload{}, err
	}
	fields, err := c.formFields(map[string]string{"metadata": "metadata"}, map[string]string{"wait": "wait_for_completion"})
	if err != nil {
		return payload{}, err
	}
	return formPayload(apikit.Form{Fields: fields, Field: "file", Name: c.fileName(), Data: data})
}

func agentMemoryOperations() []operation {
	const profile = "/accounts/{accountId}/agent-memory/namespaces/{namespace}/profiles/{profile}"
	where := []param{
		pathParam("namespace", "Name of the memory namespace"),
		pathParam("profile", "Whose memories these are, such as a customer id"),
	}
	session := bodyParam("sessionId", typeString, "sessionId", "Conversation the memory comes from")
	with := func(params ...param) []param { return append(append([]param{}, where...), params...) }
	return []operation{
		{
			id: "remember", method: http.MethodPost, path: profile + "/remember",
			params: with(bodyParam("content", typeString, "content", "What to remember").needed(), session),
			outputs: []output{
				out("memoryId", typeString, "result.id", "Id of the memory"),
				out("type", typeString, "result.type", "fact, event, instruction or task"),
				out("summary", typeString, "result.summary", "Summary Cloudflare wrote"),
			},
		},
		{
			id: "ingest", method: http.MethodPost, path: profile + "/ingest",
			params: with(bodyParam("messages", typeList, "messages", "Conversation to take memories from: role and content of each message").needed(), session),
		},
		{
			id: "recall", method: http.MethodPost, path: profile + "/recall",
			params: with(
				bodyParam("query", typeString, "query", "What to look for").needed(),
				bodyParam("responseLength", typeString, "responseLength", "Length of the answer: short, medium or long").oneOf("short", "medium", "long"),
			),
			outputs: []output{
				out("answer", typeString, "result.answer", "Answer written from the memories"),
				out("memories", typeList, "result.candidates", "Memories used: id, summary, score, sessionId"),
				out("count", typeInt, "result.count", "Number of memories"),
			},
		},
		{
			id: "list", method: http.MethodGet, path: profile + "/memories",
			params: with(
				queryParam("type", typeString, "type", "Only this type: fact, event, instruction or task").oneOf("fact", "event", "instruction", "task"),
				queryParam("sessionId", typeString, "session_id", "Only this conversation"),
				queryParam("limit", typeInt, "per_page", "Memories per page"),
				queryParam("cursor", typeString, "cursor", "cursor of the previous page"),
			),
			outputs: []output{
				out("memories", typeList, "result", "Memories: id, type, summary, sessionId, createdAt"),
				out("cursor", typeString, "result_info.cursor", "Pass it to list to get the next page"),
			},
		},
		{
			id: "forget", method: http.MethodDelete, path: profile + "/memories/{memoryId}",
			params: with(pathParam("memoryId", "Id of the memory")),
		},
	}
}
