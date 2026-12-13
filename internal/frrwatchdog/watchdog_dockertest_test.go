// SPDX-License-Identifier:Apache-2.0

package frrwatchdog

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/openperouter/openperouter/internal/dockertest"
	"github.com/openperouter/openperouter/internal/frr"
	"github.com/openperouter/openperouter/internal/networklayerprotocol"
)

// TestCommandsAgainstFRR applies a configuration with a VRF and a local
// neighbor, then verifies the vtysh commands the watchdog issues are accepted
// by FRR and their output parses.
func TestCommandsAgainstFRR(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping FRR container integration test")
	}

	config := frr.Config{
		Underlay: frr.UnderlayConfig{
			MyASN:    64512,
			RouterID: "10.0.0.1",
			Neighbors: []frr.NeighborConfig{
				{
					ASN:                   mustNewPeerASNFromNumber(64513),
					Addr:                  "192.168.1.2",
					ID:                    "192.168.1.2",
					NetworkLayerProtocols: []networklayerprotocol.NLP{{AFI: networklayerprotocol.IPv4, SAFI: networklayerprotocol.Unicast}},
				},
			},
		},
		L3VNIs: []frr.L3VNIConfig{
			{
				VRF:                "red",
				ASN:                64512,
				VNI:                100,
				RouterID:           "10.0.0.1",
				RouteDistinguisher: "10.0.0.1:100",
				LocalNeighbor: &frr.NeighborConfig{
					ASN:  mustNewPeerASNFromNumber(64515),
					Addr: "192.169.10.2",
					ID:   "192.169.10.2",
				},
				ToAdvertiseIPv4: []string{"192.169.10.2/32"},
			},
		},
	}

	dockertest.TestWithDockerT(t, func(t *testing.T) {
		dir := t.TempDir()
		configFile := filepath.Join(dir, "frr.conf")

		updaterFn := func(_ context.Context, config string) error {
			if err := os.WriteFile(configFile, []byte(config), 0600); err != nil {
				return fmt.Errorf("failed to write the config to %s", configFile)
			}
			return nil
		}
		if err := frr.ApplyConfig(context.TODO(), config, updaterFn); err != nil {
			t.Fatalf("Failed to apply config: %s", err)
		}
		if err := dockertest.FRRReload(configFile, "reload"); err != nil {
			t.Fatalf("Failed to reload FRR with the config: %s", err)
		}

		cli := func(command string) (string, error) {
			return dockertest.RunVtysh(command)
		}
		watchdog := New(cli, 0, 0, 0)

		out, err := watchdog.cli(summaryCommand)
		if err != nil {
			t.Fatalf("summary command failed: %s", err)
		}
		summaries, err := frr.ParseBGPSummaries(out)
		if err != nil {
			t.Fatalf("failed to parse summary output: %s", err)
		}
		red, ok := summaries["red"]["ipv4Unicast"]
		if !ok {
			t.Fatalf("red ipv4Unicast summary missing: %v", summaries)
		}
		if _, ok := red.Peers["192.169.10.2"]; !ok {
			t.Fatalf("local neighbor missing from summary: %+v", red.Peers)
		}

		out, err = watchdog.cli(tableCommand("red", "ipv4 unicast"))
		if err != nil {
			t.Fatalf("table command failed: %s", err)
		}
		peerIDs, err := frr.ParsePathPeerIDs(out)
		if err != nil {
			t.Fatalf("failed to parse table output: %s", err)
		}
		if len(peerIDs) == 0 {
			t.Fatalf("no paths found in the red table: %s", out)
		}

		if _, err := watchdog.cli(clearCommand("red", "192.169.10.2")); err != nil {
			t.Fatalf("clear command failed: %s", err)
		}
	})
}

func mustNewPeerASNFromNumber(number int64) frr.PeerASN {
	asn, err := frr.NewPeerASN(&number, nil)
	if err != nil {
		panic(err)
	}
	return asn
}
