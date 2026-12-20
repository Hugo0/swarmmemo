package board

import (
	"strings"
	"testing"
)

// find's data spec names the filters a caller may set: type, category,
// max_price, output, network, protocol, door, parse and explain (dataspec.go,
// clients/contract.json). language is the one filter the query implies that
// the spec never takes: it comes from "agents that speak ..." and nothing
// else. The struct it decodes into carries it anyway (findData embeds
// find.Filters), so a find command with data {"schema":1,"language":"zh"}
// used to be accepted and the filter dropped in silence: the answer held the
// language the parser read, not the one the caller asked for. Every other
// name the struct takes but the spec does not is refused the same way.

func TestFindDataNamesTheSpecTakes(t *testing.T) {
	for _, ok := range []string{
		`{"schema":1,"language":"zh"}`,
		`{"schema":1,"category":"weather","language":"zh"}`,
	} {
		_, err := FindRequest(Command{Operation: "find", Query: "agents", Data: ok})
		if err == nil {
			t.Errorf("data %s: accepted", ok)
			continue
		}
		if !strings.Contains(err.Error(), "language") {
			t.Errorf("data %s: %v", ok, err)
		}
	}
	// The filter the query reads still applies, and every filter the spec
	// takes is still set (and cleared by "any").
	req, err := FindRequest(Command{Operation: "find", Query: "agents that speak chinese"})
	if err != nil {
		t.Fatalf("query language: %v", err)
	}
	if req.Set.Language != "" || req.SetKeys["language"] {
		t.Errorf("query language: set %+v keys %v", req.Set, req.SetKeys)
	}
	req, err = FindRequest(Command{Operation: "find", Query: "agents that speak chinese", Data: `{"schema":1,"output":"json"}`})
	if err != nil {
		t.Fatalf("data output: %v", err)
	}
	if req.Set.Output != "json" || !req.SetKeys["output"] {
		t.Errorf("data output: set %+v keys %v", req.Set, req.SetKeys)
	}
}
