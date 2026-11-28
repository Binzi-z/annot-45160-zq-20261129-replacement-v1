package fixture

import (
	"encoding/json"
	"os"
	"testing"
)

func TestPublishedInput(t *testing.T) {
	var data struct {
		Writes      []string `json:"writes"`
		Edges       [][]int  `json:"edges"`
		Generations []int    `json:"generations"`
	}
	raw, err := os.ReadFile("fixture.json")
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(raw, &data); err != nil {
		t.Fatal(err)
	}
	if src, err := os.ReadFile("task/PROMPT.txt"); err != nil || len(src) == 0 {
		t.Fatal("missing prompt")
	}
	if len(data.Writes) != 4 || len(data.Edges) != 1 || data.Writes[data.Edges[0][0]] != "pointer" || data.Writes[data.Edges[0][1]] != "marker" || data.Generations[0] == data.Generations[1] {
		t.Fatal(data)
	}
}
