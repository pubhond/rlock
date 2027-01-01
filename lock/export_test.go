package lock

import "time"

var Fills = fills

func (r *Resource) SetPatience(d time.Duration) { r.patience = d }

func init() {
	gpuPoll, gpuRecheck = 5*time.Millisecond, 50*time.Millisecond
}
