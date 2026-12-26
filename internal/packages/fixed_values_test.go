package packages

import (
	"slices"
	"strings"
	"testing"

	"github.com/open-source-cloud/fuse/pkg/workflow"
	"github.com/stretchr/testify/assert"
)

// The SDKs make types from these lists, so a list must have the default, and no value twice.
func TestInternalPackages_FixedValues(t *testing.T) {
	// Arrange
	lists := map[string][]string{}

	// Act
	for _, pkg := range (&DefaultInternalPackages{}).List() {
		for _, fn := range pkg.Functions {
			for _, p := range fn.Metadata.Input.Parameters {
				values, ok := fixedValues(p)
				if !ok {
					continue
				}
				name := pkg.ID + "/" + fn.ID + " " + p.Name
				lists[name] = values

				// Assert
				assert.NotContains(t, values, "", name)
				assert.Len(t, slices.Compact(slices.Sorted(slices.Values(values))), len(values), name)
				if def, _ := p.Default.(string); def != "" {
					assert.Contains(t, values, def, name)
				}
			}
		}
	}
	for name, want := range map[string][]string{
		"fuse/pkg/http/request method":                   {"GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS"},
		"fuse/pkg/sql/query driver":                      {"postgres", "mysql"},
		"fuse/pkg/data/map onError":                      {"fail", "skip"},
		"fuse/pkg/email/send security":                   {"starttls", "tls", "none"},
		"fuse/pkg/telegram/send-message parseMode":       {"MarkdownV2", "HTML", "Markdown"},
		"fuse/pkg/resend/contact-properties/create type": {"string", "number", "boolean"},
		"fuse/pkg/media/render fit":                      {"crop", "pad", "blur"},
	} {
		assert.Equal(t, want, lists[name], name)
	}
}

func fixedValues(p workflow.ParameterSchema) ([]string, bool) {
	for _, rule := range p.Validations {
		if list, ok := strings.CutPrefix(rule, "in="); ok {
			return strings.Split(list, ","), true
		}
	}
	return nil, false
}
