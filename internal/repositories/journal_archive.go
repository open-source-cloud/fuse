package repositories

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"

	"github.com/open-source-cloud/fuse/internal/workflow"
	"github.com/open-source-cloud/fuse/pkg/objectstore"
)

// firstSequence is the sequence of the first entry of every journal. A journal whose rows start later, or
// that has no rows, may have the entries before them in its archive.
const firstSequence = 1

// archivedEntry is a journal entry as its row had it: a small payload is here, and a large one stays in
// its own object, which only the key says.
type archivedEntry struct {
	workflow.JournalEntry
	Input  *archivedPayload `json:"input,omitempty"`
	Result *archivedPayload `json:"result,omitempty"`
	Data   *archivedPayload `json:"data,omitempty"`
}

type archivedPayload struct {
	Value json.RawMessage `json:"value,omitempty"`
	Key   *string         `json:"key,omitempty"`
}

// JournalArchiveKey is the object with the archived journal of an execution (ADR-0117). It is in the folder
// of the execution, so it is deleted with it.
func JournalArchiveKey(workflowID string) string {
	return fmt.Sprintf("workflows/%s/journal/archive.json.gz", workflowID)
}

// StoreJournalArchive writes the entries to the archive of the execution, in place of the one it had.
func StoreJournalArchive(ctx context.Context, store objectstore.ObjectStore, workflowID string, entries []workflow.JournalEntry, payloads []JournalPayloads) error {
	archived := make([]archivedEntry, len(entries))
	for i, entry := range entries {
		archived[i] = archivedEntry{
			JournalEntry: entry,
			Input:        toArchive(payloads[i].Input),
			Result:       toArchive(payloads[i].Result),
			Data:         toArchive(payloads[i].Data),
		}
	}
	var buf bytes.Buffer
	zip := gzip.NewWriter(&buf)
	if err := json.NewEncoder(zip).Encode(archived); err != nil {
		return fmt.Errorf("encode archive: %w", err)
	}
	if err := zip.Close(); err != nil {
		return fmt.Errorf("compress archive: %w", err)
	}
	return store.Put(ctx, JournalArchiveKey(workflowID), buf.Bytes())
}

// LoadJournalArchive reads the entries of the archive, without what is in objects of their own.
func LoadJournalArchive(ctx context.Context, store objectstore.ObjectStore, workflowID string) ([]workflow.JournalEntry, []JournalPayloads, error) {
	data, err := store.Get(ctx, JournalArchiveKey(workflowID))
	if err != nil {
		return nil, nil, fmt.Errorf("get archive: %w", err)
	}
	zip, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, nil, fmt.Errorf("open archive: %w", err)
	}
	// Reading to the end checks the checksum, which a decoder that stops after the value would not.
	content, err := io.ReadAll(zip)
	if err != nil {
		return nil, nil, fmt.Errorf("read archive: %w", err)
	}
	var archived []archivedEntry
	if err := json.Unmarshal(content, &archived); err != nil {
		return nil, nil, fmt.Errorf("decode archive: %w", err)
	}
	entries := make([]workflow.JournalEntry, len(archived))
	payloads := make([]JournalPayloads, len(archived))
	for i, a := range archived {
		entries[i] = a.JournalEntry
		payloads[i] = JournalPayloads{Input: fromArchive(a.Input), Result: fromArchive(a.Result), Data: fromArchive(a.Data)}
	}
	return entries, payloads, nil
}

// MayBeArchived reports whether entries that come from rows lack the start of the journal.
func MayBeArchived(rows []workflow.JournalEntry) bool {
	return len(rows) == 0 || rows[0].Sequence > firstSequence
}

// ArchivedBefore returns how many archived entries come before the rows. The others are in the rows too,
// when the execution was archived while they were being read.
func ArchivedBefore(archived, rows []workflow.JournalEntry) int {
	n := len(archived)
	for len(rows) > 0 && n > 0 && archived[n-1].Sequence >= rows[0].Sequence {
		n--
	}
	return n
}

// FailedEntries returns the failures among archived entries, as JournalRepository.FindFailed does.
func FailedEntries(archived []workflow.JournalEntry) []workflow.JournalEntry {
	var failed []workflow.JournalEntry
	for _, entry := range archived {
		if entry.Type == workflow.JournalStepFailed {
			failed = append(failed, entry)
		}
	}
	return failed
}

func toArchive(p StoredPayload) *archivedPayload {
	if p.Row == nil && p.Key == nil {
		return nil
	}
	return &archivedPayload{Value: p.Row, Key: p.Key}
}

func fromArchive(p *archivedPayload) StoredPayload {
	if p == nil {
		return StoredPayload{}
	}
	return StoredPayload{Row: p.Value, Key: p.Key}
}
