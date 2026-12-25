package email

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
)

// The SMTP receiver gives Parse whatever a stranger sends.
func FuzzParse_anyMessage_isReadOrRefused(f *testing.F) {
	f.Add([]byte("From: a@example.com\r\nTo: b@example.com\r\nSubject: hi\r\n\r\ntext"))
	f.Add([]byte("From: a@example.com\r\nContent-Type: multipart/mixed; boundary=x\r\n\r\n--x\r\nContent-Type: text/html\r\n\r\n<p>hi</p>\r\n" +
		"--x\r\nContent-Disposition: attachment; filename=\"../a.txt\"\r\nContent-Transfer-Encoding: base64\r\n\r\naGk=\r\n--x--\r\n"))
	f.Add([]byte("Subject: =?utf-8?q?caf=C3=A9?=\r\nDate: nonsense\r\n\r\n"))
	f.Fuzz(func(t *testing.T, raw []byte) {
		out, err := Parse(t.Context(), raw, files.New(objectstore.NewMemoryObjectStore()))
		if err != nil {
			assert.Nil(t, out)
		}
	})
}
