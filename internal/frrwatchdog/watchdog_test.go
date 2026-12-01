// SPDX-License-Identifier:Apache-2.0

package frrwatchdog

import (
	"fmt"
	"testing"
	"time"

	"github.com/openperouter/openperouter/internal/frr"
	"github.com/openperouter/openperouter/internal/frr/vtysh"
)

const wedgedSummary = `{
  "red": {
    "ipv4Unicast": {
      "vrfName": "red",
      "ribCount": 4,
      "peers": {
        "192.169.10.3": {
          "state": "Established",
          "pfxSnt": 0,
          "peerUptimeMsec": 420000
        }
      }
    }
  }
}`

const tableWithLocalRoutes = `{
  "vrfName": "red",
  "routes": {
    "192.169.10.3/32": [
      {"valid": true, "peerId": "(unspec)"}
    ],
    "192.168.20.0/24": [
      {"valid": true, "peerId": "192.168.11.2"}
    ]
  }
}`

func redSummary(afi string, ribCount int, peers map[string]frr.BGPSummaryPeer) map[string]map[string]frr.BGPSummaryAF {
	return map[string]map[string]frr.BGPSummaryAF{
		"red": {afi: {VRFName: "red", RibCount: ribCount, Peers: peers}},
	}
}

func TestZombieCandidates(t *testing.T) {
	grace := 2 * time.Minute
	tests := []struct {
		name      string
		summaries map[string]map[string]frr.BGPSummaryAF
		want      []candidate
	}{
		{
			name: "established session with routes but no advertisement",
			summaries: redSummary("ipv4Unicast", 4, map[string]frr.BGPSummaryPeer{
				"192.169.10.3": {State: "Established", PfxSnt: 0, PeerUptimeMsec: 420000},
			}),
			want: []candidate{{
				peerKey:  peerKey{VRF: "red", Peer: "192.169.10.3"},
				AFI:      "ipv4Unicast",
				Uptime:   420000 * time.Millisecond,
				RibCount: 4,
			}},
		},
		{
			name: "session already advertising",
			summaries: redSummary("ipv4Unicast", 4, map[string]frr.BGPSummaryPeer{
				"192.169.10.3": {State: "Established", PfxSnt: 5, PeerUptimeMsec: 420000},
			}),
		},
		{
			name: "session not established",
			summaries: redSummary("ipv4Unicast", 4, map[string]frr.BGPSummaryPeer{
				"192.169.10.3": {State: "Idle", PfxSnt: 0, PeerUptimeMsec: 420000},
			}),
		},
		{
			name: "empty table",
			summaries: redSummary("ipv4Unicast", 0, map[string]frr.BGPSummaryPeer{
				"192.169.10.3": {State: "Established", PfxSnt: 0, PeerUptimeMsec: 420000},
			}),
		},
		{
			name: "session younger than the grace period",
			summaries: redSummary("ipv4Unicast", 4, map[string]frr.BGPSummaryPeer{
				"192.169.10.3": {State: "Established", PfxSnt: 0, PeerUptimeMsec: 60000},
			}),
		},
		{
			name: "address family not watched",
			summaries: redSummary("l2vpnEvpn", 4, map[string]frr.BGPSummaryPeer{
				"192.169.10.3": {State: "Established", PfxSnt: 0, PeerUptimeMsec: 420000},
			}),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := zombieCandidates(tt.summaries, grace)
			if len(got) != len(tt.want) {
				t.Fatalf("zombieCandidates() = %+v, want %+v", got, tt.want)
			}
			for i := range got {
				if got[i] != tt.want[i] {
					t.Errorf("zombieCandidates()[%d] = %+v, want %+v", i, got[i], tt.want[i])
				}
			}
		})
	}
}

func TestPollResetsWedgedSession(t *testing.T) {
	var commands []string
	cli := fakeCli(map[string]string{
		summaryCommand:                       wedgedSummary,
		"show bgp vrf red ipv4 unicast json": tableWithLocalRoutes,
		"clear bgp vrf red 192.169.10.3":     "",
	}, &commands)

	watchdog := New(cli, time.Second, 2*time.Minute, 10*time.Minute)
	now := time.Now()
	watchdog.poll(now)

	wantReset := "clear bgp vrf red 192.169.10.3"
	assertCalled(t, commands, wantReset)

	// A second poll within the cooldown period must not reset again.
	commands = nil
	watchdog.poll(now.Add(time.Minute))
	assertNotCalled(t, commands, wantReset)

	// After the cooldown the session can be reset again if still wedged.
	commands = nil
	watchdog.poll(now.Add(11 * time.Minute))
	assertCalled(t, commands, wantReset)
}

func TestPollSkipsSessionThatOnlyReceivedItsOwnRoutes(t *testing.T) {
	onlyPeerRoutes := `{
	  "vrfName": "red",
	  "routes": {
	    "10.0.0.0/24": [
	      {"valid": true, "peerId": "192.169.10.3"}
	    ]
	  }
	}`

	var commands []string
	cli := fakeCli(map[string]string{
		summaryCommand:                       wedgedSummary,
		"show bgp vrf red ipv4 unicast json": onlyPeerRoutes,
	}, &commands)

	watchdog := New(cli, time.Second, 2*time.Minute, 10*time.Minute)
	watchdog.poll(time.Now())

	assertNotCalled(t, commands, "clear bgp")
}

func TestPollHandlesDefaultVRF(t *testing.T) {
	defaultVRFSummary := `{
	  "default": {
	    "ipv4Unicast": {
	      "vrfName": "default",
	      "ribCount": 3,
	      "peers": {
	        "192.168.1.2": {
	          "state": "Established",
	          "pfxSnt": 0,
	          "peerUptimeMsec": 600000
	        }
	      }
	    }
	  }
	}`

	var commands []string
	cli := fakeCli(map[string]string{
		summaryCommand:               defaultVRFSummary,
		"show bgp ipv4 unicast json": tableWithLocalRoutes,
		"clear bgp 192.168.1.2":      "",
	}, &commands)

	watchdog := New(cli, time.Second, 2*time.Minute, 10*time.Minute)
	watchdog.poll(time.Now())

	assertCalled(t, commands, "clear bgp 192.168.1.2")
	assertCalled(t, commands, "show bgp ipv4 unicast json")
}

func fakeCli(responses map[string]string, commands *[]string) vtysh.Cli {
	return func(command string) (string, error) {
		*commands = append(*commands, command)
		response, ok := responses[command]
		if !ok {
			return "", fmt.Errorf("unexpected command %q", command)
		}
		return response, nil
	}
}

func assertCalled(t *testing.T, commands []string, want string) {
	t.Helper()
	for _, command := range commands {
		if command == want {
			return
		}
	}
	t.Errorf("command %q was not called, commands: %v", want, commands)
}

func assertNotCalled(t *testing.T, commands []string, unwanted string) {
	t.Helper()
	for _, command := range commands {
		if command == unwanted {
			t.Errorf("command %q was called, commands: %v", unwanted, commands)
		}
	}
}
