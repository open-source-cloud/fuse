package approval_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/open-source-cloud/fuse/internal/approval"
	"github.com/open-source-cloud/fuse/pkg/workflow"
)

func TestNewToken_IsLongUniqueAndStoredAsHash(t *testing.T) {
	first, firstHash := approval.NewToken()
	second, _ := approval.NewToken()

	assert.Len(t, first, 43) // 32 bytes
	assert.NotEqual(t, first, second)
	assert.Equal(t, approval.HashToken(first), firstHash)
	assert.NotContains(t, firstHash, first)
}

func TestOutput(t *testing.T) {
	by := 1
	at := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name         string
		status       approval.Status
		failOnReject bool
		want         workflow.FunctionOutputStatus
	}{
		{"approved", approval.StatusApproved, true, workflow.FunctionSuccess},
		{"rejected fails", approval.StatusRejected, true, workflow.FunctionError},
		{"rejected continues", approval.StatusRejected, false, workflow.FunctionSuccess},
		{"expired fails", approval.StatusExpired, true, workflow.FunctionError},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := &approval.Approval{
				ID: "a-1", Status: tt.status, FailOnReject: tt.failOnReject, Comment: "ok", DecidedAt: &at, DecidedBy: &by,
				Recipients: []approval.Recipient{{Position: 0, Address: "a@x.com"}, {Position: 1, Address: "b@x.com"}},
			}

			out := a.Output()

			assert.Equal(t, tt.want, out.Status)
			assert.Equal(t, tt.status == approval.StatusApproved, out.Data["approved"])
			assert.Equal(t, string(tt.status), out.Data["decision"])
			assert.Equal(t, "b@x.com", out.Data["decidedBy"])
			assert.Equal(t, "2026-12-23T12:00:00Z", out.Data["decidedAt"])
		})
	}
}

func TestDeadline_NeverPromisesMoreTimeThanLeft(t *testing.T) {
	en, _ := approval.TextsFor("en")
	pt, _ := approval.TextsFor("PT-br")

	assert.Equal(t, "Answer within 2 days.", en.Deadline(71*time.Hour))
	assert.Equal(t, "Answer within 1 day.", en.Deadline(24*time.Hour))
	assert.Equal(t, "Responda em até 23 horas.", pt.Deadline(24*time.Hour-time.Second))
	assert.Equal(t, "Responda em até 1 hora.", pt.Deadline(time.Hour))
	assert.Equal(t, "Responda em até 59 minutos.", pt.Deadline(time.Hour-time.Second))
}

func TestClean_KeepsTextAndLineBreaks(t *testing.T) {
	assert.Equal(t, "olá\n\tfim", approval.Clean("o\x00lá\r\n\tfim\xff"))
}
