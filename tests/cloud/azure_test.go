//go:build cloud

package cloud

import (
	"testing"

	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob"
	"github.com/open-source-cloud/fuse/internal/packages/functions/azure"
	"github.com/open-source-cloud/fuse/internal/packages/functions/cloud"
	"github.com/open-source-cloud/fuse/internal/packages/functions/cloud/cloudtest"
	"github.com/stretchr/testify/require"
)

// The account and key every Azure storage emulator uses. They are public and open nothing.
const (
	azureAccount = "devstoreaccount1"
	azureKey     = "Eby8vdM02xNOcqFlqUwJPLlmEtlCDXJ1OUzFT50uSRZ6IFsuFq2UVErCz4I6tq/K1SZFPTOtr/KBHBeksoGMGw=="
)

func TestAzureBlob_objects_areWrittenListedReadAndSigned(t *testing.T) {
	connection := "DefaultEndpointsProtocol=http;AccountName=" + azureAccount + ";AccountKey=" + azureKey +
		";BlobEndpoint=" + endpoint("CLOUD_TEST_AZURE_ENDPOINT", "http://127.0.0.1:4577") + "/" + azureAccount + ";"
	client, err := azblob.NewClientFromConnectionString(connection, nil)
	require.NoError(t, err)
	container := uniqueName("docs")
	_, err = client.CreateContainer(testContext(t), container, nil)
	require.NoError(t, err)

	checkStorage(t, storageCase{
		pkg: azure.New(cloudtest.NewStore(), cloud.Options{}),
		put: azure.BlobPutFunctionID, get: azure.BlobGetFunctionID, list: azure.BlobListFunctionID, sign: azure.BlobSASURLFunctionID,
		common:        map[string]any{"container": container, "connectionString": connection},
		uploadHeaders: map[string]string{"x-ms-blob-type": "BlockBlob"},
	})
}
