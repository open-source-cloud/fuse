package cloud_test

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/internal/packages/functions/cloud"
	"github.com/open-source-cloud/fuse/internal/packages/functions/cloud/cloudtest"
	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type memStorage struct {
	objects map[string][]byte
	types   map[string]string
	signed  string
}

func (m *memStorage) Get(_ context.Context, bucket, key string, limit int64) ([]byte, string, error) {
	data, ok := m.objects[bucket+"/"+key]
	if !ok {
		return nil, "", errors.New("not found")
	}
	data, err := cloud.ReadLimited(bytes.NewReader(data), int64(len(data)), limit)
	if err != nil {
		return nil, "", err
	}
	return data, m.types[bucket+"/"+key], nil
}

func (m *memStorage) Put(_ context.Context, bucket, key string, data []byte, contentType string) error {
	m.objects[bucket+"/"+key] = data
	m.types[bucket+"/"+key] = contentType
	return nil
}

func (m *memStorage) List(_ context.Context, bucket, prefix string, limit int) ([]cloud.Object, bool, error) {
	out := []cloud.Object{}
	for k, v := range m.objects {
		key := strings.TrimPrefix(k, bucket+"/")
		if strings.HasPrefix(k, bucket+"/") && strings.HasPrefix(key, prefix) {
			if len(out) == limit {
				return out, true, nil
			}
			out = append(out, cloud.Object{Key: key, Size: int64(len(v))})
		}
	}
	return out, false, nil
}

func (m *memStorage) SignURL(_ context.Context, bucket, key, method string, expires time.Duration) (string, error) {
	m.signed = method + " " + bucket + "/" + key + " " + expires.String()
	return "https://signed.example/" + key, nil
}

type memPublisher struct {
	target string
	body   []byte
	attrs  map[string]string
}

func (p *memPublisher) Publish(_ context.Context, target string, body []byte, attrs map[string]string) (string, error) {
	p.target, p.body, p.attrs = target, body, attrs
	return "msg-1", nil
}

func newTestPackage(store *files.Store, s *memStorage, p *memPublisher) *workflow.Package {
	return newTestPackageWith(store, s, p, cloud.Options{AllowAmbientCredentials: true})
}

func newTestPackageWith(store *files.Store, s *memStorage, p *memPublisher, opts cloud.Options) *workflow.Package {
	hasToken := func(input *workflow.FunctionInput) bool { return input.GetStr("token") != "" }
	fns := cloud.StorageFunctions(cloud.StorageNames{Get: "get", Put: "put", List: "list", SignURL: "sign", Bucket: "bucket"}, nil,
		cloud.Guard(opts, hasToken, func(context.Context, *workflow.FunctionInput) (cloud.Storage, error) { return s, nil }), store, opts)
	fns = append(fns, cloud.PublishFunction("publish", cloud.Param("topic", "string", "", nil), nil,
		cloud.Guard(opts, hasToken, func(context.Context, *workflow.FunctionInput) (cloud.Publisher, error) { return p, nil }), opts))
	return workflow.NewPackage("test/cloud", fns...)
}

func newMem() *memStorage {
	return &memStorage{objects: map[string][]byte{}, types: map[string]string{}}
}

func TestStorage_PutFromFileThenGetToFile(t *testing.T) {
	store := cloudtest.NewStore()
	s := newMem()
	pkg := newTestPackage(store, s, nil)
	_, err := store.Put(context.Background(), "in/report.csv", []byte("a,b\n1,2\n"))
	require.NoError(t, err)

	put := cloudtest.Run(t, pkg, "put", map[string]any{"bucket": "b", "key": "/reports/r.csv", "file": "in/report.csv", "contentType": "text/csv"})
	require.Equal(t, workflow.FunctionSuccess, put.Status, put.Data)
	assert.Equal(t, "reports/r.csv", put.Data["key"])
	assert.Equal(t, "text/csv", s.types["b/reports/r.csv"])

	get := cloudtest.Run(t, pkg, "get", map[string]any{"bucket": "b", "key": "reports/r.csv", "file": "out/r.csv"})
	require.Equal(t, workflow.FunctionSuccess, get.Status, get.Data)
	assert.Equal(t, "out/r.csv", get.Data["file"])
	data, err := store.Get(context.Background(), "out/r.csv")
	require.NoError(t, err)
	assert.Equal(t, "a,b\n1,2\n", string(data))
}

func TestStorage_GetInline(t *testing.T) {
	s := newMem()
	s.objects["b/t.txt"] = []byte("olá")
	s.objects["b/bin"] = []byte{0xff, 0x00}
	s.objects["b/big"] = make([]byte, 2<<20)
	pkg := newTestPackage(cloudtest.NewStore(), s, nil)

	text := cloudtest.Run(t, pkg, "get", map[string]any{"bucket": "b", "key": "t.txt"})
	assert.Equal(t, "olá", text.Data["content"])

	bin := cloudtest.Run(t, pkg, "get", map[string]any{"bucket": "b", "key": "bin"})
	assert.Equal(t, "/wA=", bin.Data["contentBase64"])

	big := cloudtest.Run(t, pkg, "get", map[string]any{"bucket": "b", "key": "big"})
	assert.Equal(t, workflow.FunctionError, big.Status)
}

func TestStorage_PutRejectsPathTraversalFile(t *testing.T) {
	pkg := newTestPackage(cloudtest.NewStore(), newMem(), nil)

	out := cloudtest.Run(t, pkg, "put", map[string]any{"bucket": "b", "key": "k", "file": "../secrets"})

	assert.Equal(t, workflow.FunctionError, out.Status)
}

func TestStorage_ListAndLimit(t *testing.T) {
	s := newMem()
	s.objects["b/a/1"] = []byte("1")
	s.objects["b/a/2"] = []byte("22")
	s.objects["b/z"] = []byte("z")
	pkg := newTestPackage(cloudtest.NewStore(), s, nil)

	out := cloudtest.Run(t, pkg, "list", map[string]any{"bucket": "b", "prefix": "a/", "limit": 1})

	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	assert.Equal(t, 1, out.Data["count"])
	assert.Equal(t, true, out.Data["truncated"])
}

func TestStorage_SignURLValidation(t *testing.T) {
	s := newMem()
	pkg := newTestPackage(cloudtest.NewStore(), s, nil)

	ok := cloudtest.Run(t, pkg, "sign", map[string]any{"bucket": "b", "key": "k", "method": "put", "expiresIn": 60})
	require.Equal(t, workflow.FunctionSuccess, ok.Status, ok.Data)
	assert.Equal(t, http.MethodPut+" b/k 1m0s", s.signed)
	assert.Equal(t, http.MethodPut, ok.Data["method"])

	for name, data := range map[string]map[string]any{
		"method":      {"bucket": "b", "key": "k", "method": "DELETE"},
		"expiry":      {"bucket": "b", "key": "k", "expiresIn": 8 * 24 * 3600},
		"overflow":    {"bucket": "b", "key": "k", "expiresIn": 18446744075}, // wraps to about 1s as a Duration,
		"negative":    {"bucket": "b", "key": "k", "expiresIn": -60},
		"missing key": {"bucket": "b"},
		"missing bkt": {"key": "k"},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, workflow.FunctionError, cloudtest.Run(t, pkg, "sign", data).Status)
		})
	}
}

func TestPublish_EncodesBodyAndAttributes(t *testing.T) {
	p := &memPublisher{}
	pkg := newTestPackage(cloudtest.NewStore(), newMem(), p)

	out := cloudtest.Run(t, pkg, "publish", map[string]any{
		"topic": "orders", "body": map[string]any{"id": 7}, "attributes": map[string]any{"tenant": "acme"},
	})

	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data)
	assert.Equal(t, "msg-1", out.Data["messageId"])
	assert.Equal(t, "orders", p.target)
	assert.JSONEq(t, `{"id":7}`, string(p.body))
	assert.Equal(t, map[string]string{"tenant": "acme"}, p.attrs)

	text := cloudtest.Run(t, pkg, "publish", map[string]any{"topic": "orders", "body": "hi"})
	require.Equal(t, workflow.FunctionSuccess, text.Status)
	assert.Equal(t, "hi", string(p.body))

	missing := cloudtest.Run(t, pkg, "publish", map[string]any{"topic": "orders"})
	assert.Equal(t, workflow.FunctionError, missing.Status)
}

func TestGuard_RefusesNodesWithoutCredentials(t *testing.T) {
	s := newMem()
	s.objects["b/k"] = []byte("x")
	strict := newTestPackageWith(nil, s, &memPublisher{}, cloud.Options{})

	noCred := cloudtest.Run(t, strict, "get", map[string]any{"bucket": "b", "key": "k"})
	publish := cloudtest.Run(t, strict, "publish", map[string]any{"topic": "t", "body": "x"})
	withCred := cloudtest.Run(t, strict, "get", map[string]any{"bucket": "b", "key": "k", "token": "t"})

	assert.Equal(t, cloud.ErrCredentialsRequired.Error(), noCred.Data["error"])
	assert.Equal(t, cloud.ErrCredentialsRequired.Error(), publish.Data["error"])
	assert.Equal(t, workflow.FunctionSuccess, withCred.Status, withCred.Data)
}

func TestStorage_ObjectSizeLimits(t *testing.T) {
	store := cloudtest.NewStore()
	s := newMem()
	s.objects["b/big"] = bytes.Repeat([]byte("a"), 2048)
	pkg := newTestPackageWith(store, s, nil, cloud.Options{AllowAmbientCredentials: true, MaxObjectBytes: 1024})

	toFile := cloudtest.Run(t, pkg, "get", map[string]any{"bucket": "b", "key": "big", "file": "out/big"})
	put := cloudtest.Run(t, pkg, "put", map[string]any{"bucket": "b", "key": "k", "content": strings.Repeat("a", 2048)})

	assert.Equal(t, cloud.ErrObjectTooLarge.Error(), toFile.Data["error"])
	assert.Equal(t, cloud.ErrObjectTooLarge.Error(), put.Data["error"])
}

func TestReadLimited(t *testing.T) {
	_, declared := cloud.ReadLimited(strings.NewReader("abc"), 10, 5)
	_, streamed := cloud.ReadLimited(strings.NewReader("abcdef"), -1, 5)
	data, err := cloud.ReadLimited(strings.NewReader("abcde"), -1, 5)

	assert.ErrorIs(t, declared, cloud.ErrObjectTooLarge)
	assert.ErrorIs(t, streamed, cloud.ErrObjectTooLarge)
	require.NoError(t, err)
	assert.Equal(t, "abcde", string(data))
}
