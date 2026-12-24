package gdrive

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"path"
	"strings"
	"unicode/utf8"

	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/internal/packages/functions/cloud"
	"google.golang.org/api/drive/v3"
	"google.golang.org/api/googleapi"
)

const (
	defaultListLimit = 1000
	maxPage          = 1000
	maxInline        = 1 << 20
	folderType       = "application/vnd.google-apps.folder"
	googleTypePrefix = "application/vnd.google-apps."
	defaultType      = "application/octet-stream"
	itemFields       = "id,name,mimeType,size,modifiedTime,webViewLink"
)

// exportTypes are the short names exportAs accepts
var exportTypes = map[string]string{
	"pdf":  "application/pdf",
	"docx": "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
	"xlsx": "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
	"pptx": "application/vnd.openxmlformats-officedocument.presentationml.presentation",
	"csv":  "text/csv",
	"txt":  "text/plain",
}

// defaultExports is the format each kind of Google file is read in when exportAs is empty
var defaultExports = map[string]string{
	googleTypePrefix + "document":     "docx",
	googleTypePrefix + "spreadsheet":  "xlsx",
	googleTypePrefix + "presentation": "pptx",
}

var (
	// ErrFileIDRequired is returned when the fileId input is empty
	ErrFileIDRequired = errors.New("fileId is required")
	// ErrFolderIDRequired is returned when the folderId input is empty
	ErrFolderIDRequired = errors.New("folderId is required")
	// ErrNameRequired is returned when the name input is empty
	ErrNameRequired = errors.New("name is required")
	// ErrNothingToMove is returned when move gets neither a folder nor a name
	ErrNothingToMove = errors.New("set folderId, name or both")
	// ErrIsFolder is returned when get is given a folder
	ErrIsFolder = errors.New("this is a folder: use list to see its files")
	// ErrNoExport is returned for a Google file type with no default format
	ErrNoExport = errors.New("this kind of Google file needs exportAs")
	// ErrExists is returned when the name is taken and overwrite is off
	ErrExists = errors.New("a file with this name already exists in the folder: set overwrite to replace it")
	// ErrAmbiguous is returned when overwrite finds more than one file with the name
	ErrAmbiguous = errors.New("more than one file has this name in the folder")
	// ErrTooLarge is returned when a file is over the size limit
	ErrTooLarge = fmt.Errorf("the file is larger than the limit of %d bytes", files.DefaultMaxSize)
	// ErrTooLargeInline is returned when a file read without a file key is over 1 MiB
	ErrTooLargeInline = errors.New("the file is larger than 1 MiB: set file to save it to the object store")
)

// text quotes a value for a Drive search
func text(value string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(value) + "'"
}

func item(f *drive.File) map[string]any {
	return map[string]any{"fileId": f.Id, "name": f.Name, "contentType": f.MimeType, "size": f.Size, "link": f.WebViewLink}
}

// find returns up to limit files that match the search, and whether there are more.
func (c *call) find(query string, limit int) ([]*drive.File, bool, error) {
	var found []*drive.File
	token := ""
	for {
		page, err := c.drive.Files.List().Context(c.ctx).Q(query).OrderBy("name").PageToken(token).
			PageSize(int64(min(limit-len(found)+1, maxPage))).
			SupportsAllDrives(true).IncludeItemsFromAllDrives(true).
			Fields("nextPageToken", "files("+itemFields+")").Do()
		if err != nil {
			return nil, false, fmt.Errorf("drive list: %w", err)
		}
		found = append(found, page.Files...)
		if len(found) > limit {
			return found[:limit], true, nil
		}
		if page.NextPageToken == "" {
			return found, false, nil
		}
		token = page.NextPageToken
	}
}

func list(c *call) (map[string]any, error) {
	folder := c.input.GetStr("folderId")
	if folder == "" {
		return nil, ErrFolderIDRequired
	}
	query := text(folder) + " in parents and trashed = false"
	if name := c.input.GetStr("nameContains"); name != "" {
		query += " and name contains " + text(name)
	}
	if contentType := c.input.GetStr("contentType"); contentType != "" {
		query += " and mimeType = " + text(contentType)
	}
	limit := c.input.GetInt("limit")
	if limit <= 0 {
		limit = defaultListLimit
	}
	found, truncated, err := c.find(query, limit)
	if err != nil {
		return nil, err
	}
	entries := make([]any, len(found))
	for i, f := range found {
		entry := item(f)
		entry["modified"] = f.ModifiedTime
		entry["type"] = "file"
		if f.MimeType == folderType {
			entry["type"] = "dir"
		}
		entries[i] = entry
	}
	return map[string]any{"entries": entries, "count": len(entries), "truncated": truncated}, nil
}

func get(c *call) (map[string]any, error) {
	id := c.input.GetStr("fileId")
	if id == "" {
		return nil, ErrFileIDRequired
	}
	key := c.input.GetStr("file")
	limit, tooLarge := files.DefaultMaxSize, ErrTooLarge
	if key == "" {
		limit, tooLarge = maxInline, ErrTooLargeInline
	} else if _, err := files.CleanKey(key); err != nil {
		return nil, err
	}
	f, err := c.drive.Files.Get(id).Context(c.ctx).SupportsAllDrives(true).Fields(itemFields).Do()
	if err != nil {
		return nil, fmt.Errorf("drive get %s: %w", id, err)
	}
	if f.MimeType == folderType {
		return nil, ErrIsFolder
	}
	if f.Size > limit {
		return nil, tooLarge
	}
	resp, contentType, err := c.download(f)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := cloud.ReadLimited(resp.Body, resp.ContentLength, limit)
	if errors.Is(err, cloud.ErrObjectTooLarge) {
		return nil, tooLarge
	}
	if err != nil {
		return nil, fmt.Errorf("drive read %s: %w", id, err)
	}
	out := map[string]any{"name": f.Name, "contentType": contentType, "size": len(data)}
	switch {
	case key != "":
		saved, err := c.files.Put(c.ctx, key, data)
		if err != nil {
			return nil, err
		}
		out["file"] = saved
	case utf8.Valid(data):
		out["content"] = string(data)
	default:
		out["contentBase64"] = base64.StdEncoding.EncodeToString(data)
	}
	return out, nil
}

// download opens the content of a file. Docs, Sheets and Slides have no bytes of their own, so
// Google converts them.
func (c *call) download(f *drive.File) (*http.Response, string, error) {
	contentType := f.MimeType
	var resp *http.Response
	var err error
	if strings.HasPrefix(f.MimeType, googleTypePrefix) {
		format := c.input.GetStr("exportAs")
		if format == "" {
			format = defaultExports[f.MimeType]
		}
		if format == "" {
			return nil, "", fmt.Errorf("%w (%s)", ErrNoExport, f.MimeType)
		}
		contentType = format
		if full, ok := exportTypes[strings.ToLower(format)]; ok {
			contentType = full
		}
		resp, err = c.drive.Files.Export(f.Id, contentType).Context(c.ctx).Download()
	} else {
		resp, err = c.drive.Files.Get(f.Id).Context(c.ctx).SupportsAllDrives(true).Download()
	}
	if err != nil {
		return nil, "", fmt.Errorf("drive download %s: %w", f.Id, err)
	}
	return resp, contentType, nil
}

// folderAndName reads the inputs of the functions that create something in a folder.
func (c *call) folderAndName() (string, string, error) {
	folder, name := c.input.GetStr("folderId"), c.input.GetStr("name")
	if folder == "" {
		return "", "", ErrFolderIDRequired
	}
	if name == "" {
		return "", "", ErrNameRequired
	}
	return folder, name, nil
}

func put(c *call) (map[string]any, error) {
	folder, name, err := c.folderAndName()
	if err != nil {
		return nil, err
	}
	data, err := c.files.Load(c.ctx, c.input.GetStr, files.Source{Key: "file", Text: "content", Base64: "contentBase64"})
	if err != nil {
		return nil, err
	}
	contentType := c.input.GetStr("contentType")
	if contentType == "" {
		contentType = mime.TypeByExtension(path.Ext(name))
	}
	if contentType == "" {
		contentType = defaultType
	}
	// Drive lets two files share a name, so without this check a node that runs again would leave
	// a copy each time.
	existing, more, err := c.find(text(folder)+" in parents and trashed = false and mimeType != "+text(folderType)+" and name = "+text(name), 1)
	if err != nil {
		return nil, err
	}
	overwrite, _ := c.input.Get("overwrite").(bool)
	media := googleapi.ContentType(contentType)
	var saved *drive.File
	switch {
	case len(existing) == 0:
		saved, err = c.drive.Files.Create(&drive.File{Name: name, Parents: []string{folder}}).Context(c.ctx).
			SupportsAllDrives(true).Fields(itemFields).Media(bytes.NewReader(data), media).Do()
	case !overwrite:
		return nil, fmt.Errorf("%s: %w", name, ErrExists)
	case more:
		return nil, fmt.Errorf("%s: %w", name, ErrAmbiguous)
	default:
		saved, err = c.drive.Files.Update(existing[0].Id, &drive.File{}).Context(c.ctx).
			SupportsAllDrives(true).Fields(itemFields).Media(bytes.NewReader(data), media).Do()
	}
	if err != nil {
		return nil, fmt.Errorf("drive put %s: %w", name, err)
	}
	return item(saved), nil
}

func move(c *call) (map[string]any, error) {
	id, folder, name := c.input.GetStr("fileId"), c.input.GetStr("folderId"), c.input.GetStr("name")
	if id == "" {
		return nil, ErrFileIDRequired
	}
	if folder == "" && name == "" {
		return nil, ErrNothingToMove
	}
	update := c.drive.Files.Update(id, &drive.File{Name: name}).Context(c.ctx).SupportsAllDrives(true).Fields(itemFields)
	if folder != "" {
		current, err := c.drive.Files.Get(id).Context(c.ctx).SupportsAllDrives(true).Fields("parents").Do()
		if err != nil {
			return nil, fmt.Errorf("drive get %s: %w", id, err)
		}
		update.AddParents(folder).RemoveParents(strings.Join(current.Parents, ","))
	}
	moved, err := update.Do()
	if err != nil {
		return nil, fmt.Errorf("drive move %s: %w", id, err)
	}
	return item(moved), nil
}

func createFolder(c *call) (map[string]any, error) {
	parent, name, err := c.folderAndName()
	if err != nil {
		return nil, err
	}
	existing, _, err := c.find(text(parent)+" in parents and trashed = false and mimeType = "+text(folderType)+" and name = "+text(name), 1)
	if err != nil {
		return nil, err
	}
	var folder *drive.File
	created := len(existing) == 0
	if created {
		folder, err = c.drive.Files.Create(&drive.File{Name: name, MimeType: folderType, Parents: []string{parent}}).
			Context(c.ctx).SupportsAllDrives(true).Fields(itemFields).Do()
		if err != nil {
			return nil, fmt.Errorf("drive create folder %s: %w", name, err)
		}
	} else {
		folder = existing[0]
	}
	return map[string]any{"folderId": folder.Id, "name": folder.Name, "link": folder.WebViewLink, "created": created}, nil
}

// trash moves a file to the trash, where its owner can get it back. Nothing is deleted for good.
func trash(c *call) (map[string]any, error) {
	id := c.input.GetStr("fileId")
	if id == "" {
		return nil, ErrFileIDRequired
	}
	f, err := c.drive.Files.Update(id, &drive.File{Trashed: true}).Context(c.ctx).SupportsAllDrives(true).Fields(itemFields).Do()
	if err != nil {
		return nil, fmt.Errorf("drive trash %s: %w", id, err)
	}
	return item(f), nil
}
