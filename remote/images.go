package remote

import (
	"context"
	"encoding/json"
	"os"
	"regexp"
	"time"
)

type baseImages struct {
	Engine string      `json:"engine,omitempty"`
	Images []baseImage `json:"images"`
}

type baseImage struct {
	Alias   string            `json:"alias"`
	Ref     string            `json:"ref"`
	Present bool              `json:"present"`
	ID      string            `json:"id,omitempty"`
	Created *time.Time        `json:"created,omitempty"`
	Bytes   int64             `json:"size_bytes,omitempty"`
	Labels  map[string]string `json:"labels,omitempty"`
	Error   string            `json:"error,omitempty"`
}

var missingImage = regexp.MustCompile(`(?i)no such (image|object)|image not known`)

// BaseImages lists the images that worker.json on this machine gives a name.
// One that is not downloaded or cannot be read is listed as such.
func BaseImages(ctx context.Context, project string) (any, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	settings, err := workerSettings(home, project)
	if err != nil {
		return nil, err
	}
	all := baseImages{Images: []baseImage{}}
	aliases := named(settings, imageSetting)
	if len(aliases) == 0 {
		return all, nil
	}
	e, err := findEngine("", settings)
	if err != nil {
		return nil, err
	}
	all.Engine = e.kind
	for _, alias := range aliases {
		all.Images = append(all.Images, e.baseImage(ctx, alias, settings))
		if ctx.Err() != nil {
			return nil, context.Cause(ctx)
		}
	}
	return all, nil
}

func (e engine) baseImage(ctx context.Context, alias string, settings map[string]string) baseImage {
	img := baseImage{Alias: alias, Ref: settings[imageSetting+alias]}
	ref, err := imageRef(alias, settings)
	if err != nil {
		img.Error = err.Error()
		return img
	}
	out, err := e.output(ctx, engineTime, "image", "inspect", ref)
	if err != nil {
		if !missingImage.MatchString(err.Error()) {
			img.Error = err.Error()
		}
		return img
	}
	var found []struct {
		ID      string `json:"Id"`
		Created *time.Time
		Size    int64
		Labels  map[string]string
		Config  struct{ Labels map[string]string }
	}
	if err := json.Unmarshal(out, &found); err != nil {
		img.Error = err.Error()
		return img
	}
	if len(found) == 0 {
		return img
	}
	f := found[0]
	img.Present, img.ID, img.Created, img.Bytes, img.Labels = true, f.ID, f.Created, f.Size, f.Config.Labels
	if len(img.Labels) == 0 {
		img.Labels = f.Labels
	}
	return img
}
