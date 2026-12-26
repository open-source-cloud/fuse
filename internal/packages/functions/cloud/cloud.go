// Package cloud holds what the aws, gcp and azure packages share: the object storage
// functions (get, put, list, signed URL) and a publish function, written once against
// small interfaces that each provider implements with its official SDK. Files move through
// the engine object store (ADR-0019) by key, so large objects never travel in node payloads.
package cloud

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/internal/packages/transport"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	defaultTimeout = 2 * time.Minute
	// DefaultMaxObjectBytes caps one object read or written (CLOUD_MAX_OBJECT_BYTES)
	DefaultMaxObjectBytes = 100 << 20
	maxInline             = 1 << 20
	defaultListLimit      = 1000
	defaultExpiry         = 15 * time.Minute
	maxExpiry             = 7 * 24 * time.Hour
	defaultObjectType     = "application/octet-stream"
)

var (
	// ErrBucketRequired is returned when the bucket (or container) input is empty
	ErrBucketRequired = errors.New("bucket is required")
	// ErrKeyRequired is returned when the key input is empty
	ErrKeyRequired = errors.New("key is required")
	// ErrTooLargeInline is returned when an object read without a file key is over 1 MiB
	ErrTooLargeInline = errors.New("object is larger than 1 MiB: set file to save it to the object store")
	// ErrBadMethod is returned for a signed URL method other than GET or PUT
	ErrBadMethod = errors.New("method must be GET or PUT")
	// ErrBadExpiry is returned for an expiry outside 1 second to 7 days
	ErrBadExpiry = errors.New("expiresIn must be between 1 and 604800 seconds")
	// ErrCredentialsRequired is returned when a node has no credential and the server does not
	// let packages use its own cloud identity
	ErrCredentialsRequired = errors.New("credentials are required: map them from a credential " +
		"(using the server's own cloud identity is off, see CLOUD_ALLOW_AMBIENT_CREDENTIALS)")
	// ErrObjectTooLarge is returned when an object is larger than the configured maximum
	ErrObjectTooLarge = errors.New("object is larger than the maximum (CLOUD_MAX_OBJECT_BYTES)")
)

// Options are the server settings of the cloud packages. The zero value is safe: no ambient
// credentials, DefaultMaxObjectBytes, and a two minute timeout.
type Options struct {
	// AllowAmbientCredentials lets a node without credentials use the server's identity (IAM
	// role, Application Default Credentials, managed identity). Off by default: those
	// identities belong to the engine, not to the workflow author.
	AllowAmbientCredentials bool
	// MaxObjectBytes caps one object read or written. Zero means DefaultMaxObjectBytes.
	MaxObjectBytes int64
	// Timeout bounds one call. Zero means two minutes.
	Timeout time.Duration
}

func (o Options) maxBytes() int64 {
	if o.MaxObjectBytes > 0 {
		return o.MaxObjectBytes
	}
	return DefaultMaxObjectBytes
}

func (o Options) timeout() time.Duration {
	if o.Timeout > 0 {
		return o.Timeout
	}
	return defaultTimeout
}

// Guard wraps an opener so it refuses a node without explicit credentials, unless the server
// allows ambient credentials. explicit reports whether the node carries its own.
func Guard[T any](opts Options, explicit func(input *workflow.FunctionInput) bool, open Opener[T]) Opener[T] {
	return func(ctx context.Context, input *workflow.FunctionInput) (T, error) {
		if !opts.AllowAmbientCredentials && !explicit(input) {
			var zero T
			return zero, ErrCredentialsRequired
		}
		return open(ctx, input)
	}
}

// ReadLimited reads an object body of the given size (-1 when unknown) up to limit bytes, and
// fails with ErrObjectTooLarge instead of reading more.
func ReadLimited(r io.Reader, size, limit int64) ([]byte, error) {
	if size > limit {
		return nil, ErrObjectTooLarge
	}
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, ErrObjectTooLarge
	}
	return data, nil
}

// Object describes a stored object in a listing
type Object struct {
	Key         string
	Size        int64
	Updated     time.Time
	ContentType string
	ETag        string
}

// Storage is a provider's object storage
type Storage interface {
	// Get reads an object and fails with ErrObjectTooLarge past limit bytes.
	Get(ctx context.Context, bucket, key string, limit int64) (data []byte, contentType string, err error)
	Put(ctx context.Context, bucket, key string, data []byte, contentType string) error
	List(ctx context.Context, bucket, prefix string, limit int) (objects []Object, truncated bool, err error)
	SignURL(ctx context.Context, bucket, key, method string, expires time.Duration) (string, error)
}

// Message is what a Publisher sends
type Message struct {
	Body       []byte
	Attributes map[string]string
	// Key is the same each time the step runs again. A queue that finds repeated messages gets it.
	Key string
}

// Publisher sends one message to a queue or topic and returns the provider's message id
type Publisher interface {
	Publish(ctx context.Context, target string, msg Message) (string, error)
}

// Opener builds a client from a node's input (credentials, region, project, ...)
type Opener[T any] func(ctx context.Context, input *workflow.FunctionInput) (T, error)

// StorageNames are the function ids and the bucket input name of one provider
type StorageNames struct {
	Get, Put, List, SignURL string
	// Bucket is the input name for the bucket: "bucket", or "container" on Azure
	Bucket string
}

// StorageFunctions returns the get, put, list and signed URL functions of a provider
func StorageFunctions(names StorageNames, auth []workflow.ParameterSchema, open Opener[Storage], store *files.Store, opts Options) []*workflow.PackagedFunction {
	s := &storageFns{bucket: names.Bucket, open: open, files: store, opts: opts}
	bucketDesc := "Bucket name"
	if names.Bucket == "container" {
		bucketDesc = "Container name"
	}
	bucket := Param(names.Bucket, "string", bucketDesc, nil)
	bucket.Required = true
	key := Param("key", "string", "Object key (path in the bucket)", nil)
	key.Required = true
	with := func(p ...workflow.ParameterSchema) []workflow.ParameterSchema {
		return append(append([]workflow.ParameterSchema{bucket}, p...), auth...)
	}
	return []*workflow.PackagedFunction{
		workflow.NewFunction(names.Get, Metadata(with(key,
			Param("file", "string", "Object store key to save the object to. When empty the object is returned inline (up to 1 MiB)", nil),
		), []workflow.ParameterSchema{
			Param("file", "string", "Object store key the object was saved to", nil),
			Param("content", "string", "The object as text, when no file was given and it is UTF-8", nil),
			Param("contentBase64", "string", "The object as base64, when no file was given and it is binary", nil),
			Param("contentType", "string", "Content type", nil),
			Param("size", "int", "Size in bytes", nil),
		}), s.get),
		workflow.NewFunction(names.Put, Metadata(with(key,
			Param("file", "string", "Object store key of the data to upload", nil),
			Param("content", "string", "Inline text to upload, used when file is not set", nil),
			Param("contentBase64", "string", "Inline base64 to upload, used when file and content are not set", nil),
			Param("contentType", "string", "Content type (default application/octet-stream)", nil),
		), []workflow.ParameterSchema{
			Param("key", "string", "Object key written", nil),
			Param("size", "int", "Size in bytes", nil),
		}), s.put),
		workflow.NewFunction(names.List, Metadata(with(
			Param("prefix", "string", "Only keys that start with this prefix", nil),
			Param("limit", "int", "Maximum objects to return (default 1000)", defaultListLimit),
		), []workflow.ParameterSchema{
			Param("objects", "[]any", "Objects: key, size, updated, contentType, etag", nil),
			Param("count", "int", "Number of objects returned", nil),
			Param("truncated", "bool", "True when there are more objects than limit", nil),
		}), s.list),
		workflow.NewFunction(names.SignURL, Metadata(with(key,
			Param("method", "string", "GET to download or PUT to upload (default GET)", http.MethodGet).OneOf(http.MethodGet, http.MethodPut),
			Param("expiresIn", "int", "Seconds the URL stays valid (default 900, max 604800)", int(defaultExpiry/time.Second)),
		), []workflow.ParameterSchema{
			Param("url", "string", "The signed URL", nil),
			Param("method", "string", "HTTP method the URL allows", nil),
			Param("expiresAt", "string", "When the URL expires (RFC 3339)", nil),
		}), s.signURL),
	}
}

type storageFns struct {
	bucket string
	open   Opener[Storage]
	files  *files.Store
	opts   Options
}

func (s *storageFns) target(input *workflow.FunctionInput, needKey bool) (string, string, error) {
	bucket := input.GetStr(s.bucket)
	if bucket == "" {
		return "", "", fmt.Errorf("%w (%s)", ErrBucketRequired, s.bucket)
	}
	key := strings.TrimPrefix(input.GetStr("key"), "/")
	if needKey && key == "" {
		return "", "", ErrKeyRequired
	}
	return bucket, key, nil
}

func (s *storageFns) get(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
	input := execInfo.Input
	bucket, key, err := s.target(input, true)
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), s.opts.timeout())
	defer cancel()
	client, err := s.open(ctx, input)
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}
	file := input.GetStr("file")
	limit := s.opts.maxBytes()
	if file == "" {
		limit = min(limit, maxInline)
	}
	data, contentType, err := client.Get(ctx, bucket, key, limit)
	if errors.Is(err, ErrObjectTooLarge) && file == "" {
		return workflow.NewFunctionResultError(ErrTooLargeInline)
	}
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}
	out := map[string]any{"contentType": contentType, "size": len(data)}
	if file != "" {
		saved, err := s.files.Put(ctx, file, data)
		if err != nil {
			return workflow.NewFunctionResultError(err)
		}
		out["file"] = saved
		return workflow.NewFunctionResultSuccessWith(out), nil
	}
	if len(data) > maxInline {
		return workflow.NewFunctionResultError(ErrTooLargeInline)
	}
	if utf8.Valid(data) {
		out["content"] = string(data)
	} else {
		out["contentBase64"] = base64.StdEncoding.EncodeToString(data)
	}
	return workflow.NewFunctionResultSuccessWith(out), nil
}

func (s *storageFns) put(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
	input := execInfo.Input
	bucket, key, err := s.target(input, true)
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), s.opts.timeout())
	defer cancel()
	data, err := s.files.Load(ctx, input.GetStr, files.Source{Key: "file", Text: "content", Base64: "contentBase64"})
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}
	if int64(len(data)) > s.opts.maxBytes() {
		return workflow.NewFunctionResultError(ErrObjectTooLarge)
	}
	contentType := input.GetStr("contentType")
	if contentType == "" {
		contentType = defaultObjectType
	}
	client, err := s.open(ctx, input)
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}
	if err := client.Put(ctx, bucket, key, data, contentType); err != nil {
		return workflow.NewFunctionResultError(err)
	}
	return workflow.NewFunctionResultSuccessWith(map[string]any{"key": key, "size": len(data)}), nil
}

func (s *storageFns) list(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
	input := execInfo.Input
	bucket, _, err := s.target(input, false)
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}
	limit := input.GetInt("limit")
	if limit <= 0 {
		limit = defaultListLimit
	}
	ctx, cancel := context.WithTimeout(context.Background(), s.opts.timeout())
	defer cancel()
	client, err := s.open(ctx, input)
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}
	objects, truncated, err := client.List(ctx, bucket, input.GetStr("prefix"), limit)
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}
	list := make([]any, 0, len(objects))
	for _, o := range objects {
		item := map[string]any{"key": o.Key, "size": o.Size, "contentType": o.ContentType, "etag": o.ETag}
		if !o.Updated.IsZero() {
			item["updated"] = o.Updated.UTC().Format(time.RFC3339)
		}
		list = append(list, item)
	}
	return workflow.NewFunctionResultSuccessWith(map[string]any{"objects": list, "count": len(list), "truncated": truncated}), nil
}

func (s *storageFns) signURL(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
	input := execInfo.Input
	bucket, key, err := s.target(input, true)
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}
	method := strings.ToUpper(input.GetStr("method"))
	if method == "" {
		method = http.MethodGet
	}
	if method != http.MethodGet && method != http.MethodPut {
		return workflow.NewFunctionResultError(ErrBadMethod)
	}
	expires := defaultExpiry
	if secs := input.GetInt("expiresIn"); secs != 0 {
		// Check the range in seconds first: a huge value would overflow time.Duration.
		if secs < 1 || int64(secs) > int64(maxExpiry/time.Second) {
			return workflow.NewFunctionResultError(ErrBadExpiry)
		}
		expires = time.Duration(secs) * time.Second
	}
	if expires < time.Second || expires > maxExpiry {
		return workflow.NewFunctionResultError(ErrBadExpiry)
	}
	ctx, cancel := context.WithTimeout(context.Background(), s.opts.timeout())
	defer cancel()
	client, err := s.open(ctx, input)
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}
	url, err := client.SignURL(ctx, bucket, key, method, expires)
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}
	return workflow.NewFunctionResultSuccessWith(map[string]any{
		"url": url, "method": method, "expiresAt": time.Now().Add(expires).UTC().Format(time.RFC3339),
	}), nil
}

// PublishFunction returns a function that sends one message. target names the input that
// holds the queue or topic (for example "queueUrl" or "topic").
func PublishFunction(id string, target workflow.ParameterSchema, auth []workflow.ParameterSchema, open Opener[Publisher], opts Options) *workflow.PackagedFunction {
	target.Required = true
	params := append([]workflow.ParameterSchema{
		target,
		Param("body", "any", "Message body: text is sent as is, anything else as JSON", nil),
		Param("attributes", "map[string]string", "Message attributes or application properties", nil),
	}, auth...)
	return workflow.NewFunction(id, Metadata(params, []workflow.ParameterSchema{
		Param("messageId", "string", "Id the provider gave the message", nil),
	}), func(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
		input := execInfo.Input
		to := input.GetStr(target.Name)
		if to == "" {
			return workflow.NewFunctionResultError(fmt.Errorf("%s is required", target.Name))
		}
		body, err := Body(input.Get("body"))
		if err != nil {
			return workflow.NewFunctionResultError(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), opts.timeout())
		defer cancel()
		client, err := open(ctx, input)
		if err != nil {
			return workflow.NewFunctionResultError(err)
		}
		id, err := client.Publish(ctx, to, Message{Body: body, Attributes: input.GetMapStr("attributes"), Key: execInfo.StepKey})
		if err != nil {
			return workflow.NewFunctionResultError(err)
		}
		return workflow.NewFunctionResultSuccessWith(map[string]any{"messageId": id}), nil
	})
}

// Metadata builds internal function metadata from input and output parameters
func Metadata(params []workflow.ParameterSchema, output []workflow.ParameterSchema) workflow.FunctionMetadata {
	return workflow.FunctionMetadata{
		Transport: transport.Internal,
		Input: workflow.InputMetadata{
			Parameters: params,
			Edges:      workflow.InputEdgeMetadata{Parameters: []workflow.ParameterSchema{}},
		},
		Output: workflow.OutputMetadata{Parameters: output, Edges: []workflow.OutputEdgeMetadata{}},
	}
}

// Param builds a parameter schema
func Param(name, typ, description string, def any) workflow.ParameterSchema {
	return workflow.ParameterSchema{Name: name, Type: typ, Description: description, Default: def}
}
