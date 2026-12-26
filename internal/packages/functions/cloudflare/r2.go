package cloudflare

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/open-source-cloud/fuse/internal/packages/functions/apikit"
	"github.com/open-source-cloud/fuse/internal/packages/functions/aws"
	"github.com/open-source-cloud/fuse/internal/packages/functions/cloud"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	// accountTokenPrefix starts the tokens that belong to an account and not to a user
	accountTokenPrefix = "cfat_"
	tokenIDCacheSize   = 256
)

var errBadJurisdiction = errors.New("jurisdiction must be eu, us or fedramp")

// r2 uses R2's S3 API with the code of the aws package, because only that API signs URLs.
func (k *kit) r2() *workflow.Package {
	auth := []workflow.ParameterSchema{
		accountParam(),
		cloud.Param(inputToken, typeString, "Cloudflare API token with R2 permission. Map it from a credential", nil),
		cloud.Param("accessKeyId", typeString, "Access key id of an R2 token, with secretAccessKey instead of apiToken", nil),
		cloud.Param("secretAccessKey", typeString, "Secret access key of an R2 token. Map it from a credential", nil),
		cloud.Param("jurisdiction", typeString, "Jurisdiction of the bucket, when it was created with one: eu, us or fedramp", nil).OneOf("eu", "us", "fedramp"),
	}
	open := func(ctx context.Context, input *workflow.FunctionInput) (cloud.Storage, error) {
		return k.openR2(ctx, input)
	}
	functions := cloud.StorageFunctions(cloud.StorageNames{
		Get: "get", Put: "put", List: "list", SignURL: "signed-url", Bucket: "bucket",
	}, auth, open, k.files, k.cloud)
	bucket, key := cloud.Param("bucket", typeString, "Bucket name", nil), cloud.Param("key", typeString, "Object key (path in the bucket)", nil)
	bucket.Required, key.Required = true, true
	remove := workflow.NewFunction("delete",
		cloud.Metadata(append([]workflow.ParameterSchema{bucket, key}, auth...), []workflow.ParameterSchema{
			cloud.Param("key", typeString, "Object key deleted", nil),
		}), k.deleteObject)
	return workflow.NewPackage(Prefix+"r2", append(functions, remove)...)
}

func (k *kit) deleteObject(execInfo *workflow.ExecutionInfo) (workflow.FunctionResult, error) {
	ctx, cancel := context.WithTimeout(execInfo.Context(), k.timeout)
	defer cancel()
	bucket, key := execInfo.Input.GetStr("bucket"), strings.TrimPrefix(execInfo.Input.GetStr("key"), "/")
	if bucket == "" {
		return workflow.NewFunctionResultError(cloud.ErrBucketRequired)
	}
	if key == "" {
		return workflow.NewFunctionResultError(cloud.ErrKeyRequired)
	}
	storage, err := k.openR2(ctx, execInfo.Input)
	if err != nil {
		return workflow.NewFunctionResultError(err)
	}
	if err := storage.Delete(ctx, bucket, key); err != nil {
		return workflow.NewFunctionResultError(err)
	}
	return workflow.NewFunctionResultSuccessWith(map[string]any{"key": key}), nil
}

func (k *kit) openR2(ctx context.Context, input *workflow.FunctionInput) (*aws.S3Storage, error) {
	account := input.GetStr(inputAccount)
	if account == "" {
		return nil, fmt.Errorf("%s is required", inputAccount)
	}
	if !hostLabel.MatchString(account) {
		return nil, fmt.Errorf("%s: %w", inputAccount, ErrInvalidID)
	}
	host := account
	switch jurisdiction := input.GetStr("jurisdiction"); jurisdiction {
	case "", "default":
	case "eu", "us", "fedramp":
		host += "." + jurisdiction
	default:
		return nil, errBadJurisdiction
	}
	keyID, secret := input.GetStr("accessKeyId"), input.GetStr("secretAccessKey")
	if keyID == "" || secret == "" {
		token := input.GetStr(inputToken)
		if token == "" {
			return nil, errors.New("credentials are required: map apiToken, or accessKeyId and secretAccessKey, from a credential")
		}
		var err error
		if keyID, err = k.tokenID(ctx, account, token); err != nil {
			return nil, err
		}
		// Cloudflare defines the S3 secret of a token as the SHA-256 of the token.
		sum := sha256.Sum256([]byte(token))
		secret = hex.EncodeToString(sum[:])
	}
	return aws.OpenS3Compatible(aws.S3Compatible{
		Endpoint: "https://" + host + ".r2.cloudflarestorage.com", Region: "auto",
		AccessKeyID: keyID, SecretAccessKey: secret, HTTPClient: k.client,
	}), nil
}

// tokenID asks Cloudflare for the id of a token, which is its S3 access key id. The id never
// changes, so it is kept, or a loop over many objects would spend the API's rate limit on it.
func (k *kit) tokenID(ctx context.Context, account, token string) (string, error) {
	cacheKey := sha256.Sum256([]byte("token-id:" + token))
	if id, ok := k.tokenIDs.get(cacheKey); ok {
		return id, nil
	}
	addresses := []string{"/user/tokens/verify", "/accounts/" + account + "/tokens/verify"}
	if strings.HasPrefix(token, accountTokenPrefix) {
		addresses = addresses[1:]
	}
	var failed error
	for _, path := range addresses {
		resp, err := send(ctx, k.client, request{method: http.MethodGet, url: apiBase + path, token: token})
		var refused *APIError
		if errors.As(err, &refused) {
			failed = err
			continue
		}
		if err != nil {
			return "", err
		}
		answer, err := resp.decode()
		if err != nil {
			failed = err
			continue
		}
		if id, ok := apikit.Lookup(answer, "result.id").(string); ok && id != "" {
			k.tokenIDs.put(cacheKey, id)
			return id, nil
		}
		failed = errors.New("cloudflare: the token check returned no id")
	}
	return "", fmt.Errorf("read the id of the API token: %w", failed)
}
