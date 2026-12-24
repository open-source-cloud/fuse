package openapi

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/pkg/workflow"
)

const uploadsDocument = `
openapi: 3.0.3
info: {title: Files, version: "1"}
servers: [{url: "https://api.example.com"}]
paths:
  /forms:
    post:
      operationId: form
      security: [{oauth: [files.write]}]
      requestBody:
        required: true
        content:
          multipart/form-data:
            schema:
              type: object
              required: [file]
              properties:
                file: {type: string, format: binary, description: The scan}
                pages: {type: array, items: {type: string, format: binary}}
                old: {type: string, contentMediaType: image/png}
                encoded: {type: string, contentMediaType: image/png, contentEncoding: base64}
                title: {type: string}
  /raw:
    put:
      operationId: raw
      requestBody:
        content:
          application/octet-stream: {}
  /text:
    put:
      operationId: text
      requestBody:
        content:
          text/plain: {schema: {type: string}}
  /mixed:
    post:
      operationId: mixed
      requestBody:
        content:
          multipart/mixed: {schema: {type: object, properties: {a: {type: string}}}}
components:
  securitySchemes:
    oauth:
      type: oauth2
      flows:
        clientCredentials: {tokenUrl: /oauth/token, scopes: {files.write: Write}}
`

func TestConvert_UploadsAndClientCredentials(t *testing.T) {
	result, err := Convert(context.Background(), []byte(uploadsDocument), Options{})
	require.NoError(t, err)
	functions := map[string]*workflow.PackagedFunction{}
	for _, fn := range result.Package.Functions {
		functions[fn.ID] = fn
	}

	form := functions["form"].Metadata
	assert.Equal(t, []workflow.HTTPBodyField{
		{Input: "encoded", Name: "encoded"},
		{Input: "file", Name: "file", File: true},
		{Input: "old", Name: "old", File: true},
		{Input: "pages", Name: "pages", File: true},
		{Input: "title", Name: "title"},
	}, form.HTTP.Body.Fields)
	assert.Equal(t, []workflow.HTTPAuth{
		{Input: "oauth", Scheme: workflow.HTTPAuthBearer},
		{Input: "oauthClient", Scheme: workflow.HTTPAuthClientCredentials, TokenURL: "/oauth/token", Scopes: []string{"files.write"}},
	}, form.HTTP.Auth)
	inputs := map[string]workflow.ParameterSchema{}
	for _, p := range form.Input.Parameters {
		inputs[p.Name] = p
	}
	assert.True(t, inputs["file"].Required)
	assert.Contains(t, inputs["file"].Description, "The scan")
	assert.False(t, inputs["oauth"].Required, "a client can be given instead of a token")

	assert.True(t, functions["raw"].Metadata.HTTP.Body.File)
	assert.False(t, functions["text"].Metadata.HTTP.Body.File)
	require.Len(t, result.Skipped, 1)
	assert.Equal(t, "/mixed", result.Skipped[0].Path)
}
