package browserworker

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestDisplayCleaningPreservesIndependentPathExpansionInputs(t *testing.T) {
	state := newStreamState(Task{TaskID: strings.Repeat("a", 32), Kind: KindPreview, MaxItems: 1})
	event := Event{TaskID: strings.Repeat("a", 32), Type: EventItem, ItemID: "/one", Name: "A\u200DB", Collection: "X\x00Y", RelativeFolder: "safe"}
	if err := state.accept(&event); err != nil {
		t.Fatal(err)
	}
	if event.Name != "AB" || event.Collection != "XY" || event.RawName != "A\u200DB" || event.RawCollection != "X\x00Y" {
		t.Fatal("path input was altered with display text")
	}
	data, _ := json.Marshal(event)
	if strings.Contains(string(data), "RawName") || strings.Contains(string(data), "200d") {
		t.Fatal("raw path input escaped into JSON")
	}
}
