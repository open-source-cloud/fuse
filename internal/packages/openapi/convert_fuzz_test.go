package openapi

import (
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

func FuzzConvert_anyDocument_isConvertedOrRefused(f *testing.F) {
	petstore, err := os.ReadFile("testdata/petstore.yaml")
	require.NoError(f, err)
	f.Add(petstore)
	f.Add([]byte(`{"openapi":"3.0.3","info":{"title":"a","version":"1"},"servers":[{"url":"https://example.com"}],"paths":{"/a":{"get":{"operationId":"a","responses":{}}}}}`))
	f.Fuzz(func(t *testing.T, raw []byte) {
		result, err := Convert(t.Context(), raw, Options{BaseURL: "https://example.com"})
		if err == nil {
			require.NotNil(t, result.Package)
		}
	})
}
