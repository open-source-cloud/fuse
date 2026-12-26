package cloudflare

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/open-source-cloud/fuse/internal/packages/functions/apikit"
	"github.com/open-source-cloud/fuse/internal/packages/functions/cloud"
)

// kvKeyNotFound is Cloudflare's code for a key that is not in the namespace. A namespace that does
// not exist is a 404 too, with another code.
const kvKeyNotFound = 10009

// ErrNothingToAck is returned when ack gets no lease ids
var ErrNothingToAck = errors.New("set leaseIds, retryLeaseIds or both")

func d1Operations() []operation {
	const path = "/accounts/{accountId}/d1/database/{databaseId}/query"
	database := pathParam("databaseId", "Id of the D1 database")
	return []operation{
		{
			id: "query", method: http.MethodPost, path: path,
			params: []param{
				database,
				bodyParam("sql", typeString, "sql", "SQL to run, with ? where a value goes").needed(),
				bodyParam("params", typeList, "params", "Values for each ?, in order"),
			},
			outputs: []output{
				out("rows", typeList, "result.0.results", "Rows, one object each"),
				out("meta", typeMap, "result.0.meta", "What the statement did: changes, last_row_id, rows_read, rows_written, duration"),
			},
		},
		{
			id: "batch", method: http.MethodPost, path: path,
			params: []param{
				database,
				bodyParam("statements", typeList, "batch", "Statements to run in order, each with sql and params").needed(),
			},
			outputs: []output{out("results", typeList, "result", "One entry per statement: results, meta, success")},
		},
	}
}

func kvOperations() []operation {
	const (
		namespace = "/accounts/{accountId}/storage/kv/namespaces/{namespaceId}"
		value     = namespace + "/values/{key}"
	)
	id, key := pathParam("namespaceId", "Id of the KV namespace"), pathParam("key", "Key")
	return []operation{
		{
			id: "get", method: http.MethodGet, path: value, binary: true,
			params:  []param{id, key},
			outputs: []output{out("found", typeBool, "", "False when the key does not exist")},
			result: func(c *call, r *response) (map[string]any, error) {
				found, err := c.content(r)
				if err != nil {
					return nil, err
				}
				found["found"] = true
				return found, nil
			},
			recover: func(err *APIError) (map[string]any, error) {
				if err.Status == http.StatusNotFound && err.Code == kvKeyNotFound {
					return map[string]any{"found": false}, nil
				}
				return nil, err
			},
		},
		{
			id: "put", method: http.MethodPut, path: value,
			params: []param{
				id, key,
				codeParam("value", typeAny, "Value: text is stored as is, anything else as JSON"),
				codeParam(inputFile, typeString, "Object store key of the value, used when value is not set"),
				codeParam("metadata", typeMap, "Metadata kept with the key and returned by list"),
				queryParam("expirationTtl", typeInt, "expiration_ttl", "Seconds until the key expires (at least 60)"),
				queryParam("expiration", typeInt, "expiration", "Unix time in seconds when the key expires"),
			},
			payload: kvValue,
		},
		{id: "delete", method: http.MethodDelete, path: value, params: []param{id, key}},
		{
			id: "list", method: http.MethodGet, path: namespace + "/keys",
			params: []param{
				id,
				queryParam("prefix", typeString, "prefix", "Only keys that start with this prefix"),
				queryParam("limit", typeInt, "limit", "Maximum keys to return, 10 to 1000 (default 1000)"),
				queryParam("cursor", typeString, "cursor", "cursor of the previous page"),
			},
			outputs: []output{
				out("keys", typeList, "result", "Keys: name, expiration, metadata"),
				out("count", typeInt, "result_info.count", "Number of keys returned"),
				out("cursor", typeString, "result_info.cursor", "Pass it to list to get the next page. Empty on the last page"),
			},
		},
	}
}

func kvValue(c *call) (payload, error) {
	value, err := cloud.Body(apikit.Reveal(c.input.Get("value")))
	if errors.Is(err, cloud.ErrNoBody) && c.str(inputFile) != "" {
		value, err = c.files.Get(c.ctx, c.str(inputFile))
	}
	if errors.Is(err, cloud.ErrNoBody) {
		return payload{}, errors.New("value or file is required")
	}
	if err != nil {
		return payload{}, err
	}
	metadata, err := c.object("metadata")
	if err != nil {
		return payload{}, err
	}
	if metadata == nil {
		return payload{data: value, contentType: defaultType}, nil
	}
	encoded, err := json.Marshal(metadata)
	if err != nil {
		return payload{}, fmt.Errorf("encode metadata: %w", err)
	}
	return formPayload(apikit.Form{Fields: map[string]string{"metadata": string(encoded)}, Field: "value", Name: "value", ContentType: defaultType, Data: value})
}

func queueOperations() []operation {
	const messages = "/accounts/{accountId}/queues/{queueId}/messages"
	queue := pathParam("queueId", "Id of the queue")
	delay := bodyParam("delaySeconds", typeInt, "delay_seconds", "Seconds to wait before the message can be read")
	return []operation{
		{
			id: "send", method: http.MethodPost, path: messages,
			params:  []param{queue, codeParam("body", typeAny, "Message: text is sent as text, anything else as JSON").needed(), delay},
			payload: queueMessage,
		},
		{
			id: "send-batch", method: http.MethodPost, path: messages + "/batch",
			params:  []param{queue, codeParam("messages", typeList, "Messages: text is sent as text, anything else as JSON (at most 100)").needed(), delay},
			payload: queueBatch,
		},
		{
			id: "pull", method: http.MethodPost, path: messages + "/pull",
			params: []param{
				queue,
				bodyParam("batchSize", typeInt, "batch_size", "Maximum messages to return, up to 100 (default 5)"),
				bodyParam("visibilityTimeoutMs", typeInt, "visibility_timeout_ms", "Milliseconds the messages stay hidden from other readers (default 30000)"),
			},
			outputs: []output{
				out("messages", typeList, "", "Messages: id, body, contentType, attempts, timestampMs, leaseId"),
				out("count", typeInt, "", "Number of messages returned"),
				out("leaseIds", typeStrings, "", "Lease ids of the messages, for ack"),
				out("backlog", typeInt, "", "Messages in the queue that were not acknowledged"),
			},
			result: pulledMessages,
		},
		{
			id: "ack", method: http.MethodPost, path: messages + "/ack",
			params: []param{
				queue,
				codeParam("leaseIds", typeStrings, "Lease ids of the messages that are done"),
				codeParam("retryLeaseIds", typeStrings, "Lease ids of the messages to deliver again"),
				codeParam("retryDelaySeconds", typeInt, "Seconds to wait before the messages to retry can be read"),
			},
			payload: queueAck,
			outputs: []output{
				out("acked", typeInt, "result.ackCount", "Messages acknowledged"),
				out("retried", typeInt, "result.retryCount", "Messages that will be delivered again"),
			},
		},
	}
}

func queueBody(body any) map[string]any {
	kind := "json"
	if _, ok := body.(string); ok {
		kind = "text"
	}
	return map[string]any{"body": body, "content_type": kind}
}

func queueMessage(c *call) (payload, error) {
	fields, err := c.bodyFields()
	if err != nil {
		return payload{}, err
	}
	for name, value := range queueBody(apikit.Reveal(c.input.Get("body"))) {
		fields[name] = value
	}
	return jsonPayload(fields)
}

func queueBatch(c *call) (payload, error) {
	fields, err := c.bodyFields()
	if err != nil {
		return payload{}, err
	}
	items, err := c.list("messages")
	if err != nil {
		return payload{}, err
	}
	if len(items) == 0 {
		return payload{}, errors.New("messages is empty")
	}
	messages := make([]any, len(items))
	for i, item := range items {
		messages[i] = queueBody(item)
	}
	fields["messages"] = messages
	return jsonPayload(fields)
}

func queueAck(c *call) (payload, error) {
	acks, err := c.list("leaseIds")
	if err != nil {
		return payload{}, err
	}
	retries, err := c.list("retryLeaseIds")
	if err != nil {
		return payload{}, err
	}
	if len(acks)+len(retries) == 0 {
		return payload{}, ErrNothingToAck
	}
	done, again := make([]any, len(acks)), make([]any, len(retries))
	for i, id := range acks {
		done[i] = map[string]any{"lease_id": id}
	}
	delay := c.input.GetInt("retryDelaySeconds")
	for i, id := range retries {
		retry := map[string]any{"lease_id": id}
		if delay > 0 {
			retry["delay_seconds"] = delay
		}
		again[i] = retry
	}
	return jsonPayload(map[string]any{"acks": done, "retries": again})
}

func pulledMessages(_ *call, r *response) (map[string]any, error) {
	answer, err := r.decode()
	if err != nil {
		return nil, err
	}
	pulled, _ := apikit.Lookup(answer, "result.messages").([]any)
	messages, leases := make([]any, 0, len(pulled)), make([]any, 0, len(pulled))
	for _, m := range pulled {
		kind, _ := apikit.Lookup(m, "metadata.CF-Content-Type").(string)
		lease := apikit.Lookup(m, "lease_id")
		messages = append(messages, map[string]any{
			"id": apikit.Lookup(m, "id"), "body": queueBodyOf(apikit.Lookup(m, "body"), kind), "contentType": kind,
			"attempts": apikit.Lookup(m, "attempts"), "timestampMs": apikit.Lookup(m, "timestamp_ms"), "leaseId": lease,
		})
		leases = append(leases, lease)
	}
	return map[string]any{
		"messages": messages, "count": len(messages), "leaseIds": leases, "backlog": apikit.Lookup(answer, "result.message_backlog_count"),
	}, nil
}

// queueBodyOf undoes the base64 that Cloudflare puts around a JSON body. A body that is not base64
// JSON stays as it came, and so does a binary one.
func queueBodyOf(body any, kind string) any {
	text, ok := body.(string)
	if !ok || kind != "json" {
		return body
	}
	data, err := base64.StdEncoding.DecodeString(text)
	if err != nil {
		data = []byte(text)
	}
	var value any
	if json.Unmarshal(data, &value) != nil {
		return body
	}
	return value
}

func vectorizeOperations() []operation {
	const index = "/accounts/{accountId}/vectorize/v2/indexes/{index}"
	name := pathParam("index", "Name of the Vectorize index")
	ids := bodyParam("ids", typeStrings, "ids", "Vector ids").needed()
	mutation := []output{out("mutationId", typeString, "result.mutationId", "Id of the change. Vectorize applies it a few seconds later")}
	write := func(id, action string) operation {
		return operation{
			id: id, method: http.MethodPost, path: index + action,
			params:  []param{name, codeParam("vectors", typeList, "Vectors: id, values, and optional metadata and namespace").needed()},
			payload: vectorLines, outputs: mutation,
		}
	}
	return []operation{
		write("insert", "/insert"),
		write("upsert", "/upsert"),
		{
			id: "query", method: http.MethodPost, path: index + "/query",
			params: []param{
				name,
				bodyParam("vector", typeList, "vector", "Vector to compare with").needed(),
				bodyParam("topK", typeInt, "topK", "Matches to return (default 5)"),
				bodyParam("filter", typeMap, "filter", "Filter on indexed metadata"),
				bodyParam("returnValues", typeBool, "returnValues", "Return the values of each match (default false)"),
				bodyParam("returnMetadata", typeString, "returnMetadata", "Metadata to return: none, indexed or all (default none)").oneOf("none", "indexed", "all"),
			},
			outputs: []output{
				out("matches", typeList, "result.matches", "Matches, best first: id, score, metadata, namespace, values"),
				out("count", typeInt, "result.count", "Number of matches"),
			},
		},
		{
			id: "get", method: http.MethodPost, path: index + "/get_by_ids", params: []param{name, ids},
			outputs: []output{out("vectors", typeList, "result", "Vectors: id, values, metadata, namespace")},
		},
		{id: "delete", method: http.MethodPost, path: index + "/delete_by_ids", params: []param{name, ids}, outputs: mutation},
	}
}

// vectorLines writes one vector per line, the only format the API takes.
func vectorLines(c *call) (payload, error) {
	vectors, err := c.list("vectors")
	if err != nil {
		return payload{}, err
	}
	if len(vectors) == 0 {
		return payload{}, errors.New("vectors is empty")
	}
	var lines bytes.Buffer
	encoder := json.NewEncoder(&lines)
	for _, vector := range vectors {
		if err := encoder.Encode(vector); err != nil {
			return payload{}, fmt.Errorf("encode vector: %w", err)
		}
	}
	return payload{data: lines.Bytes(), contentType: "application/x-ndjson"}, nil
}
