package fiscal

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func FuzzParseXML_anyNote_isReadOrRefused(f *testing.F) {
	notes, err := filepath.Glob("testdata/*.xml")
	require.NoError(f, err)
	require.NotEmpty(f, notes)
	for _, file := range notes {
		raw, err := os.ReadFile(file) //nolint:gosec // files of the repository
		require.NoError(f, err)
		f.Add(raw)
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		document, err := parseXML(raw)
		if err == nil {
			require.NotNil(t, document)
		}
	})
}

// A text cut into pieces by comments was copied again for each piece: a file of 2 MB took ten seconds.
func TestParseXML_textCutByComments_isReadInOneGo(t *testing.T) {
	pieces := int(maxFileSize) / len("a<!---->")
	begun := time.Now()

	note, err := parseXML([]byte("<a>" + strings.Repeat("a<!---->", pieces-1) + "</a>"))

	require.NoError(t, err)
	assert.Len(t, note.text, pieces-1)
	assert.Less(t, time.Since(begun), 20*time.Second)
}
