package ec2_test

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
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
			periods := []ec2.SpotPeriod{{Boot: "a", Kind: "m7i.4xlarge", Zone: "us-east-1a", Start: 100, End: 1900}}
			first := ec2.Status{State: "running", Market: "spot", Hourly: 1, Boot: "a", Periods: periods}
			c.TrackSpotCost(t.Context(), &first)
			periods = append(periods, ec2.SpotPeriod{Boot: "b", Kind: "m7i.4xlarge", Zone: "us-east-1a", Start: 5000, End: 6800})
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

func pricedWorld(t *testing.T, changes map[string]any) (*fakeWorld, ec2.Config) {
	t.Helper()
	w := newWorld(t, changes)
	writeFiles(t, w.dir, map[string]string{"config/ec2.json": `{"profile":"test","account":"012345678901","instance":"i-12345678","region":"us-east-1","hourly_usd":2}`})
	if err := os.Mkdir(filepath.Join(w.dir, "config", "ec2"), 0700); err != nil {
		t.Fatal(err)
	}
	c, err := ec2.Load(w.manager.Global)
	if err != nil {
		t.Fatal(err)
	}
	return w, c
}

func TestSpotPeriodValues(t *testing.T) {
	for name, tc := range map[string]struct {
		zone, kind string
		asked      bool
	}{
		"zone":                      {zone: "us-east-1a", kind: "m7i.4xlarge", asked: true},
		"government zone":           {zone: "us-gov-west-1b", kind: "c8g.metal-24xl", asked: true},
		"two figures apart":         {zone: "ap-southeast-2c", kind: "u-6tb1.56xlarge", asked: true},
		"local zone":                {zone: "us-west-2-lax-1a", kind: "m7i-flex.large", asked: true},
		"longer region":             {zone: "eusc-de-east-1a", kind: "mac2-m2pro.metal", asked: true},
		"option as type":            {zone: "us-east-1a", kind: "--endpoint-url=https://example.invalid"},
		"short option as type":      {zone: "us-east-1a", kind: "-h"},
		"option as zone":            {zone: "--no-verify-ssl", kind: "m7i.4xlarge"},
		"file as zone":              {zone: "file:///invented/file", kind: "m7i.4xlarge"},
		"binary file as zone":       {zone: "fileb:///invented/file", kind: "m7i.4xlarge"},
		"address as zone":           {zone: "http://example.invalid/", kind: "m7i.4xlarge"},
		"file as type":              {zone: "us-east-1a", kind: "file://invented.file"},
		"address as type":           {zone: "us-east-1a", kind: "https://example.invalid/m7i.large"},
		"structure as type":         {zone: "us-east-1a", kind: `["m7i.large"]`},
		"two types":                 {zone: "us-east-1a", kind: "m7i.large c7i.large"},
		"line end after type":       {zone: "us-east-1a", kind: "m7i.4xlarge\n"},
		"line end after zone":       {zone: "us-east-1a\n", kind: "m7i.4xlarge"},
		"second line after zone":    {zone: "us-east-1a\nfile:///invented/file", kind: "m7i.4xlarge"},
		"space before zone":         {zone: " us-east-1a", kind: "m7i.4xlarge"},
		"region instead of zone":    {zone: "us-east-1", kind: "m7i.4xlarge"},
		"type without a size":       {zone: "us-east-1a", kind: "m7i"},
		"no zone":                   {kind: "m7i.4xlarge"},
		"no type":                   {zone: "us-east-1a"},
		"zero byte after the type":  {zone: "us-east-1a", kind: "m7i.large\x00"},
		"other characters for zone": {zone: "us-east-1a;true", kind: "m7i.4xlarge"},
	} {
		t.Run(name, func(t *testing.T) {
			w, c := pricedWorld(t, map[string]any{"prices": []map[string]string{{"AvailabilityZone": tc.zone, "InstanceType": tc.kind, "SpotPrice": "0.5000"}}})
			s := ec2.Status{State: "running", Market: "spot", Hourly: 1, Periods: []ec2.SpotPeriod{{Boot: "a", Zone: tc.zone, Kind: tc.kind, Start: 100, End: 1900}}}
			c.TrackSpotCost(t.Context(), &s)
			var want []string
			spot := 0.0
			if tc.asked {
				want, spot = []string{"describe-spot-price-history --availability-zone=" + tc.zone + " --instance-types=" + tc.kind + " --product-descriptions Linux/UNIX --start-time=1970-01-01T00:01:40Z --query SpotPriceHistory[-1].SpotPrice"}, 0.25
			}
			if got := w.cloud().Log; !slices.Equal(got, want) {
				t.Errorf("aws calls = %q, want %q", got, want)
			}
			if s.Compute == nil || s.Compute.Spot != spot || s.Compute.Partial == tc.asked {
				t.Errorf("cost = %+v, want %v", s.Compute, spot)
			}
		})
	}
}

func TestSpotLookupLimit(t *testing.T) {
	for name, tc := range map[string]struct {
		boots, periods int
		refused        bool
		first, second  int
	}{
		"more boots than one pass asks for": {boots: 30, periods: 30, first: 20, second: 30},
		"one boot in several periods":       {boots: 1, periods: 5, first: 1, second: 1},
		"a refused boot":                    {boots: 1, periods: 5, refused: true, first: 1, second: 2},
		"many refused boots":                {boots: 30, periods: 90, refused: true, first: 20, second: 40},
	} {
		t.Run(name, func(t *testing.T) {
			changes := map[string]any{}
			if tc.refused {
				changes["fail"] = map[string]string{"describe-spot-price-history": "Throttling"}
			}
			w, c := pricedWorld(t, changes)
			var periods []ec2.SpotPeriod
			for i := range tc.periods {
				periods = append(periods, ec2.SpotPeriod{Boot: fmt.Sprintf("boot-%d", i%tc.boots), Zone: "us-east-1a", Kind: "c7i.8xlarge", Start: int64(100 * (i + 1)), End: int64(100*(i+1) + 36)})
			}
			for _, want := range []int{tc.first, tc.second} {
				s := ec2.Status{State: "running", Market: "spot", Hourly: 1, Periods: periods}
				c.TrackSpotCost(t.Context(), &s)
				if got := w.cloud().calls("describe-spot-price-history"); got != want {
					t.Fatalf("lookups so far = %d, want %d", got, want)
				}
				complete := !tc.refused && want >= tc.boots
				if s.Compute == nil || s.Compute.Partial == complete {
					t.Errorf("cost = %+v, want complete %v", s.Compute, complete)
				}
			}
		})
	}
}

func TestWorkerDoesNotReplaceKnownValues(t *testing.T) {
	claimed := map[string]any{"state": "stopped", "market": "on-demand", "instance_type": "--debug", "zone": "file:///invented/file", "hourly_usd": 999, "interrupted": true, "name": "..", "workers": []map[string]any{{"name": "x"}}, "compute": map[string]any{"spot": 999}, "ready_seconds": 999, "slots": 24}
	for name, tc := range map[string]struct {
		status map[string]any
		failed bool
	}{
		"the values of the worker": {status: claimed},
		"other letter case":        {status: map[string]any{"State": "stopped", "Market": "on-demand", "HOURLY_USD": 999, "Zone": "invented", "slots": 24}},
		"an answer read in part":   {status: map[string]any{"state": "stopped", "market": "on-demand", "hourly_usd": 999, "cores": "many", "slots": 24}, failed: true},
	} {
		t.Run(name, func(t *testing.T) {
			w := newRunning(t, map[string]any{"status": tc.status})
			c, err := ec2.Load(w.manager.Global)
			if err != nil {
				t.Fatal(err)
			}
			s, err := c.Status(t.Context())
			if (err != nil) != tc.failed {
				t.Fatalf("status error = %v", err)
			}
			got := fmt.Sprintf("%s %s %s %s %v %v %q %d %v %d %v %d", s.State, s.Market, s.InstanceType, s.Zone, s.Hourly, s.Interrupted, s.Name, len(s.Workers), s.Compute, s.ReadySeconds, s.Spend, s.Slots)
			if want := `running spot c7i.8xlarge us-east-1d 0.6131 false "" 0 <nil> 0 0 24`; got != want {
				t.Errorf("status = %q, want %q", got, want)
			}
		})
	}
}

func TestDashboardPricesOnlyWellFormedPeriods(t *testing.T) {
	w := newRunning(t, map[string]any{"status": map[string]any{"market": "on-demand", "boot": "now", "spot_periods": []map[string]any{
		{"boot": "a", "zone": "file:///invented/file", "type": "--endpoint-url=https://example.invalid", "start": 100, "end": 1900},
		{"boot": "b", "zone": "us-east-1d", "type": "c7i.8xlarge", "start": 2000, "end": 3800},
	}}})
	c, err := ec2.Load(w.manager.Global)
	if err != nil {
		t.Fatal(err)
	}
	s, err := c.Dashboard(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if got := w.cloud().calls("describe-spot-price-history"); got != 1 {
		t.Errorf("lookups = %d, want 1: %q", got, w.cloud().Log)
	}
	if s.Compute == nil || !s.Compute.Partial || s.Compute.Seconds != 1800 {
		t.Errorf("cost = %+v", s.Compute)
	}
}
