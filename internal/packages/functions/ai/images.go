package ai

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"google.golang.org/genai"

	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const (
	// maxImages is how many images one call sends.
	maxImages = 10
	// maxImageBytes is how much all of them have together. They travel inside the request, and
	// grow by a third there.
	maxImageBytes = 20 << 20
)

var (
	errImagesOff  = errors.New("images need an object store")
	errImageKeys  = errors.New("images is a list of object store keys")
	errManyImages = fmt.Errorf("at most %d images go in one call", maxImages)
	errImagesSize = fmt.Errorf("the images have more than %d MB together", maxImageBytes>>20)
)

// imageTypes are the kinds of images that models read.
var imageTypes = map[string]bool{"image/png": true, "image/jpeg": true, "image/webp": true, "image/gif": true}

// imagesParameter is the input that names the images a model reads.
func imagesParameter() workflow.ParameterSchema {
	return workflow.ParameterSchema{Name: "images", Type: "[]string", Required: false, Description: fmt.Sprintf(
		"Object store keys of images the model looks at, PNG, JPEG, WebP or GIF. Up to %d, with %d MB together. The model must be one that reads images",
		maxImages, maxImageBytes>>20)}
}

// imageKeys reads the images input.
func imageKeys(input *workflow.FunctionInput) ([]string, error) {
	raw := input.Get("images")
	if raw == nil {
		return nil, nil
	}
	list := input.GetAnySliceOrDefault("images", nil)
	if list == nil {
		return nil, errImageKeys
	}
	if len(list) > maxImages {
		return nil, errManyImages
	}
	keys := make([]string, len(list))
	for i, item := range list {
		key, ok := item.(string)
		if !ok || strings.TrimSpace(key) == "" {
			return nil, errImageKeys
		}
		keys[i] = key
	}
	return keys, nil
}

// withImages puts the images before the text of the last turn, where models read them best.
func withImages(ctx context.Context, store *files.Store, contents []*genai.Content, keys []string) ([]*genai.Content, error) {
	if len(keys) == 0 {
		return contents, nil
	}
	if store == nil {
		return nil, errImagesOff
	}
	parts, total := make([]*genai.Part, 0, len(keys)+1), 0
	for _, key := range keys {
		data, err := store.Get(ctx, key)
		if err != nil {
			return nil, fmt.Errorf("image %q: %w", key, err)
		}
		if total += len(data); total > maxImageBytes {
			return nil, errImagesSize
		}
		// The bytes say what the image is. A name can be wrong, and a model refuses a wrong type.
		kind := http.DetectContentType(data)
		if !imageTypes[kind] {
			return nil, fmt.Errorf("image %q is %s, not a PNG, JPEG, WebP or GIF", key, kind)
		}
		parts = append(parts, genai.NewPartFromBytes(data, kind))
	}
	last := contents[len(contents)-1]
	turn := &genai.Content{Role: last.Role, Parts: append(parts, last.Parts...)}
	return append(contents[:len(contents)-1:len(contents)-1], turn), nil
}
