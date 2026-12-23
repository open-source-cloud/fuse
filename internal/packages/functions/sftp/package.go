// Package sftp lists, reads, writes, moves and deletes files on an SFTP server. Files move through
// the engine object store by key (ADR-0019), so large files never travel in node payloads. The
// connection rules are in internal/packages/sshconn (ADR-0043).
package sftp

import (
	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/internal/packages/functions/cloud"
	"github.com/open-source-cloud/fuse/internal/packages/sshconn"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

// PackageID is the id of the sftp package
const PackageID = "fuse/pkg/sftp"

// Function ids
const (
	ListFunctionID   = "list"
	GetFunctionID    = "get"
	PutFunctionID    = "put"
	MoveFunctionID   = "move"
	DeleteFunctionID = "delete"
)

type sftpPkg struct {
	files *files.Store
	conn  sshconn.Options
}

// New creates the sftp package. store may be nil, then only inline content works.
func New(store *files.Store, conn sshconn.Options) *workflow.Package {
	s := &sftpPkg{files: store, conn: conn}
	path := cloud.Param("path", "string", "Path on the server", nil)
	path.Required = true
	to := cloud.Param("to", "string", "New path on the server", nil)
	to.Required = true
	createDirs := cloud.Param("createDirs", "bool", "Create the missing folders of the path (default false)", false)
	overwrite := cloud.Param("overwrite", "bool", "Replace a file that already exists (default false)", false)

	return workflow.NewPackage(PackageID,
		workflow.NewFunction(ListFunctionID, metadata([]workflow.ParameterSchema{
			path,
			cloud.Param("pattern", "string", "Only names that match, e.g. *.xml", nil),
			cloud.Param("limit", "int", "Maximum entries to return (default 1000)", defaultListLimit),
		}, []workflow.ParameterSchema{
			cloud.Param("entries", "[]any", "Entries sorted by name: name, path, type (file, dir or other), size, modified", nil),
			cloud.Param("count", "int", "Number of entries returned", nil),
			cloud.Param("truncated", "bool", "True when there are more entries than limit", nil),
		}), s.run(list)),
		workflow.NewFunction(GetFunctionID, metadata([]workflow.ParameterSchema{
			path,
			cloud.Param("file", "string", "Object store key to save the file to. When empty the file is returned inline (up to 1 MiB)", nil),
		}, []workflow.ParameterSchema{
			cloud.Param("file", "string", "Object store key the file was saved to", nil),
			cloud.Param("content", "string", "The file as text, when no file key was given and it is UTF-8", nil),
			cloud.Param("contentBase64", "string", "The file as base64, when no file key was given and it is binary", nil),
			cloud.Param("name", "string", "File name", nil),
			cloud.Param("contentType", "string", "Content type, from the file name", nil),
			cloud.Param("size", "int", "Size in bytes", nil),
		}), s.run(get)),
		workflow.NewFunction(PutFunctionID, metadata([]workflow.ParameterSchema{
			path,
			cloud.Param("file", "string", "Object store key of the data to upload", nil),
			cloud.Param("content", "string", "Inline text to upload, used when file is not set", nil),
			cloud.Param("contentBase64", "string", "Inline base64 to upload, used when file and content are not set", nil),
			createDirs, overwrite,
		}, []workflow.ParameterSchema{
			cloud.Param("path", "string", "Path written", nil),
			cloud.Param("size", "int", "Size in bytes", nil),
		}), s.run(put)),
		workflow.NewFunction(MoveFunctionID, metadata([]workflow.ParameterSchema{
			path, to, createDirs, overwrite,
		}, []workflow.ParameterSchema{
			cloud.Param("path", "string", "New path of the file", nil),
		}), s.run(move)),
		workflow.NewFunction(DeleteFunctionID, metadata([]workflow.ParameterSchema{
			path,
		}, []workflow.ParameterSchema{
			cloud.Param("path", "string", "Path of the deleted file", nil),
		}), s.run(remove)),
	)
}

func metadata(params, output []workflow.ParameterSchema) workflow.FunctionMetadata {
	all := append(sshconn.Params(), params...)
	all = append(all, cloud.Param("timeout", "int", "Time limit in seconds (default 120, max 900)", int(defaultTimeout.Seconds())))
	return cloud.Metadata(all, output)
}
