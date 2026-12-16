package engine

import (
	"fmt"
	"sovrel.local/sovrel/internal/model"
	"strings"
	"testing"
)

func TestSuspiciousFilePatterns(t *testing.T) {
	var baseline changeIndex
	baseline.load(nil)
	add := func(x *changeIndex, path, content string) {
		x.add(model.Entry{Path: path, Kind: "file", Size: 128, Chunks: []string{content}})
	}
	for i := range 16 {
		add(&baseline, fmt.Sprintf("a/%d.txt", i), "before")
	}
	for _, scenario := range []string{"renamed", "safe copies", "notes", "notes only", "move"} {
		t.Run(scenario, func(t *testing.T) {
			var x changeIndex
			x.load(baseline.rows)
			for i := range 16 {
				name := fmt.Sprintf("a/%d.txt", i)
				if i >= 6 {
					add(&x, name, "before")
					continue
				}
				switch scenario {
				case "renamed":
					add(&x, name+".new", "after")
				case "move":
					add(&x, name+".new", "before")
				case "safe copies":
					add(&x, name+".new", "after")
					add(&x, name, "before")
				case "notes", "notes only":
					if scenario == "notes" {
						add(&x, name, "after")
					} else {
						add(&x, name, "before")
					}
					add(&x, fmt.Sprintf("a/%d/help.txt", i), "shared")
				}
			}
			if strings.Contains(x.warning(), "paused") != (scenario == "renamed" || scenario == "notes") {
				t.Fatal(scenario, x.warning())
			}
		})
	}
}
