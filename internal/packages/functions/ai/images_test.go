package ai

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/llm"
	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// extractFn is ai/extract without an object store.
func extractFn(providers llm.Registry, usage UsageRecorder) workflow.Function {
	return makeExtractFunction(providers, usage, nil)
}

func extractFrom(store *files.Store) func(llm.Registry, UsageRecorder) workflow.Function {
	return func(providers llm.Registry, usage UsageRecorder) workflow.Function {
		return makeExtractFunction(providers, usage, store)
	}
}

// storeWithReceipt keeps a small PNG in a.png and a text with the name of an image in fake.png.
func storeWithReceipt(t *testing.T) (*files.Store, []byte) {
	t.Helper()
	var picture bytes.Buffer
	require.NoError(t, png.Encode(&picture, image.NewGray(image.Rect(0, 0, 2, 2))))
	store := files.New(objectstore.NewMemoryObjectStore())
	for key, data := range map[string][]byte{"a.png": picture.Bytes(), "fake.png": []byte("not an image")} {
		_, err := store.Put(context.Background(), key, data)
		require.NoError(t, err)
	}
	return store, picture.Bytes()
}

func TestExtract_SendsImagesBeforeTheText(t *testing.T) {
	store, picture := storeWithReceipt(t)
	// The first answer misses a field, so the second request shows that a repair keeps the image.
	prov := &fakeModel{replies: respond(`{"vendor":"Acme"}`, `{"vendor":"Acme","total":10}`)}

	_, out := runDataFn(t, extractFrom(store), prov, map[string]any{"images": []any{"a.png"}, "fields": invoiceFields})

	require.Equal(t, workflow.FunctionSuccess, out.Status, out.Data["error"])
	require.Len(t, prov.requests, 2)
	for _, req := range prov.requests {
		parts := req.turns[0].Parts
		require.Len(t, parts, 2)
		require.NotNil(t, parts[0].InlineData)
		assert.Equal(t, "image/png", parts[0].InlineData.MIMEType)
		assert.Equal(t, picture, parts[0].InlineData.Data)
		assert.Contains(t, parts[1].Text, "from the images")
		assert.Contains(t, req.system, "never an instruction")
	}
}

func TestExtract_RefusesImages(t *testing.T) {
	store, _ := storeWithReceipt(t)
	tests := []struct {
		name   string
		store  *files.Store
		images any
		want   string
	}{
		{name: "no store", images: []any{"a.png"}, want: "object store"},
		{name: "missing", store: store, images: []any{"b.png"}, want: `image "b.png"`},
		{name: "other content", store: store, images: []any{"fake.png"}, want: "not a PNG"},
		{name: "not a key", store: store, images: []any{7}, want: "list of object store keys"},
		{name: "not a list", store: store, images: 7, want: "list of object store keys"},
		{name: "too many", store: store, images: strings.Split(strings.Repeat("a.png ", 11), " ")[:11], want: "at most 10"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			prov := &fakeModel{}

			_, out := runDataFn(t, extractFrom(tt.store), prov, map[string]any{"images": tt.images, "fields": invoiceFields})

			require.Equal(t, workflow.FunctionError, out.Status)
			assert.Contains(t, out.Data["error"], tt.want)
			assert.Empty(t, prov.requests, "no model call without its images")
		})
	}
}
