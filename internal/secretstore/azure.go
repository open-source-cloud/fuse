package secretstore

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/Azure/azure-sdk-for-go/sdk/security/keyvault/azsecrets"

	"github.com/open-source-cloud/fuse/pkg/secrets"
)

// Azure allows letters, digits and "-" in the name of a secret, and ignores the case.
var azureName = flatName(regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`), strings.NewReplacer("_", "-", ".", "-"))

// NewAzureKeyVault reads secrets from an Azure Key Vault, with a managed identity, a workload
// identity or the AZURE_* variables.
func NewAzureKeyVault(vaultURL, prefix string) (secrets.SecretStore, error) {
	if vaultURL == "" {
		return nil, errors.New("azure key vault: set SECRETS_AZURE_VAULT_URL")
	}
	credential, err := azidentity.NewDefaultAzureCredential(nil)
	if err != nil {
		return nil, fmt.Errorf("azure key vault: %w", err)
	}
	return newAzureKeyVault(vaultURL, prefix, credential, nil)
}

func newAzureKeyVault(vaultURL, prefix string, credential azcore.TokenCredential, opts *azsecrets.ClientOptions) (secrets.SecretStore, error) {
	client, err := azsecrets.NewClient(vaultURL, credential, opts)
	if err != nil {
		return nil, fmt.Errorf("azure key vault: %w", err)
	}
	return &cloudStore{
		cloud: "azure key vault", prefix: prefix, entryName: azureName,
		read: func(ctx context.Context, entry string) (string, error) {
			out, err := client.GetSecret(ctx, entry, "", nil)
			var refused *azcore.ResponseError
			if errors.As(err, &refused) && refused.StatusCode == http.StatusNotFound {
				return "", errNoEntry
			}
			if err != nil {
				return "", err
			}
			if out.Value == nil {
				return "", errNoEntry
			}
			return *out.Value, nil
		},
	}, nil
}
