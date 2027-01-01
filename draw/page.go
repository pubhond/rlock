package draw

import (
	"bytes"
	"compress/gzip"
	_ "embed"
	"fmt"
	"html/template"
	"io"
	"math"
	"slices"
	"strconv"
	"time"
)

var (
	//go:embed page.html
	pageHTML string
	//go:embed plotly-gl3d.min.js.gz
	plotly []byte

	page  = template.Must(template.New("page").Funcs(template.FuncMap{"count": count}).Parse(pageHTML))
	kinds = []string{Tests: "Tests", Browser: "Browser tests", Checks: "Checks and builds", Other: "Everything else"}
)

type row struct {
	Project, Kind string
	Jobs          int
	Cells         []string
}

func Page(w io.Writer, projects []Project) error {
	packed, err := gzip.NewReader(bytes.NewReader(plotly))
	if err != nil {
		return err
	}
	library, err := io.ReadAll(packed)
	if err != nil {
		return err
	}
	var rows []row
	points := [][]Point{}
	first, last := int64(math.MaxInt64), int64(0)
	for _, p := range projects {
		points = append(points, append([]Point{}, p.Points...))
		for _, at := range p.Points {
			first, last = min(first, at.day), max(last, at.day)
		}
		rows = append(rows, summary(p)...)
	}
	span := ""
	if len(rows) > 0 {
		span = days(time.Unix(first, 0), time.Unix(last, 0))
	}
	return page.Execute(w, map[string]any{"Projects": projects, "Points": points, "Rows": rows, "Span": span, "Plotly": template.JS(library)})
}

func summary(p Project) []row {
	seconds := func(at Point) float64 { return at.Seconds }
	cores := func(at Point) float64 { return at.Cores }
	mb := func(at Point) float64 { return at.MB }
	var rows []row
	for kind, name := range kinds {
		some := slices.DeleteFunc(slices.Clone(p.Points), func(at Point) bool { return at.Kind != Kind(kind) })
		if len(some) == 0 {
			continue
		}
		rows = append(rows, row{p.Name, name, len(some), []string{
			duration(median(some, seconds)), fmt.Sprintf("%.1f", median(some, cores)), size(median(some, mb)),
			duration(most(some, seconds)), size(most(some, mb)),
		}})
	}
	return rows
}

func days(from, to time.Time) string {
	const layout = "2 January 2006"
	a, b := from.Format(layout), to.Format(layout)
	if a == b {
		return a
	}
	return a + " to " + b
}

func count(n int) string {
	if n < 1000 {
		return strconv.Itoa(n)
	}
	return fmt.Sprintf("%s,%03d", count(n/1000), n%1000)
}
