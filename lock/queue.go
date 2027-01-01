package lock

import (
	"cmp"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"time"
)

// An owner that had no turn for this long is forgotten.
const turnMemory = 24 * time.Hour

type queued struct {
	Info
	path  string
	leave leave
}

func whyPath(ticket string) string {
	return filepath.Join(filepath.Dir(filepath.Dir(ticket)), whyDir, filepath.Base(ticket))
}

// tellWhy shows other commands why a run waits. It is a file of its own, because
// a ticket that is being rewritten would drop out of the queue for a moment.
// The folder is made here and not in Open, which also has to work where nothing can be written.
func (r *Resource) tellWhy(ticket, why string) {
	if os.MkdirAll(filepath.Join(r.dir, whyDir), 0o700) != nil {
		return
	}
	tmp := filepath.Join(r.dir, whyDir, "."+filepath.Base(ticket))
	if os.WriteFile(tmp, []byte(why), 0o600) != nil || os.Rename(tmp, whyPath(ticket)) != nil {
		os.Remove(tmp)
	}
}

func (r *Resource) queue() []Info {
	infos := []Info{}
	for _, q := range r.line() {
		infos = append(infos, q.Info)
	}
	return infos
}

// line is the queue in the order in which runs get their turn.
func (r *Resource) line() []queued {
	var line []queued
	for _, path := range liveTickets(filepath.Join(r.dir, queueDir)) {
		if info, ok := readTicket(path); ok {
			why, _ := os.ReadFile(whyPath(path))
			info.Why = string(why)
			l := readLeave(path)
			info.Stays = l.Stays
			if l.Leaving {
				info.Why = "it is being sent to another machine"
			}
			line = append(line, queued{info, path, l})
		}
	}
	// Runs that disagree about the order would wait for each other, so one that
	// goes by arrival, such as a run of an older rlock, makes all of them do so.
	if len(line) < 2 || slices.ContainsFunc(line, func(q queued) bool { return !q.Fair }) {
		return line
	}
	turns := r.turns()
	for _, info := range r.running() {
		turns[info.owner()] = later(turns[info.owner()], info.Since)
	}
	// A run counts from its arrival or from the last turn of its owner, whichever
	// is later. What arrives from now on comes after it, so its turn always comes.
	slices.SortStableFunc(line, func(a, b queued) int {
		return later(turns[a.owner()], a.Since).Compare(later(turns[b.owner()], b.Since))
	})
	return line
}

func (r *Resource) running() []Info {
	return State{Holder: r.holder(), Beside: readTickets(filepath.Join(r.dir, besideDir))}.Running()
}

func (i Info) owner() string {
	return cmp.Or(i.Owner, i.Project+"\x00"+i.Worktree)
}

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// TookTurn remembers that the owner of a run had a turn, for the runs it still has in the queue.
func (r *Resource) TookTurn(me Info) error {
	gate, err := r.gate()
	if err != nil {
		return err
	}
	defer gate.Close()
	turns := r.turns()
	for owner, at := range turns {
		if time.Since(at) > turnMemory {
			delete(turns, owner)
		}
	}
	turns[me.owner()] = time.Now()
	data, err := json.Marshal(turns)
	if err != nil {
		return err
	}
	tmp := filepath.Join(r.dir, ".turns.tmp")
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(r.dir, turnsFile))
}

func (r *Resource) turns() map[string]time.Time {
	turns := map[string]time.Time{}
	if data, err := os.ReadFile(filepath.Join(r.dir, turnsFile)); err == nil {
		json.Unmarshal(data, &turns)
	}
	if turns == nil {
		turns = map[string]time.Time{}
	}
	return turns
}
