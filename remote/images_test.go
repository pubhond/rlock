package remote_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/pubhond/rlock/remote"
)

func TestBaseImages(t *testing.T) {
	type listed struct {
		Alias, Ref, ID, Error string
		Present               bool
		Bytes                 int64 `json:"size_bytes"`
		Labels                map[string]string
	}
	list := func(t *testing.T, project string) []listed {
		t.Helper()
		got, err := remote.BaseImages(t.Context(), project)
		if err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(got)
		if err != nil {
			t.Fatal(err)
		}
		var out struct{ Images []listed }
		if err := json.Unmarshal(data, &out); err != nil {
			t.Fatal(err)
		}
		if out.Images == nil {
			t.Fatalf("no list in %s", data)
		}
		return out.Images
	}
	t.Run("nothing configured", func(t *testing.T) {
		newRunStand(t, nil)
		if got := list(t, ""); len(got) != 0 {
			t.Errorf("images = %+v", got)
		}
	})
	t.Run("no engine", func(t *testing.T) {
		newRunStand(t, map[string]string{"RLOCK_IMAGE_base": "localhost/base:1"})
		if got, err := remote.BaseImages(t.Context(), ""); err == nil {
			t.Errorf("images = %+v", got)
		}
	})
	s := newRunStand(t, map[string]string{"RLOCK_IMAGE_audio": "localhost/audio:1", "RLOCK_IMAGE_bad": "-x", "RLOCK_IMAGE_base": "localhost/base:1", "RLOCK_IMAGE_old": "localhost/old:1"}, "podman")
	for name, data := range map[string]string{
		"localhost_base_1":  `[{"Id":"abc","Created":"2026-01-02T03:04:05Z","Size":42,"Config":{"Labels":{"team.keep":"true"}}}]`,
		"localhost_old_1":   `[{"Id":"def","Size":7,"Labels":{"rlock.keep":"true"},"Config":{}}]`,
		"localhost_tuned_1": `[{"Id":"fed","Size":8,"Config":{"Labels":null}}]`,
	} {
		if err := os.WriteFile(filepath.Join(s.state, "images", name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	got := list(t, "")
	if len(got) != 4 {
		t.Fatalf("images = %+v", got)
	}
	if a := got[0]; a.Alias != "audio" || a.Present || a.Error != "" {
		t.Errorf("image that is not downloaded = %+v", a)
	}
	if b := got[1]; b.Alias != "bad" || b.Present || b.Error == "" {
		t.Errorf("invalid image = %+v", b)
	}
	if b := got[2]; b.Ref != "localhost/base:1" || !b.Present || b.ID != "abc" || b.Bytes != 42 || b.Labels["team.keep"] != "true" {
		t.Errorf("image = %+v", b)
	}
	if o := got[3]; !o.Present || o.Labels["rlock.keep"] != "true" {
		t.Errorf("image with Podman labels = %+v", o)
	}
	if b := list(t, "tuned")[2]; b.Ref != "localhost/tuned:1" || b.ID != "fed" {
		t.Errorf("image of the project = %+v", b)
	}
	s.set("down")
	if a := list(t, "")[0]; a.Present || a.Error == "" {
		t.Errorf("image while the engine is down = %+v", a)
	}
}
