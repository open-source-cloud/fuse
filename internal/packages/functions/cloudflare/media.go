package cloudflare

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/open-source-cloud/fuse/internal/packages/functions/apikit"
)

// ErrOneSource is returned when an image upload gets both a url and a file, or neither
var ErrOneSource = errors.New("set url or a file, not both")

// formFields reads map inputs as JSON text and bool inputs as true or false, keyed by input name
// with the API's name as the value.
func (c *call) formFields(objects, flags map[string]string) (map[string]string, error) {
	fields := map[string]string{}
	for name, as := range objects {
		value, err := c.object(name)
		if err != nil {
			return nil, err
		}
		if value == nil {
			continue
		}
		data, err := json.Marshal(value)
		if err != nil {
			return nil, fmt.Errorf("encode %s: %w", name, err)
		}
		fields[as] = string(data)
	}
	for name, as := range flags {
		for _, p := range c.op.params {
			if p.Name != name {
				continue
			}
			value, err := c.value(p.ParameterSchema)
			if err != nil {
				return nil, err
			}
			if set, ok := value.(bool); ok {
				fields[as] = strconv.FormatBool(set)
			}
		}
	}
	return fields, nil
}

func imagesOperations() []operation {
	const account = "/accounts/{accountId}/images"
	// An image id may contain slashes, which the API takes escaped.
	image := pathParam("imageId", "Id of the image")
	details := []param{
		codeParam("id", typeString, "Id to give the image (default one Cloudflare makes)"),
		codeParam("metadata", typeMap, "Metadata kept with the image"),
		codeParam("requireSignedUrls", typeBool, "Only serve the image through signed URLs (default false)"),
	}
	described := []output{
		out("imageId", typeString, "result.id", "Id of the image"),
		out("variants", typeStrings, "result.variants", "URLs of the image, one per variant"),
		out("name", typeString, "result.filename", "File name"),
		out("uploaded", typeString, "result.uploaded", "When it was uploaded (RFC 3339)"),
	}
	fields := func(c *call) (map[string]string, error) {
		values, err := c.formFields(map[string]string{"metadata": "metadata"}, map[string]string{"requireSignedUrls": "requireSignedURLs"})
		if err == nil {
			values["id"] = c.str("id")
		}
		return values, err
	}
	return []operation{
		{
			id: "upload", method: http.MethodPost, path: account + "/v1",
			params: append(append([]param{codeParam("url", typeString, "Address of the image, instead of a file")}, upload()...),
				append([]param{codeParam("name", typeString, "File name (default from file)")}, details...)...),
			payload: func(c *call) (payload, error) {
				values, err := fields(c)
				if err != nil {
					return payload{}, err
				}
				address := c.str("url")
				given := c.str(inputFile) != "" || c.str("content") != "" || c.str("contentBase64") != ""
				if (address != "") == given {
					return payload{}, ErrOneSource
				}
				if address != "" {
					values["url"] = address
					return formPayload(apikit.Form{Fields: values})
				}
				data, err := c.load()
				if err != nil {
					return payload{}, err
				}
				return formPayload(apikit.Form{Fields: values, Field: "file", Name: c.fileName(), Data: data})
			},
			outputs: described,
		},
		{
			id: "direct-upload", method: http.MethodPost, path: account + "/v2/direct_upload",
			params: append([]param{codeParam("expiry", typeString, "When the URL stops working (RFC 3339, 2 minutes to 6 hours from now)")}, details...),
			payload: func(c *call) (payload, error) {
				values, err := fields(c)
				if err != nil {
					return payload{}, err
				}
				values["expiry"] = c.str("expiry")
				return formPayload(apikit.Form{Fields: values})
			},
			outputs: []output{
				out("imageId", typeString, "result.id", "Id the image will have"),
				out("uploadUrl", typeString, "result.uploadURL", "One-time URL that takes the file in a form, with no API token"),
			},
		},
		{id: "get", method: http.MethodGet, path: account + "/v1/{imageId}", params: []param{image}, outputs: described},
		{id: "download", method: http.MethodGet, path: account + "/v1/{imageId}/blob", params: []param{image}, binary: true},
		{
			id: "list", method: http.MethodGet, path: account + "/v2",
			params: []param{
				queryParam("limit", typeInt, "per_page", "Images per page, up to 1000"),
				queryParam("cursor", typeString, "continuation_token", "cursor of the previous page"),
			},
			outputs: []output{
				out("images", typeList, "result.images", "Images: id, filename, uploaded, variants"),
				out("cursor", typeString, "result.continuation_token", "Pass it to list to get the next page. Empty on the last page"),
			},
		},
		{id: "delete", method: http.MethodDelete, path: account + "/v1/{imageId}", params: []param{image}},
	}
}

func streamOperations() []operation {
	const stream = "/accounts/{accountId}/stream"
	video := pathParam("videoId", "Id of the video")
	signed := bodyParam("requireSignedUrls", typeBool, "requireSignedURLs", "Only play the video through signed URLs (default false)")
	metadata := bodyParam("metadata", typeMap, "meta", "Metadata kept with the video. name is its title")
	described := []output{
		out("videoId", typeString, "result.uid", "Id of the video"),
		out("status", typeMap, "result.status", "Where the encoding is: state, pctComplete, errorReasonText"),
		out("ready", typeBool, "result.readyToStream", "True when the video can be played"),
		out("playback", typeMap, "result.playback", "Addresses of the video: hls and dash"),
		out("preview", typeString, "result.preview", "Page that plays the video"),
		out("thumbnail", typeString, "result.thumbnail", "Address of a still image"),
		out("duration", typeFloat, "result.duration", "Length in seconds, -1 until it is known"),
	}
	return []operation{
		{
			id: "upload-from-url", method: http.MethodPost, path: stream + "/copy",
			params:  []param{bodyParam("url", typeString, "input", "Address of the video. Cloudflare must be able to download it").needed(), metadata, signed},
			outputs: described,
		},
		{
			id: "direct-upload", method: http.MethodPost, path: stream + "/direct_upload",
			params: []param{
				bodyParam("maxDurationSeconds", typeInt, "maxDurationSeconds", "Longest video it accepts, in seconds").needed(),
				bodyParam("expiry", typeString, "expiry", "When the URL stops working (RFC 3339)"),
				metadata, signed,
			},
			outputs: []output{
				out("videoId", typeString, "result.uid", "Id the video will have"),
				out("uploadUrl", typeString, "result.uploadURL", "One-time URL that takes the file in a form, with no API token"),
			},
		},
		{id: "get", method: http.MethodGet, path: stream + "/{videoId}", params: []param{video}, outputs: described},
		{
			id: "list", method: http.MethodGet, path: stream,
			params: []param{
				queryParam("search", typeString, "search", "Only videos with this text in the name"),
				queryParam("status", typeString, "status", "Only videos in this state, such as ready or error"),
				queryParam("limit", typeInt, "limit", "Maximum videos to return"),
			},
			outputs: []output{out("videos", typeList, "result", "Videos, as Cloudflare describes them: uid, meta, status, playback, duration")},
		},
		{id: "delete", method: http.MethodDelete, path: stream + "/{videoId}", params: []param{video}},
	}
}
