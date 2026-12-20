package azure

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/blob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/blockblob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/container"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/sas"
	"github.com/open-source-cloud/fuse/internal/packages/functions/cloud"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

var (
	// ErrNoBlobAuth is returned when no way to reach the storage account is given
	ErrNoBlobAuth = errors.New("set connectionString, accountName and accountKey, or accountUrl")
	// ErrSASNeedsKey is returned when a SAS URL is asked for without an account key
	ErrSASNeedsKey = errors.New("a SAS URL needs an account key (connectionString or accountKey)")
)

type blobStorage struct {
	client *azblob.Client
	// sharedKey is true when the client signs with an account key, which a SAS URL needs
	sharedKey bool
}

func openBlob(_ context.Context, input *workflow.FunctionInput) (cloud.Storage, error) {
	var client *azblob.Client
	var err error
	switch {
	case input.GetStr("connectionString") != "":
		client, err = azblob.NewClientFromConnectionString(input.GetStr("connectionString"), nil)
	case input.GetStr("accountName") != "" && input.GetStr("accountKey") != "":
		name := input.GetStr("accountName")
		cred, credErr := azblob.NewSharedKeyCredential(name, input.GetStr("accountKey"))
		if credErr != nil {
			return nil, fmt.Errorf("blob shared key: %w", credErr)
		}
		url := input.GetStr("accountUrl")
		if url == "" {
			url = fmt.Sprintf("https://%s.blob.core.windows.net/", name)
		}
		client, err = azblob.NewClientWithSharedKeyCredential(url, cred, nil)
	case input.GetStr("accountUrl") != "":
		cred, credErr := azidentity.NewDefaultAzureCredential(nil)
		if credErr != nil {
			return nil, fmt.Errorf("blob default credential: %w", credErr)
		}
		client, err = azblob.NewClient(input.GetStr("accountUrl"), cred, nil)
	default:
		return nil, ErrNoBlobAuth
	}
	if err != nil {
		return nil, fmt.Errorf("blob client: %w", err)
	}
	return &blobStorage{client: client, sharedKey: hasBlobKey(input)}, nil
}

func (s *blobStorage) Get(ctx context.Context, containerName, key string, limit int64) ([]byte, string, error) {
	resp, err := s.client.DownloadStream(ctx, containerName, key, nil)
	if err != nil {
		return nil, "", fmt.Errorf("blob get %s/%s: %w", containerName, key, err)
	}
	defer func() { _ = resp.Body.Close() }()
	size := int64(-1)
	if resp.ContentLength != nil {
		size = *resp.ContentLength
	}
	data, err := cloud.ReadLimited(resp.Body, size, limit)
	if err != nil {
		return nil, "", fmt.Errorf("blob read %s/%s: %w", containerName, key, err)
	}
	contentType := ""
	if resp.ContentType != nil {
		contentType = *resp.ContentType
	}
	return data, contentType, nil
}

func (s *blobStorage) Put(ctx context.Context, containerName, key string, data []byte, contentType string) error {
	_, err := s.client.UploadBuffer(ctx, containerName, key, data, &blockblob.UploadBufferOptions{
		HTTPHeaders: &blob.HTTPHeaders{BlobContentType: &contentType},
	})
	if err != nil {
		return fmt.Errorf("blob put %s/%s: %w", containerName, key, err)
	}
	return nil
}

func (s *blobStorage) List(ctx context.Context, containerName, prefix string, limit int) ([]cloud.Object, bool, error) {
	opts := &container.ListBlobsFlatOptions{}
	if prefix != "" {
		opts.Prefix = &prefix
	}
	pager := s.client.NewListBlobsFlatPager(containerName, opts)
	objects := make([]cloud.Object, 0)
	for pager.More() {
		page, err := pager.NextPage(ctx)
		if err != nil {
			return nil, false, fmt.Errorf("blob list %s: %w", containerName, err)
		}
		for _, item := range page.Segment.BlobItems {
			if len(objects) == limit {
				return objects, true, nil
			}
			objects = append(objects, blobObject(item))
		}
	}
	return objects, false, nil
}

func blobObject(item *container.BlobItem) cloud.Object {
	o := cloud.Object{}
	if item.Name != nil {
		o.Key = *item.Name
	}
	if p := item.Properties; p != nil {
		if p.ContentLength != nil {
			o.Size = *p.ContentLength
		}
		if p.LastModified != nil {
			o.Updated = *p.LastModified
		}
		if p.ContentType != nil {
			o.ContentType = *p.ContentType
		}
		if p.ETag != nil {
			o.ETag = string(*p.ETag)
		}
	}
	return o
}

func (s *blobStorage) SignURL(_ context.Context, containerName, key, method string, expires time.Duration) (string, error) {
	if !s.sharedKey {
		return "", ErrSASNeedsKey
	}
	perms := sas.BlobPermissions{Read: true}
	if method == http.MethodPut {
		perms = sas.BlobPermissions{Create: true, Write: true}
	}
	url, err := s.client.ServiceClient().NewContainerClient(containerName).NewBlobClient(key).
		GetSASURL(perms, time.Now().Add(expires), nil)
	if err != nil {
		return "", fmt.Errorf("blob sas: %w", err)
	}
	return url, nil
}
