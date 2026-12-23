// Package gdrive lists, reads, writes, moves and trashes files on Google Drive with the official
// client library. Files move through the engine object store by key (ADR-0019), so large files
// never travel in node payloads.
package gdrive

import (
	"time"

	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/internal/packages/functions/cloud"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// PackageID is the id of the Google Drive package
const PackageID = "fuse/pkg/gdrive"

// Function ids
const (
	ListFunctionID         = "list"
	GetFunctionID          = "get"
	PutFunctionID          = "put"
	MoveFunctionID         = "move"
	CreateFolderFunctionID = "create-folder"
	TrashFunctionID        = "trash"
)

const defaultTimeout = 2 * time.Minute

// Options configure the package. Every field may be left empty.
type Options struct {
	// Timeout bounds one call. Zero means two minutes.
	Timeout time.Duration
	// Endpoint and TokenURL replace Google's addresses in tests.
	Endpoint string
	TokenURL string
}

type drivePkg struct {
	files *files.Store
	opts  Options
}

// New creates the Google Drive package. store may be nil, then only inline content works.
func New(store *files.Store, opts Options) *workflow.Package {
	if opts.Timeout <= 0 {
		opts.Timeout = defaultTimeout
	}
	d := &drivePkg{files: store, opts: opts}
	required := func(name, description string) workflow.ParameterSchema {
		p := cloud.Param(name, "string", description, nil)
		p.Required = true
		return p
	}
	fileID := required("fileId", "Id of the file, from list or from its link")
	overwrite := cloud.Param("overwrite", "bool", "Replace the content of a file with the same name in the folder (default false)", false)
	item := []workflow.ParameterSchema{
		cloud.Param("fileId", "string", "Id of the file", nil),
		cloud.Param("name", "string", "File name", nil),
		cloud.Param("contentType", "string", "Content type", nil),
		cloud.Param("size", "int", "Size in bytes", nil),
		cloud.Param("link", "string", "Link that opens the file in the browser", nil),
	}

	return workflow.NewPackage(PackageID,
		workflow.NewFunction(ListFunctionID, metadata([]workflow.ParameterSchema{
			required("folderId", "Id of the folder, from its link. root is the account's own drive"),
			cloud.Param("nameContains", "string", "Only names with this text", nil),
			cloud.Param("contentType", "string", "Only files of this content type", nil),
			cloud.Param("limit", "int", "Maximum entries to return (default 1000)", defaultListLimit),
		}, []workflow.ParameterSchema{
			cloud.Param("entries", "[]any", "Entries sorted by name: fileId, name, type (file or dir), contentType, size, modified, link", nil),
			cloud.Param("count", "int", "Number of entries returned", nil),
			cloud.Param("truncated", "bool", "True when there are more entries than limit", nil),
		}), d.run(readScope, list)),
		workflow.NewFunction(GetFunctionID, metadata([]workflow.ParameterSchema{
			fileID,
			cloud.Param("file", "string", "Object store key to save the file to. When empty the file is returned inline (up to 1 MiB)", nil),
			cloud.Param("exportAs", "string", "Format for Google Docs, Sheets and Slides: pdf, docx, xlsx, csv, pptx, txt or a content type (default docx, xlsx or pptx)", nil),
		}, []workflow.ParameterSchema{
			cloud.Param("file", "string", "Object store key the file was saved to", nil),
			cloud.Param("content", "string", "The file as text, when no file key was given and it is UTF-8", nil),
			cloud.Param("contentBase64", "string", "The file as base64, when no file key was given and it is binary", nil),
			cloud.Param("name", "string", "File name", nil),
			cloud.Param("contentType", "string", "Content type of the data returned", nil),
			cloud.Param("size", "int", "Size in bytes", nil),
		}), d.run(readScope, get)),
		workflow.NewFunction(PutFunctionID, metadata([]workflow.ParameterSchema{
			required("folderId", "Id of the folder to write in"),
			required("name", "File name"),
			cloud.Param("file", "string", "Object store key of the data to upload", nil),
			cloud.Param("content", "string", "Inline text to upload, used when file is not set", nil),
			cloud.Param("contentBase64", "string", "Inline base64 to upload, used when file and content are not set", nil),
			cloud.Param("contentType", "string", "Content type (default from the file name)", nil),
			overwrite,
		}, item), d.run(writeScope, put)),
		workflow.NewFunction(MoveFunctionID, metadata([]workflow.ParameterSchema{
			fileID,
			cloud.Param("folderId", "string", "Id of the folder to move to", nil),
			cloud.Param("name", "string", "New name", nil),
		}, item), d.run(writeScope, move)),
		workflow.NewFunction(CreateFolderFunctionID, metadata([]workflow.ParameterSchema{
			required("folderId", "Id of the parent folder"),
			required("name", "Folder name"),
		}, []workflow.ParameterSchema{
			cloud.Param("folderId", "string", "Id of the folder", nil),
			cloud.Param("name", "string", "Folder name", nil),
			cloud.Param("link", "string", "Link that opens the folder in the browser", nil),
			cloud.Param("created", "bool", "False when a folder with this name was already there", nil),
		}), d.run(writeScope, createFolder)),
		workflow.NewFunction(TrashFunctionID, metadata([]workflow.ParameterSchema{fileID}, item), d.run(writeScope, trash)),
	)
}

func metadata(params, output []workflow.ParameterSchema) workflow.FunctionMetadata {
	return cloud.Metadata(append(params,
		cloud.Param("serviceAccountJson", "string", "Service account key JSON. Map it from a credential", nil),
		cloud.Param("subject", "string", "With a service account: user to act as (needs domain-wide delegation)", nil),
		cloud.Param("clientId", "string", "OAuth client id, with clientSecret and refreshToken instead of a service account", nil),
		cloud.Param("clientSecret", "string", "OAuth client secret. Map it from a credential", nil),
		cloud.Param("refreshToken", "string", "OAuth refresh token of the user. Map it from a credential", nil),
	), output)
}
