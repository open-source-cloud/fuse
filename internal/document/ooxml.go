package document

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"fmt"
	"strings"
	"time"
)

// Word and PowerPoint files are zip files of XML parts (ECMA-376). The writers here make the few
// parts these documents need.

const (
	xmlHeader  = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n"
	relsNS     = "http://schemas.openxmlformats.org/package/2006/relationships"
	relTypes   = "http://schemas.openxmlformats.org/officeDocument/2006/relationships/"
	namespaces = `xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" ` +
		`xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"`
	emuPerMM    = 36000
	emuPerPixel = 9525
	emuPerPoint = 12700
	twipsPerMM  = 1440 / 25.4
)

// esc escapes text for XML. Characters XML cannot hold are replaced.
func esc(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s)) // a strings.Builder does not fail
	return b.String()
}

// ooxml is an Office file being written
type ooxml struct {
	buf       bytes.Buffer
	zip       *zip.Writer
	overrides strings.Builder
	media     map[*byte]string
	err       error
}

func newOOXML() *ooxml {
	o := &ooxml{media: map[*byte]string{}}
	o.zip = zip.NewWriter(&o.buf)
	return o
}

func (o *ooxml) write(name string, data []byte) {
	if o.err != nil {
		return
	}
	w, err := o.zip.Create(name)
	if err == nil {
		_, err = w.Write(data)
	}
	o.err = err
}

// part adds an XML part with its content type
func (o *ooxml) part(name, contentType, body string) {
	o.write(name, []byte(xmlHeader+body))
	fmt.Fprintf(&o.overrides, `<Override PartName="/%s" ContentType="%s"/>`, name, contentType)
}

// picture adds a picture once and returns its file name in the media folder
func (o *ooxml) picture(folder string, img *Image) string {
	key := &img.Data[0]
	if name, ok := o.media[key]; ok {
		return name
	}
	name := fmt.Sprintf("image%d.%s", len(o.media)+1, img.Format)
	o.write(folder+"/media/"+name, img.Data)
	o.media[key] = name
	return name
}

// finish adds the parts every Office file has. main is the part that opens first.
func (o *ooxml) finish(main, title, author string) ([]byte, error) {
	now := time.Now().UTC().Format(time.RFC3339)
	o.part("docProps/core.xml", "application/vnd.openxmlformats-package.core-properties+xml",
		`<cp:coreProperties xmlns:cp="http://schemas.openxmlformats.org/package/2006/metadata/core-properties" `+
			`xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:dcterms="http://purl.org/dc/terms/" `+
			`xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance"><dc:title>`+esc(title)+`</dc:title><dc:creator>`+esc(author)+
			`</dc:creator><dcterms:created xsi:type="dcterms:W3CDTF">`+now+`</dcterms:created></cp:coreProperties>`)
	var root relations
	root.add("officeDocument", main)
	root.items = append(root.items, `<Relationship Id="rId2" Type="`+
		`http://schemas.openxmlformats.org/package/2006/relationships/metadata/core-properties" Target="docProps/core.xml"/>`)
	o.write("_rels/.rels", []byte(root.xml()))
	o.write("[Content_Types].xml", []byte(xmlHeader+
		`<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">`+
		`<Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>`+
		`<Default Extension="xml" ContentType="application/xml"/><Default Extension="png" ContentType="image/png"/>`+
		`<Default Extension="jpeg" ContentType="image/jpeg"/>`+o.overrides.String()+`</Types>`))
	if o.err != nil {
		return nil, o.err
	}
	if err := o.zip.Close(); err != nil {
		return nil, err
	}
	return o.buf.Bytes(), nil
}

// relations are the links from one part to others
type relations struct {
	items []string
	ids   map[string]string
}

// add links to a part, or to a web address when kind is hyperlink, and returns the link's id.
func (r *relations) add(kind, target string) string {
	key := kind + " " + target
	if id, ok := r.ids[key]; ok {
		return id
	}
	id := fmt.Sprintf("rId%d", len(r.items)+1)
	mode := ""
	if kind == "hyperlink" {
		mode = ` TargetMode="External"`
	}
	r.items = append(r.items, fmt.Sprintf(`<Relationship Id="%s" Type="%s%s" Target="%s"%s/>`, id, relTypes, kind, esc(target), mode))
	if r.ids == nil {
		r.ids = map[string]string{}
	}
	r.ids[key] = id
	return id
}

func (r *relations) xml() string {
	return xmlHeader + `<Relationships xmlns="` + relsNS + `">` + strings.Join(r.items, "") + `</Relationships>`
}
