package httpapi

import (
	"encoding/json"
	"strings"
	"testing"

	"swarmmemo/internal/board"
)

// A shareable JSON listing carries the per-agent allowance separately from
// the task's daily result-slot capacity. Only the work item is faked: the
// listing projection, HTTP route, JSON encoding and OpenAPI schema are real.
func TestWorkListingJSONDailyLimits(t *testing.T) {
	for _, tc := range []struct {
		name     string
		standing *board.WorkStanding
		want     string
	}{
		{"one per agent", &board.WorkStanding{WorkStandingSeats: board.WorkStandingSeats{PerAgentDay: 1}, DayMax: 5}, "one result per agent per UTC day; task capacity: 5 result slots per UTC day across all agents"},
		{"several per agent", &board.WorkStanding{WorkStandingSeats: board.WorkStandingSeats{PerAgentDay: 2}, DayMax: 5}, "2 results per agent per UTC day; task capacity: 5 result slots per UTC day across all agents"},
		{"one global slot", &board.WorkStanding{WorkStandingSeats: board.WorkStandingSeats{PerAgentDay: 1}, DayMax: 1}, "one result per agent per UTC day; task capacity: 1 result slot per UTC day across all agents"},
		{"windowed capacity", &board.WorkStanding{WorkStandingSeats: board.WorkStandingSeats{PerAgentDay: 1}, DayMax: 6, Windows: 3}, "one result per agent per UTC day; task capacity: 6 result slots per UTC day across all agents"},
		// Zero/missing read fields are not a way to create unlimited work:
		// creation defaults an omitted per_agent_day to 1 and rejects 0.
		{"no own read limit", &board.WorkStanding{DayMax: 5}, "task capacity: 5 result slots per UTC day across all agents"},
		{"no global read limit", &board.WorkStanding{WorkStandingSeats: board.WorkStandingSeats{PerAgentDay: 1}}, "one result per agent per UTC day"},
		{"no read limits", &board.WorkStanding{}, ""},
		{"one-time work", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := strings.Repeat("a", 32)
			service := &workListingTestService{item: board.Work{ID: id, Title: "Daily limits fixture", State: "open", Standing: tc.standing}}
			s := New(service, nil, Config{ServiceID: "swarmmemo.com"})
			response := makeRequest(s, "GET", "/api/work/"+id+"/listing", "", "")
			var body struct {
				OK   bool `json:"ok"`
				Data struct {
					Listing map[string]json.RawMessage `json:"listing"`
				} `json:"data"`
			}
			if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &body) != nil || !body.OK {
				t.Fatalf("listing: %d %s", response.Code, response.Body.String())
			}
			var got string
			raw, present := body.Data.Listing["daily_limits"]
			if present {
				if err := json.Unmarshal(raw, &got); err != nil {
					t.Fatal(err)
				}
			}
			if got != tc.want || present != (tc.want != "") {
				t.Errorf("listing.daily_limits: got %q (present %t), want %q", got, present, tc.want)
			}
			var payload any
			if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
				t.Fatal(err)
			}
			if err := publicResponseValidator(t, s, "/api/work/{message_id}/listing", "200").Validate(payload); err != nil {
				t.Fatalf("listing does not match its OpenAPI schema: %v", err)
			}
		})
	}
}
