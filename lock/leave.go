package lock

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
)

const leaveDir = "leave"

var ErrLeft = errors.New("the run went elsewhere")

type leave struct {
	Want    json.RawMessage `json:"want,omitempty"`
	Stays   string          `json:"stays,omitempty"`
	Leaving bool            `json:"leaving,omitempty"`
	Short   bool            `json:"short,omitempty"`
}

type Place struct {
	res    *Resource
	ticket string
	me     Info
}

func (p Place) Offer(want json.RawMessage, why string) error {
	return p.change(func(l *leave) { l.Want, l.Stays = want, why })
}

func (p Place) Stays(why string) error {
	return p.change(func(l *leave) { l.Want, l.Stays, l.Leaving = nil, why, false })
}

func (p Place) Leaving(yes bool) error {
	gate, err := p.res.gate()
	if err != nil {
		return err
	}
	defer gate.Close()
	return p.change(func(l *leave) { l.Leaving = yes })
}

func (p Place) Ahead() []json.RawMessage {
	var wants []json.RawMessage
	for _, q := range p.res.line() {
		if q.path == p.ticket {
			break
		}
		if len(q.leave.Want) > 0 && !q.leave.Leaving {
			wants = append(wants, q.leave.Want)
		}
	}
	return wants
}

func (p Place) SameWorktree() bool {
	before := p.res.running()
	line := p.res.line()
	at := slices.IndexFunc(line, func(q queued) bool { return q.path == p.ticket })
	for _, q := range line[:max(at, 0)] {
		before = append(before, q.Info)
	}
	return slices.ContainsFunc(before, func(i Info) bool {
		return i.Project == p.me.Project && i.Worktree == p.me.Worktree && !(i.Reads && p.me.Reads)
	})
}

func (p Place) change(do func(*leave)) error {
	path := leavePath(p.ticket)
	now := readLeave(p.ticket)
	before, err := json.Marshal(now)
	if err != nil {
		return err
	}
	do(&now)
	data, err := json.Marshal(now)
	if err != nil || bytes.Equal(data, before) {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := filepath.Join(filepath.Dir(path), "."+filepath.Base(path))
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func (r *Resource) inTurn(ticket string) []queued {
	line := r.line()
	var need int64
	if at := slices.IndexFunc(line, func(q queued) bool { return q.path == ticket }); at >= 0 {
		need = line[at].MemBytes
	}
	return slices.DeleteFunc(line, func(q queued) bool {
		return q.path != ticket && (q.leave.Leaving || q.leave.Short && (q.MustFinish || q.MemBytes == 0 || need < q.MemBytes))
	})
}

func leavePath(ticket string) string {
	return filepath.Join(filepath.Dir(filepath.Dir(ticket)), leaveDir, filepath.Base(ticket))
}

func readLeave(ticket string) leave {
	var l leave
	data, err := os.ReadFile(leavePath(ticket))
	if err != nil || json.Unmarshal(data, &l) != nil {
		return leave{}
	}
	return l
}

func forget(ticket string) {
	os.Remove(ticket)
	os.Remove(whyPath(ticket))
	os.Remove(leavePath(ticket))
}
