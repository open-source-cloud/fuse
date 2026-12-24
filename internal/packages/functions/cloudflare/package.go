// Package cloudflare has one FUSE package per Cloudflare product, over Cloudflare's REST API
// (ADR-0054). Every function takes the same credential: an account id and an API token, mapped
// from a credential (ADR-0031). The engine has no Cloudflare identity of its own.
package cloudflare

import (
	"bytes"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"path"
	"time"

	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/internal/packages/functions/cloud"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// Prefix starts the id of every Cloudflare package
const Prefix = "fuse/pkg/cloudflare/"

const defaultTimeout = 2 * time.Minute

// Options are the engine settings of the packages
type Options struct {
	// Cloud has the timeout of a call and the object size limit of R2, shared with the aws, gcp
	// and azure packages. Ambient credentials do not apply here.
	Cloud cloud.Options
	// HTTPClient makes every call. Tests use it to answer for Cloudflare.
	HTTPClient *http.Client
}

// kit is what the functions share
type kit struct {
	files   *files.Store
	client  *http.Client
	timeout time.Duration
	cloud   cloud.Options
	// tokenIDs are the S3 key ids of the API tokens r2 has used
	tokenIDs tokenIDs
}

// New creates the Cloudflare packages. store may be nil, then only inline content works.
func New(store *files.Store, opts Options) []*workflow.Package {
	k := &kit{files: store, client: opts.HTTPClient, timeout: opts.Cloud.Timeout, cloud: opts.Cloud}
	if k.client == nil {
		k.client = &http.Client{}
	}
	if k.timeout <= 0 {
		k.timeout = defaultTimeout
	}
	return []*workflow.Package{
		k.r2(),
		k.pkg("d1", d1Operations()),
		k.pkg("kv", kvOperations()),
		k.pkg("queues", queueOperations()),
		k.pkg("vectorize", vectorizeOperations()),
		k.pkg("ai", aiOperations()),
		k.pkg("ai-search", aiSearchOperations()),
		k.pkg("agent-memory", agentMemoryOperations()),
		k.pkg("images", imagesOperations()),
		k.pkg("stream", streamOperations()),
		k.pkg("dns", dnsOperations()),
		k.pkg("cache", cacheOperations()),
		k.pkg("turnstile", turnstileOperations()),
		k.pkg("url-scanner", urlScannerOperations()),
		k.pkg("workflows", workflowsOperations()),
		k.pkg("pipelines", pipelinesOperations()),
		k.pkg("k2", k2Operations()),
		k.pkg("basin-sql", basinSQLOperations()),
		k.pkg("analytics", analyticsOperations()),
		k.pkg("flagship", flagshipOperations()),
		k.pkg("api", apiOperations()),
	}
}

func (k *kit) pkg(name string, operations []operation) *workflow.Package {
	functions := make([]*workflow.PackagedFunction, len(operations))
	for i, op := range operations {
		functions[i] = k.function(op)
	}
	return workflow.NewPackage(Prefix+name, functions...)
}

// form is a multipart body
type form struct {
	fields map[string]string
	// field is the name of the file part. Empty means no file.
	field, name, contentType string
	data                     []byte
}

func (f form) payload() (payload, error) {
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	for name, value := range f.fields {
		if value == "" {
			continue
		}
		if err := w.WriteField(name, value); err != nil {
			return payload{}, err
		}
	}
	if f.field != "" {
		contentType := f.contentType
		if contentType == "" {
			contentType = mime.TypeByExtension(path.Ext(f.name))
		}
		if contentType == "" {
			contentType = defaultType
		}
		header := textproto.MIMEHeader{}
		header.Set("Content-Disposition", multipart.FileContentDisposition(f.field, f.name))
		header.Set("Content-Type", contentType)
		part, err := w.CreatePart(header)
		if err != nil {
			return payload{}, err
		}
		if _, err := part.Write(f.data); err != nil {
			return payload{}, err
		}
	}
	if err := w.Close(); err != nil {
		return payload{}, err
	}
	return payload{data: body.Bytes(), contentType: w.FormDataContentType()}, nil
}

// fileName is the name input, or the last part of the file key.
func (c *call) fileName() string {
	if name := c.str("name"); name != "" {
		return name
	}
	if key := c.str(inputFile); key != "" {
		return path.Base(key)
	}
	return "file"
}
