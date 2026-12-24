package secretstore

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	secretmanager "cloud.google.com/go/secretmanager/apiv1"
	"cloud.google.com/go/secretmanager/apiv1/secretmanagerpb"
	"google.golang.org/api/option"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/open-source-cloud/fuse/pkg/secrets"
)

// Google allows letters, digits, "_" and "-" in the name of a secret.
var gcpName = flatName(regexp.MustCompile(`^[a-z0-9_]+(-[a-z0-9_]+)*$`), strings.NewReplacer(".", "_"))

// NewGCPSecretManager reads secrets from Google Cloud Secret Manager, with Application Default
// Credentials. The client is closed when ctx is done.
func NewGCPSecretManager(ctx context.Context, project, prefix string, opts ...option.ClientOption) (secrets.SecretStore, error) {
	if project == "" {
		return nil, errors.New("google secret manager: set SECRETS_GCP_PROJECT")
	}
	client, err := secretmanager.NewClient(ctx, opts...)
	if err != nil {
		return nil, fmt.Errorf("google secret manager: %w", err)
	}
	context.AfterFunc(ctx, func() { _ = client.Close() })
	return &cloudStore{
		cloud: "google secret manager", prefix: prefix, entryName: gcpName,
		read: func(ctx context.Context, entry string) (string, error) {
			out, err := client.AccessSecretVersion(ctx, &secretmanagerpb.AccessSecretVersionRequest{
				Name: fmt.Sprintf("projects/%s/secrets/%s/versions/latest", project, entry),
			})
			if status.Code(err) == codes.NotFound {
				return "", errNoEntry
			}
			if err != nil {
				return "", err
			}
			return string(out.GetPayload().GetData()), nil
		},
	}, nil
}
