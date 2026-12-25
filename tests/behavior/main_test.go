package main

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A test that was renamed or removed would leave its promise without a check, and nobody would see it.
func TestCatalog_everyTestExists(t *testing.T) {
	existing := map[string]bool{}
	declared := regexp.MustCompile(`(?m)^func ((?:Test|Fuzz)\w+)\(`)
	for _, dir := range []string{"../../internal", "../../pkg", "../../tests"} {
		require.NoError(t, filepath.WalkDir(dir, func(path string, _ fs.DirEntry, err error) error {
			if err != nil || !strings.HasSuffix(path, "_test.go") {
				return err
			}
			source, err := os.ReadFile(path) //nolint:gosec // a file of this repository
			for _, found := range declared.FindAllSubmatch(source, -1) {
				existing[string(found[1])] = true
			}
			return err
		}))
	}

	for _, a := range catalog {
		for _, p := range a.promises {
			assert.NotEqual(t, len(p.tests) == 0, p.missing == "", "%q needs tests, or the reason why it has none", p.text)
			for _, name := range p.tests {
				assert.True(t, existing[name], "%q names %s, which does not exist", p.text, name)
			}
		}
	}
}

func TestVerdict(t *testing.T) {
	report := `{"Action":"pass","Test":"TestA"}
{"Action":"fail","Test":"TestB/one"}
{"Action":"fail","Test":"TestB"}
{"Action":"pass","Test":"TestB"}
{"Action":"skip","Test":"TestC"}
not JSON
{"Action":"pass"}`
	results := map[string]outcome{}
	require.NoError(t, read(strings.NewReader(report), results))

	for want, p := range map[string]promise{
		"holds":                   {tests: []string{"TestA"}},
		"**BROKEN**":              {tests: []string{"TestA", "TestB"}},
		"holds, 1 of 2 tests ran": {tests: []string{"TestA", "TestC"}},
		"not tested in this run":  {tests: []string{"TestC", "TestD"}},
		"no test":                 {missing: "why"},
	} {
		assert.Equal(t, want, verdict(&p, results))
	}
}

func TestWrite_showsWhatBrokeAndWhatHasNoTest(t *testing.T) {
	var summary strings.Builder

	require.NoError(t, write(&summary, map[string]outcome{
		"TestFault_databaseAway_noRunIsLostAndNoStepGoesOnUnsaved": failed, "TestE2E_webhookAPI_auth": passed,
	}))

	assert.Contains(t, summary.String(), "1 promises hold, 1 are broken")
	assert.Contains(t, summary.String(), "| A webhook with a key refuses who does not have it | holds |")
	assert.Contains(t, summary.String(), "is stored | **BROKEN** |")
	assert.Contains(t, summary.String(), "| The disk is full, or the clock of a replica jumps | not tested |")
	assert.NotContains(t, summary.String(), "### Upgrades")
}
