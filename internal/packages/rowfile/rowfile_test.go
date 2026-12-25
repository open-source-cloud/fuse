package rowfile_test

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/open-source-cloud/fuse/internal/packages/files"
	"github.com/open-source-cloud/fuse/internal/packages/rowfile"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWriteAndRead(t *testing.T) {
	// Arrange
	store := files.New(objectstore.NewMemoryObjectStore())
	want := []map[string]any{
		{"id": int64(9007199254740993), "name": "a <b> & c\nd", "tags": []any{"x", int64(2)}},
		{"id": int64(2), "address": map[string]any{"zip": nil, "lat": 1.5}},
		{"id": uint64(18446744073709551615), "ok": true},
	}

	// Act
	ref, err := rowfile.Write(t.Context(), store, "rows.jsonl.gz", "customer@2", func(add func(any) error) error {
		for _, row := range want {
			if err := add(row); err != nil {
				return err
			}
		}
		return nil
	})
	require.NoError(t, err)

	// Assert: the reference survives the journal, which stores it as JSON
	stored, err := json.Marshal(ref.Output())
	require.NoError(t, err)
	var output map[string]any
	require.NoError(t, json.Unmarshal(stored, &output))
	parsed, err := rowfile.ParseRef(output)
	require.NoError(t, err)
	assert.Equal(t, rowfile.Ref{File: "rows.jsonl.gz", DataModel: "customer@2", Count: 3}, parsed)

	for skip := range 4 {
		var got []map[string]any
		var lines []int
		require.NoError(t, rowfile.Read(t.Context(), store, parsed, skip, func(line int, row map[string]any) error {
			got, lines = append(got, row), append(lines, line)
			return nil
		}))
		assert.ElementsMatch(t, want[skip:], got)
		if skip < 3 {
			assert.Equal(t, skip+1, lines[0])
		}
	}
}

func TestWrite_FailureLeavesNoFile(t *testing.T) {
	errSource := errors.New("the query failed")
	fail := func(add func(any) error) error {
		if err := add(map[string]any{"id": 1}); err != nil {
			return err
		}
		return errSource
	}
	endless := func(add func(any) error) error {
		for i := 0; ; i++ {
			if err := add(map[string]any{"id": i}); err != nil {
				return err
			}
		}
	}
	tests := map[string]struct {
		produce func(func(any) error) error
		want    error
	}{
		"the source fails":          {produce: fail, want: errSource},
		"the file passes its limit": {produce: endless, want: files.ErrTooLarge},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			store := files.New(objectstore.NewMemoryObjectStore()).WithMaxStreamSize(1 << 20)

			_, err := rowfile.Write(t.Context(), store, "a", "", tt.produce)

			require.ErrorIs(t, err, tt.want)
			exists, err := store.Exists(t.Context(), "a")
			require.NoError(t, err)
			assert.False(t, exists)
		})
	}
}

func TestRead_RefusesACutFile(t *testing.T) {
	store := files.New(objectstore.NewMemoryObjectStore())
	ref, err := rowfile.Write(t.Context(), store, "a", "", func(add func(any) error) error {
		return add(map[string]any{"id": 1})
	})
	require.NoError(t, err)
	data, err := store.Get(t.Context(), "a")
	require.NoError(t, err)
	_, err = store.Put(t.Context(), "a", data[:len(data)-6])
	require.NoError(t, err)

	err = rowfile.Read(t.Context(), store, ref, 0, func(int, map[string]any) error { return nil })

	require.Error(t, err)
}

func TestParseRef_RefusesOtherValues(t *testing.T) {
	for _, v := range []any{nil, "a.csv", []any{}, map[string]any{"file": "a"}, map[string]any{"format": "jsonl"}} {
		_, err := rowfile.ParseRef(v)
		assert.ErrorIs(t, err, rowfile.ErrBadRef, "%v", v)
	}
}

func TestDecoder(t *testing.T) {
	decoder := rowfile.NewDecoder()
	tests := map[string]struct {
		line string
		want map[string]any
	}{
		"every type":     {`{"a":1,"b":-2.5,"c":"x\n\u00e9","d":true,"e":null,"f":[1,[],{}],"g":{"h":false}}`, map[string]any{"a": int64(1), "b": -2.5, "c": "x\né", "d": true, "e": nil, "f": []any{int64(1), []any{}, map[string]any{}}, "g": map[string]any{"h": false}}},
		"large numbers":  {`{"a":9007199254740993,"b":18446744073709551615,"c":1e3}`, map[string]any{"a": int64(9007199254740993), "b": uint64(18446744073709551615), "c": 1000.0}},
		"repeated field": {`{"a":1,"a":2}`, map[string]any{"a": int64(2)}},
		"bad text":       {"{\"a\":\"x\xff\"}", map[string]any{"a": "x\ufffd"}},
		"empty":          {` {} `, map[string]any{}},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			got, err := decoder.Decode([]byte(tt.line))

			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
	for _, line := range []string{``, `{`, `{"a"`, `{"a":1`, `{"a":[1`, `{"a" 1}`, `[1]`, `null`, `1`, `{a:1}`} {
		_, err := decoder.Decode([]byte(line))
		require.Error(t, err, line)
	}
}

type brokenStore struct {
	objectstore.ObjectStore
	objectstore.Streamer
}

// The rows are stored in a goroutine, where a panic would stop the engine.
func TestWrite_APanicOfTheStoreIsAnError(t *testing.T) {
	_, err := rowfile.Write(t.Context(), files.New(brokenStore{}), "rows", "", func(add func(any) error) error {
		return add(map[string]any{"a": 1})
	})

	require.ErrorContains(t, err, "storing the rows failed")
}
