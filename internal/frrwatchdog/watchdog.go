// SPDX-License-Identifier:Apache-2.0

// Package frrwatchdog detects and heals BGP sessions wedged by an FRR 10.7.1
// bug where a peer deletion racing the session establishment orphans the
// peer's update subgroup: the session stays Established, keepalives keep
// flowing and the RIB holds routes, but no advertisement is ever queued for
// the peer (visible as PfxSnt stuck at 0 with a non-empty table). Only
// dropping the session rebuilds a working subgroup, so the watchdog resets
// it.
package frrwatchdog

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"time"

	"github.com/openperouter/openperouter/internal/frr"
	"github.com/openperouter/openperouter/internal/frr/vtysh"
)

const (
	// DefaultInterval is how often the watchdog polls the BGP summaries.
	DefaultInterval = 30 * time.Second
	// DefaultGrace is the minimum session age before the watchdog considers
	// resetting it: a healthy session converges in seconds, so anything
	// still silent after this window is wedged.
	DefaultGrace = 2 * time.Minute
	// DefaultCooldown is the minimum time between two resets of the same
	// peer, bounding the churn if a reset does not heal the session.
	DefaultCooldown = 10 * time.Minute
)

const (
	summaryCommand = "show bgp vrf all summary json"
	established    = "Established"
	defaultVRF     = "default"
)

// afCommands maps the summary address family keys to the "<afi> <safi>"
// words of the table command. Address families not listed are not watched.
var afCommands = map[string]string{
	"ipv4Unicast": "ipv4 unicast",
	"ipv6Unicast": "ipv6 unicast",
}

// peerKey identifies a neighbor in a VRF.
type peerKey struct {
	VRF  string
	Peer string
}

// Watchdog periodically resets BGP sessions that never received any
// advertisement despite their table holding routes they did not originate.
type Watchdog struct {
	cli        vtysh.Cli
	interval   time.Duration
	grace      time.Duration
	cooldown   time.Duration
	lastBounce map[peerKey]time.Time
}

func New(cli vtysh.Cli, interval, grace, cooldown time.Duration) *Watchdog {
	return &Watchdog{
		cli:        cli,
		interval:   interval,
		grace:      grace,
		cooldown:   cooldown,
		lastBounce: make(map[peerKey]time.Time),
	}
}

// Run polls until the context is cancelled. Polling failures are logged and
// retried on the next tick.
func (w *Watchdog) Run(ctx context.Context) {
	ticker := time.NewTicker(w.interval)
	defer ticker.Stop()

	slog.Info("bgp session watchdog started",
		"interval", w.interval, "grace", w.grace, "cooldown", w.cooldown)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			w.poll(time.Now())
		}
	}
}

// candidate is an established session that never received any advertisement
// while its table is not empty.
type candidate struct {
	peerKey
	AFI      string
	Uptime   time.Duration
	RibCount int
}

func (w *Watchdog) poll(now time.Time) {
	out, err := w.cli(summaryCommand)
	if err != nil {
		slog.Warn("bgp session watchdog: summary query failed", "error", err)
		return
	}
	summaries, err := frr.ParseBGPSummaries(out)
	if err != nil {
		slog.Warn("bgp session watchdog: summary parse failed", "error", err)
		return
	}

	w.pruneBounces(now)
	for _, c := range zombieCandidates(summaries, w.grace) {
		if now.Sub(w.lastBounce[c.peerKey]) < w.cooldown {
			continue
		}
		// A session that only receives routes from this peer legitimately
		// has nothing to send back; confirm the table holds at least one
		// route the peer did not originate.
		routesNotFromPeer, err := w.tableHoldsRoutesNotFrom(c)
		if err != nil {
			slog.Warn("bgp session watchdog: table query failed", "error", err)
			continue
		}
		if !routesNotFromPeer {
			continue
		}
		w.bounce(c, now)
	}
}

func (w *Watchdog) bounce(c candidate, now time.Time) {
	command := clearCommand(c.VRF, c.Peer)
	if _, err := w.cli(command); err != nil {
		slog.Warn("bgp session watchdog: session reset failed",
			"vrf", c.VRF, "peer", c.Peer, "error", err)
		return
	}
	w.lastBounce[c.peerKey] = now
	slog.Info("bgp session watchdog: reset wedged session",
		"vrf", c.VRF, "peer", c.Peer, "afi", c.AFI,
		"uptime", c.Uptime, "ribCount", c.RibCount)
}

func (w *Watchdog) tableHoldsRoutesNotFrom(c candidate) (bool, error) {
	command := tableCommand(c.VRF, afCommands[c.AFI])
	out, err := w.cli(command)
	if err != nil {
		return false, fmt.Errorf("running %q: %w", command, err)
	}
	peerIDs, err := frr.ParsePathPeerIDs(out)
	if err != nil {
		return false, fmt.Errorf("parsing %q output: %w", command, err)
	}
	for _, id := range peerIDs {
		if id != c.Peer {
			return true, nil
		}
	}
	return false, nil
}

func (w *Watchdog) pruneBounces(now time.Time) {
	for key, at := range w.lastBounce {
		if now.Sub(at) >= w.cooldown {
			delete(w.lastBounce, key)
		}
	}
}

// zombieCandidates returns the established sessions older than the grace
// period that never had a single prefix advertised while their table is not
// empty, sorted by VRF, address family and peer for deterministic ordering.
func zombieCandidates(summaries map[string]map[string]frr.BGPSummaryAF, grace time.Duration) []candidate {
	res := make([]candidate, 0)
	for vrf, afs := range summaries {
		for afi, summary := range afs {
			if _, ok := afCommands[afi]; !ok {
				continue
			}
			if summary.RibCount == 0 {
				continue
			}
			for peer, state := range summary.Peers {
				if state.State != established || state.PfxSnt > 0 {
					continue
				}
				uptime := time.Duration(state.PeerUptimeMsec) * time.Millisecond
				if uptime < grace {
					continue
				}
				res = append(res, candidate{
					peerKey:  peerKey{VRF: vrf, Peer: peer},
					AFI:      afi,
					Uptime:   uptime,
					RibCount: summary.RibCount,
				})
			}
		}
	}
	sort.Slice(res, func(i, j int) bool {
		if res[i].VRF != res[j].VRF {
			return res[i].VRF < res[j].VRF
		}
		if res[i].AFI != res[j].AFI {
			return res[i].AFI < res[j].AFI
		}
		return res[i].Peer < res[j].Peer
	})
	return res
}

func clearCommand(vrf, peer string) string {
	if vrf == defaultVRF {
		return fmt.Sprintf("clear bgp %s", peer)
	}
	return fmt.Sprintf("clear bgp vrf %s %s", vrf, peer)
}

func tableCommand(vrf, af string) string {
	if vrf == defaultVRF {
		return fmt.Sprintf("show bgp %s json", af)
	}
	return fmt.Sprintf("show bgp vrf %s %s json", vrf, af)
}
