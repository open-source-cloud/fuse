package packages

import (
	"testing"

	"github.com/open-source-cloud/fuse/internal/packages/functions/ocr"
	pdfpkg "github.com/open-source-cloud/fuse/internal/packages/functions/pdf"
	"github.com/open-source-cloud/fuse/internal/pdf"
	"github.com/stretchr/testify/assert"
)

func TestListTools_PDFAndOCR(t *testing.T) {
	engine := pdf.New(pdf.Options{})
	reg := &MemoryRegistry{packages: make(map[string]*LoadedPackage)}
	reg.Register(pdfpkg.New(nil, engine))
	reg.Register(ocr.New(ocr.Options{Engine: engine}))

	ids := toolIDSet(NewAgentToolRegistry(reg).ListTools())

	assert.Contains(t, ids, pdfpkg.PackageID+"/"+pdfpkg.ToMarkdownFunctionID)
	assert.True(t, ids[ocr.PackageID+"/"+ocr.TesseractFunctionID].OptIn)
	for _, id := range []string{ocr.DatalabFunctionID, ocr.DatalabExtractFunctionID} {
		assert.NotContains(t, ids, ocr.PackageID+"/"+id)
	}
}
