package ai

import (
	"errors"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/open-source-cloud/fuse/internal/llm"
)

// fakeUsageRecorder captures RecordUsage / RecordCall invocations.
type fakeUsageRecorder struct {
	mu     sync.Mutex
	usage  []llm.Usage
	status []string
}

func (f *fakeUsageRecorder) RecordUsage(_, _, _ string, u llm.Usage) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.usage = append(f.usage, u)
}

func (f *fakeUsageRecorder) RecordCall(_, _, _, status string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status = append(f.status, status)
}

func (f *fakeUsageRecorder) snapshot() ([]llm.Usage, []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]llm.Usage(nil), f.usage...), append([]string(nil), f.status...)
}

func TestChat_RecordsUsageMetrics(t *testing.T) {
	tests := []struct {
		name       string
		reply      reply
		wantStatus string
		wantUsage  []llm.Usage
	}{
		{
			name:       "success",
			reply:      reply{parts: finalAnswer("hi").parts, usage: llm.Usage{PromptTokens: 3, CompletionTokens: 4, TotalTokens: 7}},
			wantStatus: "success",
			wantUsage:  []llm.Usage{{PromptTokens: 3, CompletionTokens: 4, TotalTokens: 7}},
		},
		{name: "error", reply: reply{err: errors.New("boom")}, wantStatus: "error"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := &fakeUsageRecorder{}

			runFunction(t, makeChatFunction(registryWith(&fakeModel{replies: []reply{tt.reply}}), rec), "", map[string]any{"input": "hello"})

			usage, status := rec.snapshot()
			assert.Equal(t, tt.wantUsage, usage)
			assert.Equal(t, []string{tt.wantStatus}, status)
		})
	}
}
