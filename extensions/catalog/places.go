package catalog

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/pubhond/rlock/remote"
)

// place says how far one entry is on one host.
type place struct {
	Host    string `json:"host"`
	State   string `json:"state"`
	Percent int    `json:"percent"` // -1 when the size is not known
	Detail  string `json:"detail,omitempty"`
}

const (
	partial = "partial"
	// another is something else that has the name of the entry.
	another = "another"
)

// busy is the order in which states say what is going on with an entry.
var busy = []string{remote.RequestDownloading, remote.RequestUnpacking, remote.RequestQueued, remote.RequestApproval, remote.RequestFailed, remote.RequestReady, partial, another}

// rows joins the entries of the catalog with what the hosts have and were asked
// for, so that something asked for on one host shows up although the catalog of
// this machine never heard of it.
func rows(entries []Entry, hosts []remote.HostAvailability) []catalogEntry {
	all := []*catalogEntry{}
	byName := map[string]*catalogEntry{}
	for _, e := range entries {
		row := &catalogEntry{Entry: e}
		all = append(all, row)
		byName[strings.ToLower(e.Name)] = row
	}
	// An entry that says its source is only on a host that has it from there.
	listed := map[string]Entry{}
	for _, e := range entries {
		listed[strings.ToLower(e.Name)] = e
	}
	foreign := func(name string, sources []string) bool {
		e := listed[strings.ToLower(name)]
		return e.Source != "" && !e.From(sources)
	}
	row := func(name string) *catalogEntry {
		if r := byName[strings.ToLower(name)]; r != nil {
			return r
		}
		r := &catalogEntry{Entry: Entry{Name: name}}
		all, byName[strings.ToLower(name)] = append(all, r), r
		return r
	}
	for _, host := range hosts {
		here := map[string]place{}
		for _, d := range host.Datasets {
			r := row(d.Name)
			if foreign(d.Name, d.Sources) {
				here[d.Name] = place{Host: host.Host, State: another, Percent: -1, Detail: strings.Join(d.Sources, ", ")}
				continue
			}
			fill(r, "", d.About, d.Licence, "", cmp.Or(d.Bytes, d.DiskBytes))
			// A folder that nobody described was put there whole, so it counts.
			state := remote.RequestReady
			switch d.State {
			case remote.DatasetIncomplete:
				state = partial
			case remote.DatasetLoading:
				state = remote.RequestDownloading
			}
			here[d.Name] = place{Host: host.Host, State: state, Percent: -1}
		}
		for _, q := range host.Requests {
			if foreign(q.Name, []string{q.Source}) {
				if q.Active() || q.State == remote.RequestApproval {
					detail := q.Source
					if q.State == remote.RequestApproval {
						// Not approved with a button beside the wrong entry.
						detail += ", waits for: rlock catalog approve " + q.Name
					}
					here[q.Name] = place{Host: host.Host, State: another, Percent: -1, Detail: detail}
				}
				continue
			}
			p, present := here[q.Name]
			if !q.Active() && q.State != remote.RequestApproval && q.State != remote.RequestFailed {
				// Ready and cancelled requests add nothing to what the library says.
				if !present {
					continue
				}
			} else {
				p = place{Host: host.Host, State: q.State, Percent: -1, Detail: cmp.Or(q.Error, q.Note)}
				if q.Total > 0 && q.State == remote.RequestDownloading {
					p.Percent = int(min(100*q.Done/q.Total, 100))
				}
				here[q.Name] = p
			}
			r := row(q.Name)
			fill(r, Kind(q.Kind), q.About, q.Licence, q.Provider, q.Total)
			// Until it is all there, what has arrived is not the size.
			if q.Active() {
				r.Size = max(r.Size, q.Total)
			}
		}
		for name, p := range here {
			r := row(name)
			r.Places = append(r.Places, p)
		}
	}
	out := make([]catalogEntry, len(all))
	for i, r := range all {
		slices.SortFunc(r.Places, func(a, b place) int { return strings.Compare(a.Host, b.Host) })
		r.Available = []string{}
		for _, p := range r.Places {
			if p.State == remote.RequestReady {
				r.Available = append(r.Available, p.Host)
			}
		}
		if r.Places == nil {
			r.Places = []place{}
		}
		r.State, r.Summary = summarise(r.Places)
		out[i] = *r
	}
	return out
}

// fill completes what the catalog does not say about an entry.
func fill(r *catalogEntry, kind Kind, about, licence, provider string, size int64) {
	r.Kind, r.Description = cmp.Or(r.Kind, kind), cmp.Or(r.Description, about)
	r.Licence, r.Provider = cmp.Or(r.Licence, licence), cmp.Or(r.Provider, provider)
	r.Size = cmp.Or(r.Size, size)
}

var stateWords = map[string]string{
	remote.RequestDownloading: "downloading to ", remote.RequestUnpacking: "unpacking on ", remote.RequestQueued: "queued for ",
	remote.RequestApproval: "needs approval for ", remote.RequestFailed: "failed on ", remote.RequestReady: "ready on ", partial: "partial on ", another: "something else has this name on ",
}

// summarise says in one line where an entry is, however many hosts there are.
func summarise(places []place) (state, text string) {
	ready := 0
	for _, p := range places {
		if p.State == remote.RequestReady {
			ready++
		}
	}
	for _, state := range busy {
		var found []place
		for _, p := range places {
			if p.State == state {
				found = append(found, p)
			}
		}
		if len(found) == 0 {
			continue
		}
		where := found[0].Host
		if len(found) > 1 {
			where = fmt.Sprintf("%d hosts", len(found))
		}
		text := stateWords[state] + where
		if state == remote.RequestDownloading && len(found) == 1 && found[0].Percent >= 0 {
			text = fmt.Sprintf("downloading %d%% to %s", found[0].Percent, where)
		}
		if ready > 0 && state != remote.RequestReady {
			text += fmt.Sprintf(", ready on %d", ready)
		}
		return state, text
	}
	return "", "not synced"
}
