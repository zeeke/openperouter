// SPDX-License-Identifier: Apache-2.0

package frr

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
)

func TestNeighborConfigPasswordRedactedInLogs(t *testing.T) {
	nc := NeighborConfig{
		ASN:      mustNewPeerASNFromNumber(64513),
		Addr:     "192.168.1.2",
		ID:       "192.168.1.2",
		Password: "SuperSecretBGPPassword123",
	}

	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	logger.Info("test neighbor config", "neighbor", nc)

	want := `neighbor="{Name: ASN:64513 Addr:192.168.1.2 Interface: ID:192.168.1.2 Port:<nil> HoldTime:<nil> KeepaliveTime:<nil> ConnectTime:<nil> Password:<REDACTED> BFDEnabled:false BFDProfile: EBGPMultiHop:false EBGPMultiHopTTL:<nil> NetworkLayerProtocols:[] ListenRange: ExtendedNexthop:false UpdateSource:}"`
	if !strings.Contains(buf.String(), want) {
		t.Fatalf("log output does not contain expected redacted neighbor:\nwant substring: %s\ngot: %s", want, buf.String())
	}
}

func TestRenderedConfigPasswordRedacted(t *testing.T) {
	config := Config{
		Loglevel: "informational",
		Hostname: "testhost",
		Underlay: UnderlayConfig{
			MyASN:    64512,
			RouterID: "10.0.0.1",
			Neighbors: []NeighborConfig{
				{
					ASN:      mustNewPeerASNFromNumber(64513),
					Addr:     "192.168.1.2",
					ID:       "192.168.1.2",
					Password: "MyBGPSecret456",
				},
			},
		},
	}

	configString, err := templateConfig(&config)
	if err != nil {
		t.Fatalf("failed to render config: %v", err)
	}

	want := `log stdout informational
log timestamp precision 3
hostname testhost
ip nht resolve-via-default
ipv6 nht resolve-via-default

route-map allowall permit 1
router bgp 64512
  no bgp ebgp-requires-policy
  no bgp network import-check
  no bgp default ipv4-unicast
  bgp bestpath as-path multipath-relax
  bgp router-id 10.0.0.1
  neighbor 192.168.1.2 remote-as 64513
  
  
  neighbor 192.168.1.2 password <REDACTED>

exit
!
`

	got := RedactPasswords(configString)
	if got != want {
		t.Fatalf("redacted config mismatch:\nwant:\n%s\ngot:\n%s", want, got)
	}
}

func TestFRRReloadOutputPasswordRedacted(t *testing.T) {
	output := "Reloading frr.conf\n" +
		"+neighbor 192.168.1.2 password MyBGPSecret789\n" +
		"-neighbor 192.168.1.2 password OldPassword123\n" +
		" neighbor 192.168.1.2 remote-as 64513"

	want := "Reloading frr.conf\n" +
		"+neighbor 192.168.1.2 password <REDACTED>\n" +
		"-neighbor 192.168.1.2 password <REDACTED>\n" +
		" neighbor 192.168.1.2 remote-as 64513"

	got := RedactPasswords(output)
	if got != want {
		t.Fatalf("redacted reload output mismatch:\nwant:\n%s\ngot:\n%s", want, got)
	}
}

func TestRedactPasswordsHandlesRawFRRPasswordFormatting(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "password value containing the keyword is fully redacted",
			in:   `neighbor 192.168.1.2 password "a password with spaces"`,
			want: "neighbor 192.168.1.2 password <REDACTED>",
		},
		{
			name: "tab separated raw config is redacted",
			in:   "neighbor\t192.168.1.2\tpassword\tsecret",
			want: "neighbor\t192.168.1.2\tpassword\t<REDACTED>",
		},
		{
			name: "password deletion command",
			in:   `no neighbor 192.0.2.1 password old-secret`,
			want: "no neighbor 192.0.2.1 password <REDACTED>",
		},
		{
			name: "multiple password lines are redacted independently",
			in:   "neighbor 192.168.1.1 password first\nneighbor 192.168.1.2 password second",
			want: "neighbor 192.168.1.1 password <REDACTED>\n" +
				"neighbor 192.168.1.2 password <REDACTED>",
		},
		{
			name: "peer group password is redacted",
			in:   `neighbor MYGROUP password secret`,
			want: `neighbor MYGROUP password <REDACTED>`,
		},
		{
			name: "neighbor description is preserved",
			in:   `neighbor 192.168.1.2 description "uses password foobar"`,
			want: `neighbor 192.168.1.2 description "uses password foobar"`,
		},
		{
			name: "empty password value is redacted",
			in:   `neighbor 192.168.1.2 password `,
			want: `neighbor 192.168.1.2 password <REDACTED>`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := RedactPasswords(tt.in); got != tt.want {
				t.Errorf("RedactPasswords() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestRenderedConfigTracesHostSessionsAtDebugLevel(t *testing.T) {
	neighbor := func(id string) *NeighborConfig {
		return &NeighborConfig{
			ASN:  mustNewPeerASNFromNumber(64515),
			Addr: id,
			ID:   id,
		}
	}
	configWithHostSessions := func() Config {
		return Config{
			L3VNIs: []L3VNIConfig{
				{VRF: "red", VNI: 100, LocalNeighbor: neighbor("192.169.10.2")},
			},
			VPNs: []L3VPNConfig{
				{VRF: "blue", LocalNeighbor: neighbor("192.170.10.2")},
			},
			Passthrough: &PassthroughConfig{
				LocalNeighborV4: neighbor("192.171.10.2"),
				LocalNeighborV6: neighbor("2001:db8:1::2"),
			},
		}
	}

	tests := []struct {
		name        string
		loglevel    string
		wantLines   []string
		notWantLine string
	}{
		{
			name:     "debug level traces every host session peer",
			loglevel: "debug",
			wantLines: []string{
				"debug bgp update-groups\n",
				"debug bgp updates out 192.169.10.2\n",
				"debug bgp updates out 192.170.10.2\n",
				"debug bgp updates out 192.171.10.2\n",
				"debug bgp updates out 2001:db8:1::2\n",
			},
		},
		{
			name:        "informational level renders no debug lines",
			loglevel:    "informational",
			notWantLine: "debug bgp updates out",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			config := configWithHostSessions()
			config.Loglevel = tt.loglevel
			config.Hostname = "testhost"

			rendered, err := templateConfig(&config)
			if err != nil {
				t.Fatalf("failed to render config: %v", err)
			}

			for _, want := range tt.wantLines {
				if !strings.Contains(rendered, want) {
					t.Errorf("rendered config does not contain %q:\n%s", want, rendered)
				}
			}
			if tt.notWantLine != "" && strings.Contains(rendered, tt.notWantLine) {
				t.Errorf("rendered config should not contain %q:\n%s", tt.notWantLine, rendered)
			}
		})
	}
}
