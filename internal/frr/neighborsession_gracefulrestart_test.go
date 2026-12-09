// SPDX-License-Identifier:Apache-2.0

package frr

import (
	"strings"
	"testing"

	"github.com/openperouter/openperouter/internal/networklayerprotocol"
)

func TestNeighborSessionGracefulRestartDisableRendering(t *testing.T) {
	tests := []struct {
		name                   string
		disableGracefulRestart bool
		want                   string
	}{
		{
			name:                   "GR disabled per neighbor",
			disableGracefulRestart: true,
			want:                   "neighbor 192.168.1.2 graceful-restart-disable",
		},
		{
			name:                   "GR not disabled per neighbor",
			disableGracefulRestart: false,
			want:                   "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			config := Config{
				Underlay: UnderlayConfig{
					MyASN:    64512,
					RouterID: "10.0.0.1",
					Neighbors: []NeighborConfig{
						{
							ASN:                    mustNewPeerASNFromNumber(64513),
							Addr:                   "192.168.1.2",
							ID:                     "192.168.1.2",
							NetworkLayerProtocols:  []networklayerprotocol.NLP{{AFI: networklayerprotocol.IPv4, SAFI: networklayerprotocol.Unicast}},
							DisableGracefulRestart: tt.disableGracefulRestart,
						},
					},
				},
			}

			rendered, err := templateConfig(config)
			if err != nil {
				t.Fatalf("templateConfig() unexpected error: %v", err)
			}

			occurrences := strings.Count(rendered, "graceful-restart-disable")
			if tt.want == "" && occurrences != 0 {
				t.Fatalf("rendered config unexpectedly contains graceful-restart-disable:\n%s", rendered)
			}
			if tt.want != "" && occurrences != 1 {
				t.Fatalf("rendered config:\n%s\nwant exactly one %q line, got %d", rendered, tt.want, occurrences)
			}
		})
	}
}
