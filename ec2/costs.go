package ec2

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"time"
)

const spotLookups = 20

var (
	spotZone = regexp.MustCompile(`^[a-z]{2,4}(-[a-z]{1,10}){1,2}-[0-9](-[a-z]{3}-[0-9])?[a-z]$`)
	spotKind = regexp.MustCompile(`^[a-z][a-z0-9-]{0,30}\.[a-z0-9][a-z0-9-]{0,20}$`)
)

type ComputeCost struct {
	Since   int64   `json:"since"`
	AsOf    int64   `json:"as_of"`
	Seconds int64   `json:"seconds"`
	Spot    float64 `json:"spot"`
	Partial bool    `json:"partial,omitempty"`
}

type SpotPeriod struct {
	Boot  string `json:"boot"`
	Kind  string `json:"type"`
	Zone  string `json:"zone"`
	Start int64  `json:"start"`
	End   int64  `json:"end"`
}

type spotHistory struct {
	Account string
	Region  string
	Rates   map[string]float64
	Cost    *ComputeCost
}

func (c Config) TrackSpotCost(ctx context.Context, s *Status) {
	if c.dir == "" || s.Market != "" && s.Market != "spot" {
		return
	}
	path := filepath.Join(c.dir, "spot-cost.json")
	var saved spotHistory
	if raw, err := os.ReadFile(path); err == nil && json.Unmarshal(raw, &saved) == nil && saved.Account == c.Account && saved.Region == c.Region {
		s.Compute = saved.Cost
	} else {
		saved = spotHistory{Account: c.Account, Region: c.Region}
	}
	if len(s.Periods) == 0 || s.State != "running" || s.Market != "spot" {
		return
	}
	if saved.Rates == nil {
		saved.Rates = make(map[string]float64)
	}
	cost := new(ComputeCost)
	s.ReadySeconds = 0
	asked := make(map[string]bool)
	for _, period := range s.Periods {
		if period.Start <= 0 || period.End < period.Start || period.Start < cost.AsOf || period.Boot == "" || !spotZone.MatchString(period.Zone) || !spotKind.MatchString(period.Kind) {
			cost.Partial = true
			continue
		}
		if cost.Since == 0 {
			cost.Since = period.Start
		}
		cost.AsOf = period.End
		seconds := period.End - period.Start
		rate := saved.Rates[period.Boot]
		if period.Boot == s.Boot {
			s.ReadySeconds += seconds
			rate = s.Hourly
		} else if rate <= 0 && !asked[period.Boot] && len(asked) < spotLookups {
			asked[period.Boot] = true
			rate = c.spotRate(ctx, period)
		}
		if rate <= 0 {
			cost.Partial = true
			continue
		}
		saved.Rates[period.Boot] = rate
		cost.Seconds += seconds
		cost.Spot += float64(seconds) * rate / 3600
	}
	s.Compute = cost
	if s.Boot != "" {
		s.Spend = float64(s.ReadySeconds) * s.Hourly / 3600
	}
	saved.Cost = cost
	if data, err := json.Marshal(saved); err == nil && os.WriteFile(path+".tmp", data, 0600) == nil {
		_ = os.Rename(path+".tmp", path)
	}
}

func (c Config) spotRate(ctx context.Context, period SpotPeriod) float64 {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	raw, err := c.aws(ctx, "ec2", "describe-spot-price-history", "--availability-zone="+period.Zone, "--instance-types="+period.Kind, "--product-descriptions", "Linux/UNIX", "--start-time="+time.Unix(period.Start, 0).UTC().Format(time.RFC3339), "--query", "SpotPriceHistory[-1].SpotPrice")
	var price string
	if err != nil || json.Unmarshal(raw, &price) != nil {
		return 0
	}
	rate, _ := strconv.ParseFloat(price, 64)
	return rate
}
