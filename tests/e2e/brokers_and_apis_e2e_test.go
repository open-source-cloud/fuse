//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	amqp "github.com/rabbitmq/amqp091-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/open-source-cloud/fuse/pkg/fuse"
)

// These tests cover brokers, imported APIs and model providers. The brokers are real servers. The API
// and the models are servers of the test, which the engine reaches through the host:
//
//	E2E_BROKERS=1    Kafka, RabbitMQ and NATS of the e2e profile are running
//	E2E_HOST         the machine of the test as the engine sees it
//	E2E_MODEL_ADDR   where the test listens as a model provider, the LLM_*_BASE_URL of the engine

// broker is a queue that exists on a real server, with a way to publish to it.
type broker struct {
	trigger fuse.QueueTrigger
	fields  map[string]string
	ready   func() bool
	publish func(t *testing.T, id, body string)
	// repeats is whether publish with an id used before is the same message again.
	repeats bool
}

func newRabbitMQ(t *testing.T, name string) broker {
	conn, err := amqp.Dial("amqp://guest:guest@localhost:5672/")
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	channel, err := conn.Channel()
	require.NoError(t, err)
	_, err = channel.QueueDeclare(name, true, false, false, false, amqp.Table{"x-queue-type": "quorum"})
	require.NoError(t, err)
	return broker{
		trigger: fuse.QueueTrigger{Driver: "rabbitmq", Endpoint: "amqp://rabbitmq:5672/", Queue: name},
		fields:  map[string]string{"username": "guest", "password": "guest"},
		publish: func(t *testing.T, id, body string) {
			require.NoError(t, channel.PublishWithContext(t.Context(), "", name, false, false, amqp.Publishing{
				MessageId: id, Body: []byte(body), Headers: amqp.Table{"source": "shop"},
			}))
		},
		repeats: true,
	}
}

func newNATS(t *testing.T, name string) broker {
	conn, err := nats.Connect("nats://fuse:fuse@localhost:4222")
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn)
	require.NoError(t, err)
	stream, err := js.CreateStream(t.Context(), jetstream.StreamConfig{Name: name, Subjects: []string{name + ".>"}})
	require.NoError(t, err)
	_, err = stream.CreateConsumer(t.Context(), jetstream.ConsumerConfig{
		Durable: "fuse", AckPolicy: jetstream.AckExplicitPolicy, AckWait: time.Minute,
	})
	require.NoError(t, err)
	return broker{
		trigger: fuse.QueueTrigger{Driver: "nats", Endpoint: "nats://nats:4222", Queue: name, Subscription: "fuse"},
		fields:  map[string]string{"username": "fuse", "password": "fuse"},
		publish: func(t *testing.T, _, body string) {
			_, err := js.PublishMsg(t.Context(), &nats.Msg{
				Subject: name + ".new", Data: []byte(body), Header: nats.Header{"source": {"shop"}},
			})
			require.NoError(t, err)
		},
	}
}

func newKafka(t *testing.T, name string) broker {
	client, err := kgo.NewClient(kgo.SeedBrokers("localhost:9094"))
	require.NoError(t, err)
	t.Cleanup(client.Close)
	admin, group := kadm.NewClient(client), name+"-group"
	_, err = admin.CreateTopic(t.Context(), 3, 1, nil, name)
	require.NoError(t, err)
	return broker{
		trigger: fuse.QueueTrigger{Driver: "kafka", Endpoint: "kafka:19092", Queue: name, Subscription: group},
		// A new group starts with the messages that arrive after it.
		ready: func() bool {
			offsets, err := admin.FetchOffsets(context.Background(), group)
			return err == nil && len(offsets[name]) == 3
		},
		publish: func(t *testing.T, id, body string) {
			require.NoError(t, client.ProduceSync(t.Context(), &kgo.Record{
				Topic: name, Key: []byte(id), Value: []byte(body), Headers: []kgo.RecordHeader{{Key: "source", Value: []byte("shop")}},
			}).FirstErr())
		},
	}
}

// Each message starts one run. Kafka is read by every node. The secrets of this stack are in the
// memory of the node that took them, so the brokers with a credential are read by that node only.
func TestE2E_queueTrigger_brokersStartOneRunPerMessage(t *testing.T) {
	requireEnv(t, "E2E_BROKERS")
	const messages = 12
	for driver, open := range map[string]func(*testing.T, string) broker{"rabbitmq": newRabbitMQ, "nats": newNATS, "kafka": newKafka} {
		t.Run(driver, func(t *testing.T) {
			t.Parallel()
			b, c, since := open(t, "orders-"+uuid.NewString()), featureClient(t), time.Now().Add(-time.Second)
			schema := chain("broker-"+driver, step{"next", fnNil, nil})
			schema.TriggerConfig = &fuse.TriggerConfig{Type: "queue", Queue: &b.trigger}
			if b.fields != nil {
				b.trigger.Credential = "e2e-" + driver
				_, err := c.UpsertCredential(t.Context(), b.trigger.Credential, "", fuse.UpsertCredentialRequest{Type: driver, Fields: b.fields})
				require.NoError(t, err)
			}
			_, err := c.UpsertSchema(t.Context(), schema.ID, schema)
			require.NoError(t, err)
			if b.ready != nil {
				require.Eventually(t, b.ready, timeout, 500*time.Millisecond, "the consumer group starts")
			}

			want := make([]string, 0, messages)
			for range messages {
				id := uuid.NewString() // an id counts once per schema, also after this test
				want = append(want, id)
				b.publish(t, id, `{"orderId":"`+id+`"}`)
				if b.repeats {
					b.publish(t, id, `{"orderId":"`+id+`"}`)
				}
			}

			var runs []fuse.ExecutionSummary
			require.Eventually(t, func() bool { runs = newestRuns(t, schema.ID, since); return len(runs) >= messages },
				timeout, 500*time.Millisecond, "one run per message")
			got := make([]string, 0, messages)
			for _, r := range runs {
				in := received(t, waitTrace(t, r.WorkflowID, finished))
				got = append(got, in["body"].(map[string]any)["orderId"].(string))
				assert.Equal(t, driver, in["driver"])
				assert.Equal(t, "shop", in["attributes"].(map[string]any)["source"])
			}
			assert.ElementsMatch(t, want, got)
			time.Sleep(3 * time.Second)
			assert.Len(t, newestRuns(t, schema.ID, since), messages, "no message starts a second run")
		})
	}
}

// hostServer starts a server on all addresses of the test's machine, so the engine can reach it.
func hostServer(t *testing.T, address string, handler http.Handler) (port int) {
	t.Helper()
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", address)
	require.NoError(t, err)
	server := httptest.NewUnstartedServer(handler)
	_ = server.Listener.Close()
	server.Listener = listener
	server.Start()
	t.Cleanup(server.Close)
	return listener.Addr().(*net.TCPAddr).Port
}

const uploadAPI = `{
  "openapi": "3.0.3", "info": {"title": "Archive", "version": "1"},
  "servers": [{"url": "%s"}],
  "paths": {"/scans": {"post": {
    "operationId": "sendScan", "security": [{"oauth": ["scans.write"]}],
    "requestBody": {"required": true, "content": {"multipart/form-data": {"schema": {
      "type": "object", "required": ["file"],
      "properties": {"file": {"type": "string", "format": "binary"}, "title": {"type": "string"}}}}}},
    "responses": {"200": {"description": "ok"}}}}},
  "components": {"securitySchemes": {"oauth": {"type": "oauth2", "flows": {
    "clientCredentials": {"tokenUrl": "/token", "scopes": {"scans.write": "Send"}}}}}}
}`

// An API described in OpenAPI becomes a package that gets its own token and sends a stored file.
func TestE2E_feature_openapi_sendsAStoredFileWithItsOwnToken(t *testing.T) {
	t.Parallel()
	host, secret := requireEnv(t, "E2E_HOST"), uuid.NewString()
	var tokens []string
	var mu sync.Mutex
	api := http.NewServeMux()
	api.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		id, password, ok := r.BasicAuth()
		if !ok {
			id, password = r.FormValue("client_id"), r.FormValue("client_secret")
		}
		if id != "archive" || password != secret || r.FormValue("grant_type") != "client_credentials" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		mu.Lock()
		tokens = append(tokens, "token-"+uuid.NewString())
		token := tokens[len(tokens)-1]
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"access_token":%q,"token_type":"Bearer","expires_in":3600}`, token)
	})
	api.HandleFunc("POST /scans", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		allowed := len(tokens) > 0 && r.Header.Get("Authorization") == "Bearer "+tokens[len(tokens)-1]
		mu.Unlock()
		file, header, err := r.FormFile("file")
		if !allowed || err != nil {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		data, _ := io.ReadAll(file)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"name": header.Filename, "content": string(data), "title": r.FormValue("title")})
	})
	address := fmt.Sprintf("http://%s:%d", host, hostServer(t, ":0", api))
	c := featureClient(t)
	_, err := c.ImportOpenAPI(t.Context(), fuse.ImportOpenAPIRequest{PackageID: "e2e/archive", Spec: json.RawMessage(fmt.Sprintf(uploadAPI, address))})
	require.NoError(t, err)
	deletePackageAfter(t, c, "e2e/archive")
	_, err = c.UpsertCredential(t.Context(), "e2e-archive", "", fuse.UpsertCredentialRequest{
		Type: "oauth", Fields: map[string]string{"clientId": "archive", "clientSecret": secret},
	})
	require.NoError(t, err)

	send := func(title string) inputs {
		return inputs{
			"file": from("write.file"), "title": title,
			"oauthClient": "{{credential:e2e-archive.clientId}}:{{credential:e2e-archive.clientSecret}}",
		}
	}
	trace := run(t, chain("openapi",
		step{"write", "fuse/pkg/sheet/csv-write", inputs{
			"rows": []any{map[string]any{"id": "007"}}, "columns": []string{"id"}, "file": "e2e/feature/scan.csv",
		}},
		step{"send", "e2e/archive/sendScan", send("one")},
	))

	body := output(t, trace, "send")["body"].(map[string]any)
	assert.Equal(t, "scan.csv", body["name"])
	assert.Contains(t, body["content"], "007")
	assert.Equal(t, "one", body["title"])
	assert.NotContains(t, toJSON(t, trace), secret, "the client secret stays out of the trace")
}

// modelStub answers as OpenAI and as Anthropic, and keeps what it was asked.
type modelStub struct {
	mu    sync.Mutex
	asked []string
}

func (s *modelStub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	s.asked = append(s.asked, string(raw))
	s.mu.Unlock()
	text := "hi"
	if strings.Contains(string(raw), "json_schema") {
		text = `{"total":42}`
	}
	w.Header().Set("Content-Type", "application/json")
	if strings.HasSuffix(r.URL.Path, "/messages") {
		_, _ = fmt.Fprintf(w, `{"id":"m","type":"message","role":"assistant","model":"stub","stop_reason":"end_turn",
			"content":[{"type":"text","text":%q}],"usage":{"input_tokens":10,"cache_read_input_tokens":90,"output_tokens":3}}`, text)
		return
	}
	_, _ = fmt.Fprintf(w, `{"id":"1","object":"chat.completion","model":"stub","choices":[{"index":0,"finish_reason":"stop",
		"message":{"role":"assistant","content":%q}}],"usage":{"prompt_tokens":10,"completion_tokens":3,"total_tokens":13}}`, text)
}

// about returns the requests that contain the text.
func (s *modelStub) about(text string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var found []string
	for _, a := range s.asked {
		if strings.Contains(a, text) {
			found = append(found, a)
		}
	}
	return found
}

// The engine of the stack is set up with two providers that are this test, at 1000 US dollars per
// million tokens, with JSON output on and Anthropic's prompt cache on.
func TestE2E_feature_ai_settingsReachTheProvider(t *testing.T) {
	stub := &modelStub{}
	hostServer(t, requireEnv(t, "E2E_MODEL_ADDR"), stub)

	t.Run("a workflow stops at its spending limit", func(t *testing.T) {
		question := uuid.NewString()
		schema := chain("ai-limit",
			step{"one", "fuse/pkg/ai/chat", inputs{"provider": "openai", "input": question}},
			step{"two", "fuse/pkg/ai/chat", inputs{"provider": "openai", "input": question}},
		)
		raw, err := json.Marshal(schema)
		require.NoError(t, err)
		var document map[string]any
		require.NoError(t, json.Unmarshal(raw, &document))
		document["spendLimit"] = map[string]any{"runUsd": 0.005}
		raw, err = json.Marshal(document)
		require.NoError(t, err)
		c := featureClient(t)
		_, err = c.UpsertSchemaJSON(t.Context(), schema.ID, raw)
		require.NoError(t, err)
		started, err := c.TriggerWorkflow(t.Context(), fuse.TriggerWorkflowRequest{SchemaID: schema.ID})
		require.NoError(t, err)

		trace := waitTrace(t, started.WorkflowID, failed)

		assert.Equal(t, "hi", output(t, trace, "one")["output"])
		assert.Contains(t, toJSON(t, trace.Steps), "AI spending limit reached")
		assert.Len(t, stub.about(question), 1, "the second call is not made")
	})

	for _, provider := range []string{"openai", "anthropic"} {
		t.Run("structured output through JSON on "+provider, func(t *testing.T) {
			question := uuid.NewString()
			trace := run(t, chain("ai-json-"+provider, step{"extract", "fuse/pkg/ai/extract", inputs{
				"provider": provider, "input": question,
				"schema": map[string]any{
					"type": "object", "additionalProperties": false, "required": []any{"total"},
					"properties": map[string]any{"total": map[string]any{"type": "integer"}},
				},
			}}))

			assert.Contains(t, toJSON(t, output(t, trace, "extract")["output"]), `"total":42`)
			require.Len(t, stub.about(question), 1)
			assert.NotContains(t, stub.about(question)[0], `"tools"`)
		})
	}

	t.Run("the prompt cache of Anthropic", func(t *testing.T) {
		question := uuid.NewString()
		trace := run(t, chain("ai-cache", step{"chat", "fuse/pkg/ai/chat", inputs{
			"provider": "anthropic", "input": question, "systemPrompt": "Answer in one word.",
		}}))

		require.Len(t, stub.about(question), 1)
		assert.Contains(t, stub.about(question)[0], `"cache_control":{"ttl":"1h","type":"ephemeral"}`)
		assert.Contains(t, toJSON(t, output(t, trace, "chat")), "90", "the tokens read from the cache are reported")
	})
}
