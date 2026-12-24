package agents

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestLive_ShowsDraftsToTheWatchersOfAConversation(t *testing.T) {
	live := &Live{}
	key, other := ConversationKey("e", "s", "1"), ConversationKey("e", "s", "2")
	watch, elsewhere := live.Watch(key), live.Watch(other)

	live.Publish(key, Draft{Run: RunKey{WorkflowID: "wf"}, Text: "a"})
	live.Publish(key, Draft{Run: RunKey{WorkflowID: "wf"}, Text: "ab"}) // nobody read the first one

	assert.Len(t, watch.Changed, 1)
	assert.Empty(t, elsewhere.Changed)
	draft, ok := watch.Draft("wf")
	assert.True(t, ok)
	assert.Equal(t, "ab", draft.Text)
	_, ok = elsewhere.Draft("wf")
	assert.False(t, ok)

	assert.True(t, live.Watched(key))
	watch.Close()
	assert.False(t, live.Watched(key))
}

func TestLive_NilIsOff(t *testing.T) {
	var live *Live
	watch := live.Watch(SessionKey{})
	defer watch.Close()
	live.Publish(SessionKey{}, Draft{})
	live.Wake(SessionKey{})
	_, ok := watch.Draft("")

	assert.False(t, ok)
	assert.False(t, live.Watched(SessionKey{}))
}
