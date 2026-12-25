package actors

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"ergo.services/ergo/act"
	"ergo.services/ergo/gen"
	"github.com/open-source-cloud/fuse/internal/activity"
	"github.com/open-source-cloud/fuse/internal/actors/actornames"
	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/cluster"
	"github.com/open-source-cloud/fuse/internal/repositories"
	"github.com/open-source-cloud/fuse/internal/runwait"
	"github.com/open-source-cloud/fuse/internal/services"
)

const (
	peerRefreshInterval = 10 * time.Second
	// noticeDelay gathers the notices of a burst into one.
	noticeDelay = 10 * time.Millisecond
)

// PeerNoticesFactory is the factory for the PeerNotices actor.
type PeerNoticesFactory ActorFactory[*PeerNotices]

// NewPeerNoticesFactory creates the factory.
func NewPeerNoticesFactory(cfg *config.Config, claims repositories.ClaimRepository, tracker *activity.Tracker, waiting *runwait.Hub) *PeerNoticesFactory {
	return &PeerNoticesFactory{
		Factory: func() gen.ProcessBehavior {
			return &PeerNotices{config: cfg, claims: claims, tracker: tracker, waiting: waiting}
		},
	}
}

type sendNoticesMsg struct{}

// tellPeers asks for a notice to the other nodes. Without a cluster there is no actor to take it.
func tellPeers(sender interface{ Send(to, message any) error }, kind string) {
	_ = sender.Send(gen.Atom(actornames.PeerNoticesName), cluster.Publish{Kind: kind})
}

// heartbeatAddress is what this node writes in its heartbeat. The port is 0 unless other nodes
// can find it there.
func heartbeatAddress(cfg *config.Config) (string, int) {
	if cfg.Cluster.FindsNodesByAddress() {
		if host, err := cluster.AdvertiseHost(&cfg.Cluster); err == nil {
			return host, int(cfg.Cluster.AcceptorPort)
		}
	}
	host, _ := os.Hostname()
	return host, 0
}

// PeerNotices tells the other nodes when there is something new for them in the database, and
// passes on what they tell this one (ADR-0065). Each node still polls, so a lost notice only
// costs time.
type PeerNotices struct {
	act.Actor

	config  *config.Config
	claims  repositories.ClaimRepository
	tracker *activity.Tracker
	waiting *runwait.Hub // the workers that wait for a step on this node

	pending map[string]struct{}
	redis   *cluster.RedisBus
	stop    context.CancelFunc
}

// Init starts looking for the other nodes, or listening on Redis.
func (a *PeerNotices) Init(_ ...any) error {
	a.pending = make(map[string]struct{})
	ctx, cancel := context.WithCancel(context.Background())
	a.stop = cancel

	if a.config.Cluster.DiscoveryModeNormalized() == config.ClusterDiscoveryModeRedis {
		bus, err := cluster.NewRedisBus(a.config.Cluster.RedisURL, a.config.Cluster.RedisChannel)
		if err != nil {
			cancel()
			return fmt.Errorf("peer notices: %w", err)
		}
		a.redis = bus
		node, self := a.Node(), a.PID()
		go bus.Subscribe(ctx, func(notice cluster.Notice) { _ = node.Send(self, notice) })
		return nil
	}

	links := &peerLinks{node: a.Node(), discovery: a.discovery(), tracker: a.tracker, failing: make(map[string]bool)}
	go links.run(ctx)
	return nil
}

func (a *PeerNotices) discovery() cluster.Discovery {
	c := &a.config.Cluster
	switch c.DiscoveryModeNormalized() {
	case config.ClusterDiscoveryModeDatabase:
		return cluster.NewDatabaseDiscovery(a.claims, a.config.HA.LeaseTimeout)
	case config.ClusterDiscoveryModeDNS:
		return cluster.NewDNSDiscovery(c.DNSName, c.AcceptorPort)
	case config.ClusterDiscoveryModeEtcd:
		return registrarDiscovery{network: a.Node().Network()}
	default:
		return cluster.StaticDiscovery(c.PeerNodeNames())
	}
}

// HandleMessage sends the notices of this node and handles the ones that arrive.
func (a *PeerNotices) HandleMessage(_ gen.PID, message any) error {
	switch msg := message.(type) {
	case cluster.Publish:
		if len(a.pending) == 0 {
			if _, err := a.SendAfter(a.PID(), sendNoticesMsg{}, noticeDelay); err != nil {
				a.Log().Error("failed to schedule a notice: %s", err)
				return nil
			}
		}
		a.pending[msg.Kind] = struct{}{}
	case sendNoticesMsg:
		for kind := range a.pending {
			a.publish(kind)
		}
		clear(a.pending)
	case cluster.Notice:
		a.receive(msg)
	default:
		a.Log().Warning("unknown message type: %T", message)
	}
	return nil
}

func (a *PeerNotices) publish(kind string) {
	notice := cluster.Notice{Kind: kind, From: resolveNodeID(a.config)}
	if a.redis != nil {
		if err := a.redis.Publish(notice); err != nil {
			a.Log().Warning("failed to publish a notice to redis: %s", err)
		}
		return
	}
	for _, peer := range a.Node().Network().Nodes() {
		if err := a.Send(gen.ProcessID{Name: actornames.PeerNoticesName, Node: peer}, notice); err != nil {
			a.Log().Warning("failed to send a notice to %s: %s", peer, err)
		}
	}
}

func (a *PeerNotices) receive(notice cluster.Notice) {
	if notice.From == resolveNodeID(a.config) {
		return
	}
	if packageID, ok := strings.CutPrefix(notice.Kind, cluster.NoticeWorkerTask); ok {
		a.waiting.Changed(services.WorkerTaskKey(packageID))
		return
	}
	var err error
	switch notice.Kind {
	case cluster.NoticeSignalStored:
		err = a.Send(gen.Atom(actornames.SignalDispatcherActorName), signalPollNowMsg{})
	case cluster.NoticePackageSaved:
		err = a.Send(gen.Atom(actornames.PackageSyncName), packageSyncNowMsg{})
	default:
		// A newer version can send kinds this one does not know.
		a.Log().Debug("unknown notice %q from %s", notice.Kind, notice.From)
	}
	if err != nil {
		a.Log().Debug("notice %s from %s not used: %s", notice.Kind, notice.From, err)
	}
}

// Terminate closes the connection to Redis and stops looking for nodes.
func (a *PeerNotices) Terminate(_ error) {
	if a.stop != nil {
		a.stop()
	}
	if a.redis != nil {
		_ = a.redis.Close()
	}
}

// registrarDiscovery lists the nodes registered in etcd.
type registrarDiscovery struct {
	network gen.Network
}

func (d registrarDiscovery) Peers(context.Context) ([]cluster.Peer, error) {
	registrar, err := d.network.Registrar()
	if err != nil {
		return nil, err
	}
	names, err := registrar.Nodes()
	if err != nil {
		return nil, err
	}
	peers := make([]cluster.Peer, 0, len(names))
	for _, name := range names {
		peers = append(peers, cluster.Peer{Name: string(name)})
	}
	return peers, nil
}

// peerLinks keeps a connection to each node that discovery finds. It runs outside the actor,
// because connecting to a node that died waits for a timeout.
type peerLinks struct {
	node      gen.Node
	discovery cluster.Discovery
	tracker   *activity.Tracker
	failing   map[string]bool // what the last attempt said, to log each change once
}

func (l *peerLinks) run(ctx context.Context) {
	ticker := time.NewTicker(peerRefreshInterval)
	defer ticker.Stop()
	var last time.Time
	for {
		if !l.tracker.Skip(last) {
			last = time.Now()
			l.refresh(ctx)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (l *peerLinks) refresh(ctx context.Context) {
	peers, err := l.discovery.Peers(ctx)
	if ctx.Err() != nil {
		return
	}
	l.report("the list of nodes", err)
	found := map[string]bool{"the list of nodes": true}
	for _, peer := range peers {
		if gen.Atom(peer.Name) == l.node.Name() {
			continue
		}
		found[peer.Name] = true
		l.report(peer.Name, l.connect(peer))
	}
	for name := range l.failing {
		if !found[name] {
			delete(l.failing, name)
		}
	}
}

func (l *peerLinks) connect(peer cluster.Peer) error {
	network, name := l.node.Network(), gen.Atom(peer.Name)
	if _, err := network.Node(name); err == nil {
		return nil
	}
	var err error
	if peer.Host == "" {
		_, err = network.GetNode(name)
	} else {
		_, err = network.GetNodeWithRoute(name, gen.NetworkRoute{
			Route: gen.Route{Host: peer.Host, Port: peer.Port}, Cookie: network.Cookie(),
		})
	}
	if err == nil {
		l.node.Log().Info("connected to %s", name)
	}
	// Both nodes may connect at the same moment, and then one attempt fails.
	if _, connected := network.Node(name); connected == nil {
		return nil
	}
	return err
}

func (l *peerLinks) report(what string, err error) {
	if err != nil && !l.failing[what] {
		l.node.Log().Warning("cannot reach %s, work still arrives through the database: %s", what, err)
	}
	l.failing[what] = err != nil
}
