package services_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/services"
	"github.com/open-source-cloud/fuse/internal/workflow"
	pkgworkflow "github.com/open-source-cloud/fuse/pkg/workflow"
)

type countingSender struct{ sent int }

func (s *countingSender) Send(any, any) error { s.sent++; return nil }

func TestAwakeableResolver_Answer(t *testing.T) {
	began := time.Now().Add(-time.Hour)
	// Three workflows wait for order:1, and the last one only for an answer that says paid.
	setup := func(t *testing.T) (*services.AwakeableResolver, *countingSender) {
		t.Helper()
		repo := repositories.NewMemoryAwakeableRepository()
		for i, filter := range []string{"", "", "data.paid == true"} {
			require.NoError(t, repo.Save(&workflow.Awakeable{
				ID: fmt.Sprintf("wait-%d", i+1), WorkflowID: pkgworkflow.NewID(), ExecID: pkgworkflow.NewExecID(1), Status: workflow.AwakeablePending,
				CreatedAt: began.Add(time.Duration(i) * time.Minute), Key: "order:1", Environment: "default", Filter: filter,
			}))
		}
		return services.NewAwakeableResolver(repo, nil), &countingSender{}
	}
	answer := func(paid, all bool, from string) services.Answer {
		return services.Answer{Environment: "default", Key: "order:1", Data: map[string]any{"paid": paid}, All: all, From: from}
	}
	tests := []struct {
		name    string
		answers []services.Answer
		want    [][]string // the waits that each answer ended
	}{
		{"the last one that accepts it", []services.Answer{answer(false, false, ""), answer(true, false, "")}, [][]string{{"wait-2"}, {"wait-3"}}},
		{"everyone", []services.Answer{answer(true, true, "")}, [][]string{{"wait-3", "wait-2", "wait-1"}}},
		{"until nobody waits", []services.Answer{answer(true, true, ""), answer(true, false, "")}, [][]string{{"wait-3", "wait-2", "wait-1"}, {}}},
		{"the same caller again", []services.Answer{answer(true, false, "a"), answer(true, false, "a"), answer(true, false, "b")},
			[][]string{{"wait-3"}, {"wait-3"}, {"wait-2"}}},
		{"another environment", []services.Answer{{Environment: "staging", Key: "order:1"}}, [][]string{{}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resolver, sender := setup(t)
			told := 0
			for i, a := range tt.answers {
				answered, err := resolver.Answer(sender, a)

				require.NoError(t, err)
				got := []string{}
				for _, awakeable := range answered {
					got = append(got, awakeable.ID)
				}
				assert.Equal(t, tt.want[i], got)
				told += len(got)
			}
			assert.Equal(t, told, sender.sent)
		})
	}

	t.Run("a caller cut off goes on with the waits of then", func(t *testing.T) {
		resolver, sender := setup(t)
		_, err := resolver.Answer(sender, answer(true, false, "a")) // it reached one of the three
		require.NoError(t, err)
		again := answer(true, true, "a")
		again.Since = began.Add(30 * time.Second) // wait-2 began after it

		answered, err := resolver.Answer(sender, again)

		require.NoError(t, err)
		require.Len(t, answered, 2)
		assert.Equal(t, "wait-3", answered[0].ID)
		assert.Equal(t, "wait-1", answered[1].ID)
	})
}
