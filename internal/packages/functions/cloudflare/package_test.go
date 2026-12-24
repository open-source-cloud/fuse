package cloudflare_test

import (
	"context"
	"encoding/base64"
	"net/http"
	"strings"
	"testing"

	"github.com/open-source-cloud/fuse/pkg/secrets"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestJSONFunctions covers the functions that are one JSON call: what they send, and what they read
// from an answer in the shape Cloudflare documents.
func TestJSONFunctions(t *testing.T) {
	const acc = api + "/accounts/" + account
	tests := []struct {
		function string
		input    map[string]any
		method   string
		address  string
		query    string
		body     string // empty means no body
		answer   string
		want     map[string]any
	}{
		{
			function: "d1/query", input: map[string]any{"databaseId": "db", "sql": "SELECT ?", "params": []any{1.0}},
			method: "POST", address: acc + "/d1/database/db/query", body: `{"sql":"SELECT ?","params":[1]}`,
			answer: `{"success":true,"result":[{"results":[{"n":1}],"meta":{"changes":0},"success":true}]}`,
			want:   map[string]any{"rows": []any{map[string]any{"n": 1.0}}, "meta": map[string]any{"changes": 0.0}},
		},
		{
			function: "d1/batch", input: map[string]any{"databaseId": "db", "statements": `[{"sql":"DELETE FROM a"}]`},
			method: "POST", address: acc + "/d1/database/db/query", body: `{"batch":[{"sql":"DELETE FROM a"}]}`,
			answer: `{"success":true,"result":[{"success":true}]}`,
			want:   map[string]any{"results": []any{map[string]any{"success": true}}},
		},
		{
			function: "kv/list", input: map[string]any{"namespaceId": "ns", "prefix": "a/", "limit": "10"},
			method: "GET", address: acc + "/storage/kv/namespaces/ns/keys", query: "limit=10&prefix=a%2F",
			answer: `{"success":true,"result":[{"name":"a/1"}],"result_info":{"count":1,"cursor":"next"}}`,
			want:   map[string]any{"keys": []any{map[string]any{"name": "a/1"}}, "count": 1.0, "cursor": "next"},
		},
		{
			function: "kv/delete", input: map[string]any{"namespaceId": "ns", "key": "a/b c"},
			method: "DELETE", address: acc + "/storage/kv/namespaces/ns/values/a%2Fb%20c", want: map[string]any{},
		},
		{
			function: "queues/send", input: map[string]any{"queueId": "q", "body": map[string]any{"id": 9.0}, "delaySeconds": 5},
			method: "POST", address: acc + "/queues/q/messages", body: `{"body":{"id":9},"content_type":"json","delay_seconds":5}`, want: map[string]any{},
		},
		{
			function: "queues/send-batch", input: map[string]any{"queueId": "q", "messages": []any{"hi", map[string]any{"id": 9.0}}},
			method: "POST", address: acc + "/queues/q/messages/batch",
			body: `{"messages":[{"body":"hi","content_type":"text"},{"body":{"id":9},"content_type":"json"}]}`, want: map[string]any{},
		},
		{
			function: "queues/ack", input: map[string]any{"queueId": "q", "leaseIds": []any{"l1"}, "retryLeaseIds": []any{"l2"}, "retryDelaySeconds": 30},
			method: "POST", address: acc + "/queues/q/messages/ack",
			body:   `{"acks":[{"lease_id":"l1"}],"retries":[{"lease_id":"l2","delay_seconds":30}]}`,
			answer: `{"success":true,"result":{"ackCount":1,"retryCount":1}}`,
			want:   map[string]any{"acked": 1.0, "retried": 1.0},
		},
		{
			function: "vectorize/query", input: map[string]any{"index": "docs", "vector": []any{0.5, 1.0}, "topK": 3, "returnMetadata": "all"},
			method: "POST", address: acc + "/vectorize/v2/indexes/docs/query", body: `{"vector":[0.5,1],"topK":3,"returnMetadata":"all"}`,
			answer: `{"success":true,"result":{"count":1,"matches":[{"id":"a","score":0.9}]}}`,
			want:   map[string]any{"count": 1.0, "matches": []any{map[string]any{"id": "a", "score": 0.9}}},
		},
		{
			function: "vectorize/get", input: map[string]any{"index": "docs", "ids": []any{"a"}},
			method: "POST", address: acc + "/vectorize/v2/indexes/docs/get_by_ids", body: `{"ids":["a"]}`,
			answer: `{"success":true,"result":[{"id":"a"}]}`, want: map[string]any{"vectors": []any{map[string]any{"id": "a"}}},
		},
		{
			function: "vectorize/delete", input: map[string]any{"index": "docs", "ids": []any{"a"}},
			method: "POST", address: acc + "/vectorize/v2/indexes/docs/delete_by_ids", body: `{"ids":["a"]}`,
			answer: `{"success":true,"result":{"mutationId":"m"}}`, want: map[string]any{"mutationId": "m"},
		},
		{
			function: "ai/embed", input: map[string]any{"texts": []any{"a"}, "gatewayId": "gw"},
			method: "POST", address: acc + "/ai/run",
			body:   `{"model":"@cf/baai/bge-m3","input":{"text":["a"]},"options":{"gateway":{"id":"gw"}}}`,
			answer: `{"success":true,"result":{"shape":[1,2],"data":[[1,2]]}}`,
			want:   map[string]any{"vectors": []any{[]any{1.0, 2.0}}, "shape": []any{1.0, 2.0}},
		},
		{
			function: "ai/web-search", input: map[string]any{"query": "fuse", "limit": 2},
			method: "POST", address: acc + "/ai/websearch", body: `{"query":"fuse","limit":2,"options":{"gateway":{"id":"default"}}}`,
			answer: `{"items":[{"title":"t","url":"u"}],"metadata":{}}`, want: map[string]any{"items": []any{map[string]any{"title": "t", "url": "u"}}},
		},
		{
			function: "ai-search/search",
			input: map[string]any{
				"namespace": "default", "instance": "docs", "query": "q", "maxResults": 4, "filters": map[string]any{"lang": "pt"},
				"options": map[string]any{"reranking": map[string]any{"enabled": true}, "retrieval": map[string]any{"retrieval_type": "hybrid"}},
			},
			method: "POST", address: acc + "/ai-search/namespaces/default/instances/docs/search",
			body:   `{"query":"q","ai_search_options":{"reranking":{"enabled":true},"retrieval":{"retrieval_type":"hybrid","max_num_results":4,"filters":{"lang":"pt"}}}}`,
			answer: `{"success":true,"result":{"chunks":[{"id":"1"}]}}`, want: map[string]any{"chunks": []any{map[string]any{"id": "1"}}},
		},
		{
			function: "ai-search/chat", input: map[string]any{"namespace": "default", "instance": "docs", "messages": []any{map[string]any{"role": "user", "content": "q"}}},
			method: "POST", address: acc + "/ai-search/namespaces/default/instances/docs/chat/completions", body: `{"messages":[{"role":"user","content":"q"}]}`,
			answer: `{"choices":[{"message":{"role":"assistant","content":"yes"}}],"chunks":[]}`, want: map[string]any{"answer": "yes", "chunks": []any{}},
		},
		{
			function: "ai-search/delete-item", input: map[string]any{"namespace": "default", "instance": "docs", "itemId": "i"},
			method: "DELETE", address: acc + "/ai-search/namespaces/default/instances/docs/items/i", want: map[string]any{},
		},
		{
			function: "agent-memory/remember", input: map[string]any{"namespace": "n", "profile": "p", "content": "likes tea", "sessionId": "s"},
			method: "POST", address: acc + "/agent-memory/namespaces/n/profiles/p/remember", body: `{"content":"likes tea","sessionId":"s"}`,
			answer: `{"success":true,"result":{"id":"m","type":"fact","summary":"tea"}}`, want: map[string]any{"memoryId": "m", "type": "fact", "summary": "tea"},
		},
		{
			function: "agent-memory/ingest", input: map[string]any{"namespace": "n", "profile": "p", "messages": []any{map[string]any{"role": "user", "content": "hi"}}},
			method: "POST", address: acc + "/agent-memory/namespaces/n/profiles/p/ingest", body: `{"messages":[{"role":"user","content":"hi"}]}`, want: map[string]any{},
		},
		{
			function: "agent-memory/recall", input: map[string]any{"namespace": "n", "profile": "p", "query": "drinks", "responseLength": "short"},
			method: "POST", address: acc + "/agent-memory/namespaces/n/profiles/p/recall", body: `{"query":"drinks","responseLength":"short"}`,
			answer: `{"success":true,"result":{"answer":"tea","count":1,"candidates":[{"id":"m"}]}}`,
			want:   map[string]any{"answer": "tea", "count": 1.0, "memories": []any{map[string]any{"id": "m"}}},
		},
		{
			function: "agent-memory/list", input: map[string]any{"namespace": "n", "profile": "p", "sessionId": "s", "limit": 5},
			method: "GET", address: acc + "/agent-memory/namespaces/n/profiles/p/memories", query: "per_page=5&session_id=s",
			answer: `{"success":true,"result":[],"result_info":{"cursor":"c"}}`, want: map[string]any{"memories": []any{}, "cursor": "c"},
		},
		{
			function: "agent-memory/forget", input: map[string]any{"namespace": "n", "profile": "p", "memoryId": "m"},
			method: "DELETE", address: acc + "/agent-memory/namespaces/n/profiles/p/memories/m", want: map[string]any{},
		},
		{
			function: "images/get", input: map[string]any{"imageId": "a/b"},
			method: "GET", address: acc + "/images/v1/a%2Fb",
			answer: `{"success":true,"result":{"id":"a/b","variants":["https://v"],"filename":"b.png","uploaded":"2026-01-01T00:00:00Z"}}`,
			want:   map[string]any{"imageId": "a/b", "variants": []any{"https://v"}, "name": "b.png", "uploaded": "2026-01-01T00:00:00Z"},
		},
		{
			function: "images/list", input: map[string]any{"limit": 10, "cursor": "c"},
			method: "GET", address: acc + "/images/v2", query: "continuation_token=c&per_page=10",
			answer: `{"success":true,"result":{"images":[],"continuation_token":"d"}}`, want: map[string]any{"images": []any{}, "cursor": "d"},
		},
		{function: "images/delete", input: map[string]any{"imageId": "i"}, method: "DELETE", address: acc + "/images/v1/i", want: map[string]any{}},
		{
			function: "stream/upload-from-url", input: map[string]any{"url": "https://e.com/v.mp4", "metadata": map[string]any{"name": "v"}, "requireSignedUrls": true},
			method: "POST", address: acc + "/stream/copy", body: `{"input":"https://e.com/v.mp4","meta":{"name":"v"},"requireSignedURLs":true}`,
			answer: `{"success":true,"result":{"uid":"u","readyToStream":false,"status":{"state":"queued"},"duration":-1}}`,
			want:   map[string]any{"videoId": "u", "ready": false, "status": map[string]any{"state": "queued"}, "duration": -1.0},
		},
		{
			function: "stream/direct-upload", input: map[string]any{"maxDurationSeconds": 60},
			method: "POST", address: acc + "/stream/direct_upload", body: `{"maxDurationSeconds":60}`,
			answer: `{"success":true,"result":{"uid":"u","uploadURL":"https://up"}}`, want: map[string]any{"videoId": "u", "uploadUrl": "https://up"},
		},
		{
			function: "stream/get", input: map[string]any{"videoId": "u"}, method: "GET", address: acc + "/stream/u",
			answer: `{"success":true,"result":{"uid":"u","readyToStream":true}}`, want: map[string]any{"videoId": "u", "ready": true},
		},
		{
			function: "stream/list", input: map[string]any{"status": "ready", "limit": 2}, method: "GET", address: acc + "/stream", query: "limit=2&status=ready",
			answer: `{"success":true,"result":[{"uid":"u"}]}`, want: map[string]any{"videos": []any{map[string]any{"uid": "u"}}},
		},
		{function: "stream/delete", input: map[string]any{"videoId": "u"}, method: "DELETE", address: acc + "/stream/u", want: map[string]any{}},
		{
			function: "dns/list", input: map[string]any{"zoneId": "z", "name": "www.example.com", "type": "A"},
			method: "GET", address: api + "/zones/z/dns_records", query: "name.exact=www.example.com&type=A",
			answer: `{"success":true,"result":[{"id":"r"}],"result_info":{"count":1,"total_count":1}}`,
			want:   map[string]any{"records": []any{map[string]any{"id": "r"}}, "count": 1.0, "total": 1.0},
		},
		{
			function: "dns/create", input: map[string]any{"zoneId": "z", "type": "A", "name": "a.example.com", "content": "192.0.2.1", "proxied": false, "ttl": 60},
			method: "POST", address: api + "/zones/z/dns_records", body: `{"type":"A","name":"a.example.com","content":"192.0.2.1","proxied":false,"ttl":60}`,
			answer: `{"success":true,"result":{"id":"r"}}`, want: map[string]any{"recordId": "r", "record": map[string]any{"id": "r"}},
		},
		{
			function: "dns/update", input: map[string]any{"zoneId": "z", "recordId": "r", "content": "192.0.2.2"},
			method: "PATCH", address: api + "/zones/z/dns_records/r", body: `{"content":"192.0.2.2"}`,
			answer: `{"success":true,"result":{"id":"r"}}`, want: map[string]any{"recordId": "r", "record": map[string]any{"id": "r"}},
		},
		{function: "dns/delete", input: map[string]any{"zoneId": "z", "recordId": "r"}, method: "DELETE", address: api + "/zones/z/dns_records/r", want: map[string]any{}},
		{
			function: "cache/purge", input: map[string]any{"zoneId": "z", "urls": []any{"https://e.com/a"}, "everything": false},
			method: "POST", address: api + "/zones/z/purge_cache", body: `{"files":["https://e.com/a"]}`, want: map[string]any{},
		},
		{
			function: "url-scanner/scan", input: map[string]any{"url": "https://e.com"},
			method: "POST", address: acc + "/urlscanner/v2/scan", body: `{"url":"https://e.com","visibility":"Unlisted"}`,
			answer: `{"uuid":"s","result":"https://radar"}`, want: map[string]any{"scanId": "s", "page": "https://radar"},
		},
		{
			function: "url-scanner/result", input: map[string]any{"scanId": "s"}, method: "GET", address: acc + "/urlscanner/v2/result/s",
			answer: `{"verdicts":{"overall":{"malicious":true}},"page":{"url":"u"},"data":{}}`,
			want: map[string]any{
				"ready": true, "malicious": true, "page": map[string]any{"url": "u"},
				"verdicts": map[string]any{"overall": map[string]any{"malicious": true}},
			},
		},
		{
			function: "url-scanner/search", input: map[string]any{"query": "page.domain:e.com", "limit": 1},
			method: "GET", address: acc + "/urlscanner/v2/search", query: "q=page.domain%3Ae.com&size=1",
			answer: `{"results":[]}`, want: map[string]any{"scans": []any{}},
		},
		{
			function: "workflows/start", input: map[string]any{"workflow": "w", "instanceId": "i", "params": map[string]any{"a": 1.0}},
			method: "POST", address: acc + "/workflows/w/instances", body: `{"instance_id":"i","params":"{\"a\":1}"}`,
			answer: `{"success":true,"result":{"id":"i","status":"queued"}}`, want: map[string]any{"instanceId": "i", "status": "queued"},
		},
		{
			function: "workflows/status", input: map[string]any{"workflow": "w", "instanceId": "i"},
			method: "GET", address: acc + "/workflows/w/instances/i",
			answer: `{"success":true,"result":{"status":"complete","output":"ok","steps":[]}}`, want: map[string]any{"status": "complete", "output": "ok", "steps": []any{}},
		},
		{
			function: "workflows/send-event", input: map[string]any{"workflow": "w", "instanceId": "i", "eventType": "paid", "payload": map[string]any{"id": 1.0}},
			method: "POST", address: acc + "/workflows/w/instances/i/events/paid", body: `{"id":1}`, want: map[string]any{},
		},
		{
			function: "workflows/set-status", input: map[string]any{"workflow": "w", "instanceId": "i", "action": "pause"},
			method: "PATCH", address: acc + "/workflows/w/instances/i/status", body: `{"status":"pause"}`,
			answer: `{"success":true,"result":{"status":"paused"}}`, want: map[string]any{"status": "paused"},
		},
		{
			function: "pipelines/send", input: map[string]any{"streamId": "abc123", "records": []any{map[string]any{"a": 1.0}}},
			method: "POST", address: "https://abc123.ingest.cloudflare.com", body: `[{"a":1}]`, want: map[string]any{},
		},
		{
			function: "k2/send", input: map[string]any{"streamId": "abc123", "records": []any{"hi", map[string]any{"a": 1.0}}, "headers": map[string]any{"type": "t"}},
			method: "POST", address: "https://abc123.k2.cloudflarestorage.com/produce",
			body:   `{"records":[{"content":"aGk=","headers":{"type":"t"}},{"content":"eyJhIjoxfQ==","headers":{"type":"t"}}]}`,
			answer: `{"success":true}`, want: map[string]any{},
		},
		{
			function: "basin-sql/query", input: map[string]any{"bucket": "lake", "sql": "SELECT 1"},
			method: "POST", address: "https://api.sql.cloudflarestorage.com/api/v1/accounts/" + account + "/basin-sql/query/lake", body: `{"query":"SELECT 1"}`,
			answer: `{"success":true,"result":{"rows":[]}}`,
			want:   map[string]any{"response": map[string]any{"success": true, "result": map[string]any{"rows": []any{}}}},
		},
		{
			function: "analytics/graphql", input: map[string]any{"query": "{viewer{x}}", "variables": map[string]any{"z": "1"}},
			method: "POST", address: api + "/graphql", body: `{"query":"{viewer{x}}","variables":{"z":"1"}}`,
			answer: `{"data":{"viewer":{}},"errors":null}`, want: map[string]any{"data": map[string]any{"viewer": map[string]any{}}},
		},
		{
			function: "flagship/evaluate", input: map[string]any{"appId": "a", "flag": "new", "context": map[string]any{"plan": "pro"}},
			method: "POST", address: acc + "/flagship/apps/a/evaluate", body: `{"flagKey":"new","context":{"plan":"pro"}}`,
			answer: `{"flagKey":"new","value":false,"variant":"off","reason":"DEFAULT"}`, want: map[string]any{"value": false, "variant": "off", "reason": "DEFAULT"},
		},
		{
			function: "api/request", input: map[string]any{"path": "/accounts/{accountId}/pages/projects", "query": map[string]any{"page": 2}},
			method: "GET", address: acc + "/pages/projects", query: "page=2",
			answer: `{"success":true,"result":[1],"result_info":{"page":2}}`, want: map[string]any{"result": []any{1.0}, "resultInfo": map[string]any{"page": 2.0}},
		},
		{
			function: "api/request", input: map[string]any{"method": "patch", "path": "/zones/z/settings/ssl", "body": map[string]any{"value": "strict"}},
			method: "PATCH", address: api + "/zones/z/settings/ssl", body: `{"value":"strict"}`,
			answer: `{"success":true,"result":null}`, want: map[string]any{"result": nil},
		},
	}
	for _, tt := range tests {
		t.Run(tt.function, func(t *testing.T) {
			f := newFake(t)
			if tt.answer != "" {
				f.answers = []answer{{body: tt.answer}}
			}

			got := f.ok(tt.function, tt.input)

			require.Len(t, f.calls, 1)
			call := f.last()
			assert.Equal(t, tt.method, call.method)
			assert.Equal(t, tt.address, call.address)
			assert.Equal(t, tt.query, call.query.Encode())
			assert.Equal(t, "Bearer "+token, call.header.Get("Authorization"))
			if tt.body == "" {
				assert.Empty(t, call.body)
			} else {
				assert.JSONEq(t, tt.body, call.body)
			}
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestKVGet(t *testing.T) {
	in := map[string]any{"namespaceId": "ns", "key": "k"}

	f := newFake(t, answer{contentType: "application/octet-stream", body: "hello"})
	got := f.ok("kv/get", in)
	assert.Equal(t, true, got["found"])
	assert.Equal(t, "hello", got["content"])

	f = newFake(t, answer{status: 404, body: `{"success":false,"errors":[{"code":10009,"message":"key not found"}]}`})
	assert.Equal(t, map[string]any{"found": false}, f.ok("kv/get", in))

	f = newFake(t, answer{status: 404, body: `{"success":false,"errors":[{"code":10013,"message":"namespace not found"}]}`})
	assert.Contains(t, f.fails("kv/get", in), "namespace not found")

	big := answer{contentType: "application/octet-stream", body: strings.Repeat("\xff", 2<<20)}
	assert.Contains(t, newFake(t, big).fails("kv/get", in), "1 MiB")
	f = newFake(t, big)
	assert.Equal(t, "v.bin", f.ok("kv/get", map[string]any{"namespaceId": "ns", "key": "k", "file": "v.bin"})["file"])
	saved, err := f.store.Get(context.Background(), "v.bin")
	require.NoError(t, err)
	assert.Len(t, saved, 2<<20)
}

func TestKVPut(t *testing.T) {
	f := newFake(t)
	f.ok("kv/put", map[string]any{"namespaceId": "ns", "key": "k", "value": "v", "expirationTtl": 60})
	assert.Equal(t, "v", f.last().body)
	assert.Equal(t, "60", f.last().query.Get("expiration_ttl"))

	f.ok("kv/put", map[string]any{"namespaceId": "ns", "key": "k", "value": map[string]any{"a": 1}, "metadata": map[string]any{"by": "fuse"}})
	form := f.last().form(t)
	assert.JSONEq(t, `{"by":"fuse"}`, form["metadata"])
	assert.Equal(t, `value|application/octet-stream|{"a":1}`, form["value"])

	assert.Contains(t, f.fails("kv/put", map[string]any{"namespaceId": "ns", "key": "k"}), "value or file is required")
}

func TestQueuesPull_DecodesJSONBodies(t *testing.T) {
	encoded := base64.StdEncoding.EncodeToString([]byte(`{"id":9}`))
	f := newFake(t, answer{body: `{"success":true,"result":{"message_backlog_count":4,"messages":[
		{"id":"1","body":"` + encoded + `","lease_id":"l1","attempts":1,"timestamp_ms":5,"metadata":{"CF-Content-Type":"json"}},
		{"id":"2","body":"plain","lease_id":"l2","attempts":1,"timestamp_ms":6,"metadata":{"CF-Content-Type":"text"}}]}}`})

	got := f.ok("queues/pull", map[string]any{"queueId": "q", "batchSize": 2})

	assert.JSONEq(t, `{"batch_size":2}`, f.last().body)
	assert.Equal(t, 2, got["count"])
	assert.Equal(t, 4.0, got["backlog"])
	assert.Equal(t, []any{"l1", "l2"}, got["leaseIds"])
	messages := got["messages"].([]any)
	assert.Equal(t, map[string]any{"id": 9.0}, messages[0].(map[string]any)["body"])
	assert.Equal(t, "plain", messages[1].(map[string]any)["body"])
}

func TestVectorizeWrite_SendsOneVectorPerLine(t *testing.T) {
	for _, function := range []string{"insert", "upsert"} {
		f := newFake(t, answer{body: `{"success":true,"result":{"mutationId":"m"}}`})

		got := f.ok("vectorize/"+function, map[string]any{"index": "docs", "vectors": []any{
			map[string]any{"id": "a", "values": []any{1.0}}, map[string]any{"id": "b", "values": []any{2.0}},
		}})

		assert.Equal(t, "m", got["mutationId"])
		assert.True(t, strings.HasSuffix(f.last().address, "/docs/"+function))
		assert.Equal(t, "application/x-ndjson", f.last().header.Get("Content-Type"))
		assert.Equal(t, "{\"id\":\"a\",\"values\":[1]}\n{\"id\":\"b\",\"values\":[2]}\n", f.last().body)
	}
}

func TestAIRun(t *testing.T) {
	ctx := context.Background()
	png := "\x89PNG\r\n\x1a\nrest"

	f := newFake(t, answer{body: `{"success":true,"result":{"response":"hi"}}`})
	_, err := f.store.Put(ctx, "a.mp3", []byte("sound"))
	require.NoError(t, err)
	got := f.ok("ai/run", map[string]any{"model": "@cf/m", "input": map[string]any{"lang": "pt"}, "inputFile": "a.mp3", "inputFileField": "audio"})
	assert.Equal(t, map[string]any{"response": "hi"}, got["result"])
	assert.JSONEq(t, `{"model":"@cf/m","input":{"lang":"pt","audio":"c291bmQ="}}`, f.last().body)
	assert.Contains(t, f.fails("ai/run", map[string]any{"model": "@cf/m", "inputFile": "a.mp3"}), "inputFileField")

	for name, a := range map[string]answer{
		"bytes":          {contentType: "image/png", body: png},
		"base64 in JSON": {body: `{"success":true,"result":{"image":"` + base64.StdEncoding.EncodeToString([]byte(png)) + `"}}`},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t, a)
			got := f.ok("ai/run", map[string]any{"model": "@cf/m", "file": "out.png"})
			assert.Equal(t, "image/png", got["contentType"])
			saved, err := f.store.Get(ctx, "out.png")
			require.NoError(t, err)
			assert.Equal(t, png, string(saved))
		})
	}
}

func TestToMarkdown(t *testing.T) {
	f := newFake(t, answer{body: `{"success":true,"result":[{"name":"a.csv","format":"markdown","mimeType":"text/csv","tokens":3,"data":"|a|"}]}`})
	got := f.ok("ai/to-markdown", map[string]any{"content": "a", "name": "a.csv"})
	assert.Equal(t, "|a|", got["markdown"])
	assert.True(t, strings.HasPrefix(f.last().form(t)["files"], "a.csv|"))

	f = newFake(t, answer{body: `{"success":true,"result":[{"name":"a.csv","format":"error","error":"bad file"}]}`})
	assert.Contains(t, f.fails("ai/to-markdown", map[string]any{"content": "a"}), "bad file")
}

func TestUploads(t *testing.T) {
	f := newFake(t, answer{body: `{"success":true,"result":{"id":"x","status":"queued","uploadURL":"https://up"}}`})
	_, err := f.store.Put(context.Background(), "docs/logo.png", []byte("img"))
	require.NoError(t, err)

	got := f.ok("images/upload", map[string]any{"file": "docs/logo.png", "id": "logo", "metadata": map[string]any{"a": "b"}, "requireSignedUrls": true})
	assert.Equal(t, "x", got["imageId"])
	assert.Equal(t, map[string]string{"file": "logo.png|image/png|img", "id": "logo", "metadata": `{"a":"b"}`, "requireSignedURLs": "true"}, f.last().form(t))

	f.ok("images/upload", map[string]any{"url": "https://e.com/a.png"})
	assert.Equal(t, map[string]string{"url": "https://e.com/a.png"}, f.last().form(t))
	assert.Contains(t, f.fails("images/upload", map[string]any{"url": "https://e.com", "file": "docs/logo.png"}), "not both")
	assert.Contains(t, f.fails("images/upload", nil), "set url or a file")

	assert.Equal(t, "https://up", f.ok("images/direct-upload", map[string]any{"expiry": "2026-01-01T00:00:00Z"})["uploadUrl"])
	assert.Equal(t, map[string]string{"expiry": "2026-01-01T00:00:00Z"}, f.last().form(t))

	got = f.ok("ai-search/upload", map[string]any{"namespace": "default", "instance": "docs", "file": "docs/logo.png", "wait": true})
	assert.Equal(t, map[string]any{"itemId": "x", "status": "queued"}, got)
	assert.Equal(t, map[string]string{"file": "logo.png|image/png|img", "wait_for_completion": "true"}, f.last().form(t))
}

func TestDownloads(t *testing.T) {
	for function, input := range map[string]map[string]any{
		"images/download": {"imageId": "i"}, "url-scanner/screenshot": {"scanId": "s"},
	} {
		f := newFake(t, answer{contentType: "image/png", body: "\x89PNG"})
		got := f.ok(function, input)
		assert.Equal(t, base64.StdEncoding.EncodeToString([]byte("\x89PNG")), got["contentBase64"], function)
		assert.Equal(t, 4, got["size"])
	}
}

func TestPurge_NeedsOneTarget(t *testing.T) {
	f := newFake(t)
	assert.Contains(t, f.fails("cache/purge", map[string]any{"zoneId": "z"}), "exactly one")
	assert.Contains(t, f.fails("cache/purge", map[string]any{"zoneId": "z", "tags": []any{"a"}, "everything": true}), "exactly one")
	assert.Empty(t, f.calls)
}

func TestTurnstileVerify(t *testing.T) {
	in := map[string]any{"secretKey": "s", "token": "t"}

	f := newFake(t, answer{body: `{"success":true,"hostname":"e.com","error-codes":[]}`})
	got := f.ok("turnstile/verify", in)
	assert.Equal(t, true, got["valid"])
	assert.Equal(t, "https://challenges.cloudflare.com/turnstile/v0/siteverify", f.last().address)
	assert.JSONEq(t, `{"secret":"s","response":"t"}`, f.last().body)
	assert.Empty(t, f.last().header.Get("Authorization"))

	f = newFake(t, answer{body: `{"success":false,"error-codes":["timeout-or-duplicate"]}`})
	got = f.ok("turnstile/verify", in)
	assert.Equal(t, false, got["valid"])
	assert.Equal(t, []any{"timeout-or-duplicate"}, got["errors"])

	f = newFake(t, answer{body: `{"success":false,"error-codes":["invalid-input-secret"]}`})
	assert.Contains(t, f.fails("turnstile/verify", in), "invalid-input-secret")
}

func TestURLScannerResult_NotReady(t *testing.T) {
	f := newFake(t, answer{status: 404, body: `{"message":"not found"}`})
	assert.Equal(t, map[string]any{"ready": false}, f.ok("url-scanner/result", map[string]any{"scanId": "s"}))
}

func TestAnalytics(t *testing.T) {
	f := newFake(t, answer{body: `{"data":[{"n":1}],"meta":[],"rows":1}`})
	got := f.ok("analytics/sql", map[string]any{"sql": "SELECT 1 AS n;"})
	assert.Equal(t, "SELECT 1 AS n\nFORMAT JSON", f.last().body)
	assert.Equal(t, 1.0, got["count"])
	f.ok("analytics/sql", map[string]any{"sql": "SELECT 1 format json"})
	assert.Equal(t, "SELECT 1 format json", f.last().body)

	f = newFake(t, answer{body: `{"data":null,"errors":[{"message":"unknown field"}]}`})
	assert.Contains(t, f.fails("analytics/graphql", map[string]any{"query": "{x}"}), "unknown field")
}

func TestRequest_StaysInsideTheAPI(t *testing.T) {
	f := newFake(t)
	for _, path := range []string{
		"", "zones", "//evil.example", "https://evil.example", "/zones/../../x", "/zones/%2e%2e/x", "/zones?a=b", "/zones#a", `/a\b`, "/{other}/x", "/zones/",
	} {
		f.fails("api/request", map[string]any{"path": path})
	}
	f.fails("api/request", map[string]any{"path": "/zones", "method": "CONNECT"})
	f.fails("api/request", map[string]any{"path": "/accounts/{accountId}/x", "accountId": ".."})
	assert.Empty(t, f.calls)
}

func TestRequest_File(t *testing.T) {
	f := newFake(t, answer{contentType: "text/plain", body: "zone file"})
	got := f.ok("api/request", map[string]any{"path": "/zones/z/dns_records/export", "file": "zone.txt"})
	assert.Equal(t, "zone.txt", got["file"])
}

func TestInputs_CannotChangeTheAddress(t *testing.T) {
	f := newFake(t)
	for function, input := range map[string]map[string]any{
		"d1/query":       {"databaseId": "..", "sql": "x"},
		"kv/delete":      {"namespaceId": "ns", "key": ".."},
		"pipelines/send": {"streamId": "evil.example/", "records": []any{1}},
		"k2/send":        {"streamId": "evil.example#", "records": []any{1}},
		"r2/list":        {"bucket": "b", "accountId": "evil.example/"},
	} {
		assert.Contains(t, f.fails(function, input), "invalid value", function)
	}
	assert.Empty(t, f.calls)
}

func TestErrors(t *testing.T) {
	in := map[string]any{"databaseId": "db", "sql": "x"}
	for body, want := range map[string]string{
		`{"success":false,"errors":[{"code":7500,"message":"syntax error"}]}`: "HTTP 400: 7500 syntax error",
		`{"success":false,"error":{"code":10211,"message":"busy"}}`:           "HTTP 400: 10211 busy",
		`{"error":"plain"}`: "HTTP 400: plain",
		``:                  "HTTP 400: Bad Request",
	} {
		assert.Contains(t, newFake(t, answer{status: 400, body: body}).fails("d1/query", in), want)
	}
	assert.Contains(t, newFake(t, answer{body: `{"success":false,"errors":[{"code":1,"message":"no"}]}`}).fails("d1/query", in), "1 no")
	assert.Contains(t, newFake(t, answer{body: `<html>`}).fails("d1/query", in), "not JSON")
	assert.Contains(t, newFake(t, answer{body: strings.Repeat(" ", 11<<20)}).fails("d1/query", in), "too large")

	f := newFake(t)
	assert.Contains(t, f.fails("d1/query", map[string]any{"databaseId": "db"}), "sql is required")
	assert.Contains(t, f.fails("d1/query", map[string]any{"databaseId": "db", "sql": "x", "params": "no"}), "params must be")
	assert.Contains(t, f.fails("d1/query", map[string]any{"databaseId": "db", "sql": "x", "apiToken": ""}), "apiToken is required")
	assert.Contains(t, f.fails("d1/query", map[string]any{"databaseId": "db", "sql": "x", "accountId": ""}), "accountId is required")
	assert.Empty(t, f.calls)
}

func TestSecretsInsideInputsAreSent(t *testing.T) {
	f := newFake(t)
	f.ok("d1/query", map[string]any{"databaseId": "db", "sql": "x", "params": []any{secrets.NewSecretValue("plain")}, "apiToken": secrets.NewSecretValue(token)})
	assert.JSONEq(t, `{"sql":"x","params":["plain"]}`, f.last().body)
	assert.Equal(t, "Bearer "+token, f.last().header.Get("Authorization"))
}

func TestR2(t *testing.T) {
	verified := answer{body: `{"success":true,"result":{"id":"tokenid","status":"active"}}`}
	object := answer{contentType: "text/plain", body: "data"}

	t.Run("uses the API token as S3 keys and asks for its id once", func(t *testing.T) {
		f := newFake(t, verified, object)
		in := map[string]any{"bucket": "b", "key": "a/x.txt"}
		assert.Equal(t, "data", f.ok("r2/get", in)["content"])
		f.ok("r2/get", in)

		require.Len(t, f.calls, 3)
		assert.Equal(t, api+"/user/tokens/verify", f.calls[0].address)
		assert.Equal(t, "https://acc123.r2.cloudflarestorage.com/b/a/x.txt", f.calls[1].address)
		assert.Contains(t, f.calls[1].header.Get("Authorization"), "Credential=tokenid/")
		assert.NotContains(t, f.calls[1].header.Get("Authorization"), token)
	})
	t.Run("asks the account when the token is not a user's", func(t *testing.T) {
		f := newFake(t, answer{status: 401, body: `{"success":false,"errors":[{"code":1000,"message":"Invalid API Token"}]}`}, verified, object)
		f.ok("r2/get", map[string]any{"bucket": "b", "key": "k"})
		assert.Equal(t, api+"/accounts/acc123/tokens/verify", f.calls[1].address)
	})
	t.Run("puts, lists and deletes with S3 keys in a jurisdiction", func(t *testing.T) {
		f := newFake(t, answer{contentType: "application/xml", body: `<ListBucketResult><Contents><Key>k</Key><Size>4</Size></Contents></ListBucketResult>`})
		in := map[string]any{"bucket": "b", "key": "k", "content": "data", "accessKeyId": "ak", "secretAccessKey": "sk", "jurisdiction": "eu"}
		f.ok("r2/put", in)
		assert.Equal(t, http.MethodPut, f.last().method)
		assert.Equal(t, "https://acc123.eu.r2.cloudflarestorage.com/b/k", f.last().address)
		assert.Equal(t, "data", f.last().body)
		assert.Equal(t, 1, f.ok("r2/list", in)["count"])
		f.ok("r2/delete", in)
		assert.Equal(t, http.MethodDelete, f.last().method)
	})
	t.Run("signs a URL", func(t *testing.T) {
		f := newFake(t)
		got := f.ok("r2/signed-url", map[string]any{"bucket": "b", "key": "k", "accessKeyId": "ak", "secretAccessKey": "sk", "method": "PUT"})
		assert.Contains(t, got["url"], "https://acc123.r2.cloudflarestorage.com/b/k?")
		assert.NotContains(t, got["url"], "checksum")
		assert.Empty(t, f.calls)
	})
	t.Run("refuses missing credentials and an unknown jurisdiction", func(t *testing.T) {
		f := newFake(t)
		assert.Contains(t, f.fails("r2/get", map[string]any{"bucket": "b", "key": "k", "apiToken": ""}), "credentials are required")
		assert.Contains(t, f.fails("r2/get", map[string]any{"bucket": "b", "key": "k", "jurisdiction": "x.evil"}), "jurisdiction must be")
		assert.Empty(t, f.calls)
	})
}
