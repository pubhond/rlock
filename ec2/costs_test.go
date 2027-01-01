package ec2_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/pubhond/rlock/ec2"
)

func TestSpotCompute(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		market           string
		stopped, overlap bool
		want             float64
	}{
		"current and earlier sessions": {market: "spot", want: 1.5},
		"no charge for stopped time":   {market: "spot", stopped: true, want: 0.5},
		"benchmark excluded":           {market: "on-demand"},
		"duplicate interval":           {market: "spot", overlap: true, want: 1.5},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			if err := os.Mkdir(filepath.Join(dir, "ec2"), 0700); err != nil {
				t.Fatal(err)
			}
			config := `{"profile":"personal","account":"012345678901","instance":"i-12345678","region":"us-east-1","hourly_usd":2}`
			if err := os.WriteFile(filepath.Join(dir, "ec2.json"), []byte(config), 0600); err != nil {
				t.Fatal(err)
			}
			c, err := ec2.Load(filepath.Join(dir, "config.json"))
			if err != nil {
				t.Fatal(err)
			}
			periods := []ec2.SpotPeriod{{Boot: "a", Start: 100, End: 1900}}
			first := ec2.Status{State: "running", Market: "spot", Hourly: 1, Boot: "a", Periods: periods}
			c.TrackSpotCost(t.Context(), &first)
			periods = append(periods, ec2.SpotPeriod{Boot: "b", Start: 5000, End: 6800})
			if tc.overlap {
				periods = append(periods, periods[1])
			}
			s := ec2.Status{State: "running", Market: tc.market, Hourly: 2, Uptime: 2500, Boot: "b", Periods: periods}
			if tc.stopped {
				s.State = "stopped"
				s.Periods = nil
			}
			for range 2 {
				c.TrackSpotCost(t.Context(), &s)
				if tc.market != "spot" {
					if s.Compute != nil {
						t.Fatalf("unexpected benchmark cost: %+v", s.Compute)
					}
					continue
				}
				if s.Compute == nil || s.Compute.Spot != tc.want || s.Compute.Partial != tc.overlap {
					t.Fatalf("cost = %+v, want %v", s.Compute, tc.want)
				}
				if !tc.stopped && (s.ReadySeconds != 1800 || s.Spend != 1) {
					t.Fatalf("this boot: %d, %v", s.ReadySeconds, s.Spend)
				}
			}
			c.Region = "other"
			offline := ec2.Status{State: "stopped"}
			c.TrackSpotCost(t.Context(), &offline)
			if offline.Compute != nil {
				t.Fatal("reused another region's costs")
			}
		})
	}
}
