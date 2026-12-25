package pdf

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func FuzzParsePages_anySelection_staysInsideTheFile(f *testing.F) {
	for _, spec := range []string{"", "1-3,7", "5-", "0", "3-1", "1,1,1", "-", "99999999999999999999"} {
		f.Add(spec, 10)
	}
	f.Fuzz(func(t *testing.T, spec string, count int) {
		count = max(0, count%1000)
		pages, err := ParsePages(spec, count)
		if err != nil {
			require.ErrorIs(t, err, ErrBadPages)
			return
		}
		for _, page := range pages {
			require.True(t, page >= 0 && page < count, "page %d of %d", page, count)
		}
	})
}
