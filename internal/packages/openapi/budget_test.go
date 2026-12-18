package openapi

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// joined builds n comma-separated items made by item(i).
func joined(n int, item func(i int) string) string {
	var b strings.Builder
	for i := range n {
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString(item(i))
	}
	return b.String()
}

// specWithSharedPathItem builds a document whose n paths all $ref one path item.
func specWithSharedPathItem(n int, item, components string) []byte {
	paths := joined(n, func(i int) string { return fmt.Sprintf(`"/p%d":{"$ref":"#/components/pathItems/Shared"}`, i) })
	return []byte(`{"openapi":"3.1.0","info":{"title":"Big","version":"1"},"servers":[{"url":"https://api.example.com"}],
"paths":{` + paths + `},"components":{"pathItems":{"Shared":` + item + `}` + components + `}}`)
}

func packageJSONSize(t *testing.T, result *Result) int {
	t.Helper()
	out, err := json.Marshal(result.Package)
	require.NoError(t, err)
	return len(out)
}

func TestConvert_HugeEnumOnManyParameters_IsSummarized(t *testing.T) {
	// Arrange: one 200,000-value enum referenced by 50 parameters on 20 operations.
	enum := joined(200_000, func(i int) string { return fmt.Sprintf(`"v%d"`, i) })
	params := joined(50, func(i int) string {
		return fmt.Sprintf(`{"name":"q%d","in":"query","schema":{"$ref":"#/components/schemas/Big"}}`, i)
	})
	raw := specWithOperations(20, func(i int) string {
		return fmt.Sprintf(`{"operationId":"op%d","parameters":[%s],"responses":{"200":{"description":"ok"}}}`, i, params)
	}, `{"schemas":{"Big":{"type":"string","enum":[`+enum+`]}}}`)

	// Act
	result, err := convertWithin(t, 5*time.Second, raw)

	// Assert
	require.NoError(t, err)
	param, ok := paramByName(functionByID(t, result.Package, "op0").Metadata.Input.Parameters, "q0")
	require.True(t, ok)
	assert.Equal(t, "One of: "+strings.Join(strings.Split(joined(maxEnumValues, func(i int) string { return fmt.Sprintf("v%d", i) }), ","), ", ")+", ....", param.Description)
	assert.Less(t, packageJSONSize(t, result), 1<<20)
}

func TestDescribe_LongTextAndLargeEnumValues_AreClipped(t *testing.T) {
	// Arrange
	schema := map[string]any{"enum": []any{strings.Repeat("x", 10_000), map[string]any{"a": 1}, 7}}

	// Act
	desc := describe(strings.Repeat("é", 5_000), schema)

	// Assert
	assert.LessOrEqual(t, len(desc), maxDescriptionBytes)
	assert.True(t, strings.HasSuffix(desc, "..."))
	assert.True(t, strings.HasPrefix(describe("", schema), "One of: xxx"))
	assert.Contains(t, describe("", schema), "..., ..., 7.")
}

func TestScalarDefault_DropsLargeAndNonScalarValues(t *testing.T) {
	tests := []struct {
		name  string
		value any
		want  any
	}{
		{"short string", "abc", "abc"},
		{"number", 3.5, 3.5},
		{"bool", true, true},
		{"long string", strings.Repeat("x", maxDefaultBytes+1), nil},
		{"object", map[string]any{"a": 1}, nil},
		{"array", []any{1, 2}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, scalarDefault(tt.value))
		})
	}
}

func TestConvert_HugeRefPointer_IsRejectedCheaply(t *testing.T) {
	// Arrange: 1,000 operations share a path item whose parameter $refs a 1 MB pointer.
	pointer := "#/" + strings.Repeat("a", 1<<20)
	raw := specWithSharedPathItem(maxOperations,
		`{"parameters":[{"$ref":"`+pointer+`"}],"get":{"responses":{"200":{"description":"ok"}}}}`, "")

	// Act
	result, err := convertWithin(t, 5*time.Second, raw)

	// Assert: every operation is skipped as unresolvable
	require.ErrorIs(t, err, ErrNoOperations)
	require.Len(t, result.Skipped, maxOperations)
	assert.Equal(t, "unresolvable parameter reference", result.Skipped[0].Reason)
}

func TestResolve_StopsAtTheFirstMissingSegmentAndMemoizes(t *testing.T) {
	// Arrange
	doc := &document{
		budget: &budget{ctx: context.Background()},
		root:   map[string]any{"a": map[string]any{"b": map[string]any{"type": "string"}}},
		refs:   map[string]map[string]any{},
	}
	deep := "#/missing" + strings.Repeat("/x", maxRefSegments-1)

	// Act
	found := doc.resolve(map[string]any{"$ref": "#/a/b"})
	missing := doc.resolve(map[string]any{"$ref": deep})
	tooDeep := doc.resolve(map[string]any{"$ref": deep + "/x"})

	// Assert
	assert.Equal(t, "string", found["type"])
	assert.Nil(t, missing)
	assert.Nil(t, tooDeep)
	assert.Contains(t, doc.refs, "#/a/b")
	assert.Contains(t, doc.refs, deep)
	assert.NotContains(t, doc.refs, deep+"/x")
}

func TestConvert_ManyDanglingPathItems_AreCharged(t *testing.T) {
	// Arrange: 100,000 path items that $ref nothing; none has an operation.
	paths := joined(100_000, func(i int) string { return fmt.Sprintf(`"/p%d":{"$ref":"#/nope"}`, i) })
	raw := []byte(`{"openapi":"3.1.0","info":{"title":"x","version":"1"},"paths":{` + paths + `}}`)

	// Act
	_, err := convertWithin(t, 10*time.Second, raw)

	// Assert
	require.ErrorIs(t, err, ErrNoOperations)
}

func TestConvert_CanceledWhileReadingPathItems_Stops(t *testing.T) {
	// Arrange: path items without operations, so only the path-item loop sees ctx.
	paths := joined(10, func(i int) string { return fmt.Sprintf(`"/p%d":{}`, i) })
	raw := []byte(`{"openapi":"3.1.0","info":{"title":"x","version":"1"},"paths":{` + paths + `}}`)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	// Act
	_, err := Convert(ctx, raw, Options{})

	// Assert
	require.ErrorIs(t, err, context.Canceled)
}

func TestConvert_ServerVariableAmplification_IsRejected(t *testing.T) {
	// Arrange: a short URL that repeats one variable whose default is 10 KB.
	url := "https://" + strings.Repeat("{v}", 500)
	raw := []byte(`{"openapi":"3.0.3","info":{"title":"x","version":"1"},
"servers":[{"url":"` + url + `","variables":{"v":{"default":"` + strings.Repeat("a", 10_000) + `"}}}],
"paths":{"/a":{"get":{"responses":{"200":{"description":"ok"}}}}}}`)

	// Act
	_, err := convertWithin(t, 5*time.Second, raw)

	// Assert
	require.ErrorIs(t, err, ErrInvalidDocument)
	assert.Contains(t, err.Error(), "server URL is longer")
}

func TestConvert_SharedLongParameterNames_HitTheOutputBudget(t *testing.T) {
	// Arrange: 1,000 operations share 40 parameters with 1 KB names, about 90 MB of package.
	params := joined(40, func(i int) string {
		return fmt.Sprintf(`{"name":"q%d%s","in":"query","schema":{"type":"string"}}`, i, strings.Repeat("n", 1024))
	})
	raw := specWithSharedPathItem(maxOperations, `{"parameters":[`+params+`],"get":{"responses":{"200":{"description":"ok"}}}}`, "")

	// Act
	_, err := convertWithin(t, 5*time.Second, raw)

	// Assert
	require.ErrorIs(t, err, ErrInvalidDocument)
	assert.Contains(t, err.Error(), "generated package would be larger")
}

func TestConvert_SharedHugeSecurityList_HitsTheWorkBudget(t *testing.T) {
	// Arrange: a 100,000-alternative global security list, paid again by each of 1,000 operations.
	alternatives := joined(100_000, func(int) string { return `{"k":[]}` })
	raw := specWithOperations(maxOperations, func(int) string {
		return `{"responses":{"200":{"description":"ok"}}}`
	}, `{"securitySchemes":{"k":{"type":"http","scheme":"bearer"}}},"security":[`+alternatives+`]`)

	// Act
	_, err := convertWithin(t, 5*time.Second, raw)

	// Assert
	require.ErrorIs(t, err, ErrInvalidDocument)
	assert.Contains(t, err.Error(), "too large or complex")
}

// TestConvert_AdversarialDocuments_AreBounded feeds shapes that cost nothing to write and much to
// expand. Each must finish fast, either converted to a small package or rejected.
func TestConvert_AdversarialDocuments_AreBounded(t *testing.T) {
	bigExample := `"` + strings.Repeat("e", 2<<20) + `"`
	wideSchema := `{"type":"object","properties":{` +
		joined(2000, func(i int) string { return fmt.Sprintf(`"f%d":{"type":"string"}`, i) }) + `}}`
	nested := strings.Repeat(`{"type":"object","additionalProperties":`, 2000) + `{"type":"string"}` + strings.Repeat("}", 2000)
	bodyRef := func(schema string) func(int) string {
		return func(i int) string {
			return fmt.Sprintf(`{"operationId":"op%d","requestBody":{"content":{"application/json":{"schema":{"$ref":"#/components/schemas/%s"}}}},
"responses":{"200":{"description":"ok"}}}`, i, schema)
		}
	}
	tests := []struct {
		name    string
		raw     []byte
		wantErr error
	}{
		{
			name: "huge example on a body shared by every operation",
			raw: specWithOperations(maxOperations, bodyRef("Ex"),
				`{"schemas":{"Ex":{"type":"object","example":`+bigExample+`,"properties":{"a":{"type":"string","example":`+bigExample+`}}}}}`),
		},
		{
			name: "100,000-member oneOf shared by every operation",
			raw: specWithOperations(maxOperations, bodyRef("One"),
				`{"schemas":{"One":{"oneOf":[`+joined(100_000, func(int) string { return `{"$ref":"#/components/schemas/One"}` })+`]}}}`),
		},
		{
			name: "allOf of 2,000 copies of a 2,000-property schema",
			raw: specWithOperations(maxOperations, bodyRef("All"),
				`{"schemas":{"Wide":`+wideSchema+`,"All":{"allOf":[`+joined(2000, func(int) string { return `{"$ref":"#/components/schemas/Wide"}` })+`]}}}`),
			wantErr: ErrInvalidDocument,
		},
		{
			name:    "2,000 levels of additionalProperties",
			raw:     specWithOperations(maxOperations, bodyRef("Deep"), `{"schemas":{"Deep":`+nested+`}}`),
			wantErr: nil,
		},
		{
			name: "100,000 responses with headers shared by every operation",
			raw: specWithOperations(maxOperations, func(i int) string {
				return fmt.Sprintf(`{"operationId":"op%d","responses":{"$ref":"#/components/x-many"}}`, i)
			}, `{"x-many":{`+joined(100_000, func(i int) string {
				return fmt.Sprintf(`"%d":{"description":"r","headers":{"h%d":{"schema":{"type":"string"}}}}`, 1000+i, i)
			})+`}}`),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			start := time.Now()
			result, err := convertWithin(t, 5*time.Second, tt.raw)
			t.Logf("%d KB document converted in %s", len(tt.raw)>>10, time.Since(start))
			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Less(t, packageJSONSize(t, result), maxOutputBytes)
		})
	}
}

func yamlPaths(n int) string {
	var b strings.Builder
	b.WriteString("openapi: 3.0.3\ninfo: {title: x, version: '1'}\npaths:\n")
	for i := range n {
		fmt.Fprintf(&b, "  /p%d: {}\n", i)
	}
	b.WriteString("  /a:\n    get:\n      operationId: a\n      responses: {'200': {description: ok}}\n")
	return b.String()
}

func TestConvert_YAMLWithManyKeysAndMerges_IsBounded(t *testing.T) {
	// Merge-key bomb: 200 mappings each merge one 50,000-key anchor, 10 million copied keys.
	bomb := "x-big: &big {" + joined(50_000, func(i int) string { return fmt.Sprintf("k%d: v", i) }) + "}\n" +
		"x-copies: [" + joined(200, func(int) string { return "{<<: *big}" }) + "]\n"
	tests := []struct {
		name    string
		raw     string
		wantErr error
	}{
		{name: "mapping with 100,000 keys", raw: yamlPaths(100_000)},
		{name: "merge-key bomb", raw: bomb + yamlPaths(1), wantErr: ErrInvalidDocument},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			start := time.Now()
			_, err := convertWithin(t, 10*time.Second, []byte(tt.raw))
			t.Logf("%d KB document converted in %s", len(tt.raw)>>10, time.Since(start))
			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestDecodeDocument_YAMLAnchorsAndMergeKeys(t *testing.T) {
	// Arrange
	raw := []byte("base: &base {a: 1, b: two}\nchild: {<<: *base, b: three, c: 2.5}\nlist: [*base, true, null]\n")

	// Act
	decoded, err := decodeDocument(raw)

	// Assert
	require.NoError(t, err)
	root := asMap(decoded)
	assert.Equal(t, map[string]any{"a": 1, "b": "three", "c": 2.5}, root["child"])
	assert.Equal(t, []any{map[string]any{"a": 1, "b": "two"}, true, nil}, root["list"])
}

func TestDecodeDocument_JSONNumbersMatchYAML(t *testing.T) {
	// Act
	decoded, err := decodeDocument([]byte(`{"i": 30, "f": 1.5, "big": 1e400}`))

	// Assert: 1e400 is not valid for float64, so JSON falls back to YAML parsing
	require.NoError(t, err)
	root := asMap(decoded)
	assert.Equal(t, 30, root["i"])
	assert.Equal(t, 1.5, root["f"])
}
