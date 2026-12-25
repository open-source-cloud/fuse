package actors

import (
	"errors"
	"testing"
	"time"

	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/actors/actornames"
	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/cluster"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// noticesProcess is a node connected to two others.
type noticesProcess struct {
	subwfProcess
	scheduled int
}

func (p *noticesProcess) PID() gen.PID   { return gen.PID{} }
func (p *noticesProcess) Node() gen.Node { return noticesNode{} }
func (p *noticesProcess) SendAfter(any, any, time.Duration) (gen.CancelFunc, error) {
	p.scheduled++
	return nil, nil
}

type noticesNode struct{ gen.Node }

func (noticesNode) Network() gen.Network { return noticesNetwork{} }

type noticesNetwork struct{ gen.Network }

func (noticesNetwork) Nodes() []gen.Atom { return []gen.Atom{"fuse@10.0.0.7", "fuse@10.0.0.8"} }

func newPeerNotices() (*PeerNotices, *noticesProcess) {
	process := &noticesProcess{subwfProcess: subwfProcess{log: &subwfLog{}}}
	a := &PeerNotices{config: &config.Config{HA: config.HAConfig{NodeID: "me"}}, pending: map[string]struct{}{}}
	a.Process = process
	return a, process
}

func TestPeerNotices_ABurstBecomesOneNoticePerNode(t *testing.T) {
	a, process := newPeerNotices()

	for range 5 {
		require.NoError(t, a.HandleMessage(gen.PID{}, cluster.Publish{Kind: cluster.NoticeSignalStored}))
	}
	require.NoError(t, a.HandleMessage(gen.PID{}, sendNoticesMsg{}))
	require.NoError(t, a.HandleMessage(gen.PID{}, sendNoticesMsg{}))

	assert.Equal(t, 1, process.scheduled)
	notice := cluster.Notice{Kind: cluster.NoticeSignalStored, From: "me"}
	assert.Equal(t, []subwfSent{
		{to: gen.ProcessID{Name: actornames.PeerNoticesName, Node: "fuse@10.0.0.7"}, message: notice},
		{to: gen.ProcessID{Name: actornames.PeerNoticesName, Node: "fuse@10.0.0.8"}, message: notice},
	}, process.sent)
}

func TestPeerNotices_AnArrivingNoticeMakesTheReaderLookNow(t *testing.T) {
	tests := []struct {
		name   string
		notice cluster.Notice
		want   []subwfSent
	}{
		{
			name:   "signal",
			notice: cluster.Notice{Kind: cluster.NoticeSignalStored, From: "other"},
			want:   []subwfSent{{to: gen.Atom(actornames.SignalDispatcherActorName), message: signalPollNowMsg{}}},
		},
		{
			name:   "package",
			notice: cluster.Notice{Kind: cluster.NoticePackageSaved, From: "other"},
			want:   []subwfSent{{to: gen.Atom(actornames.PackageSyncName), message: packageSyncNowMsg{}}},
		},
		{name: "its own, back from redis", notice: cluster.Notice{Kind: cluster.NoticeSignalStored, From: "me"}},
		{name: "a kind from a newer version", notice: cluster.Notice{Kind: "later", From: "other"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a, process := newPeerNotices()

			require.NoError(t, a.HandleMessage(gen.PID{}, tt.notice))

			assert.Equal(t, tt.want, process.sent)
		})
	}
}

type countingLog struct {
	subwfLog
	warnings int
}

func (l *countingLog) Warning(string, ...any) { l.warnings++ }

type loggingNode struct {
	gen.Node
	log *countingLog
}

func (n loggingNode) Log() gen.Log { return n.log }

func TestPeerLinks_WarnsOnceUntilTheNodeIsBack(t *testing.T) {
	log := &countingLog{}
	links := &peerLinks{node: loggingNode{log: log}, failing: map[string]bool{}}
	down := errors.New("connection refused")

	for _, err := range []error{down, down, nil, down} {
		links.report("fuse@10.0.0.7", err)
	}

	assert.Equal(t, 2, log.warnings)
}
