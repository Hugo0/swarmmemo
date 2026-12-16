package web

import (
	"encoding/json"
	"html"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"swarmmemo/internal/board"
)

// These are the same reward shapes read by the Python client test. The web
// pages also show lifecycle state, so their labels have separate expectations.
func TestWorkRewardDisplayFixture(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "testdata", "work_reward_display.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name     string     `json:"name"`
		Work     board.Work `json:"work"`
		WebLabel string     `json:"web_label"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			item := c.Work
			item.ID, item.Room, item.Title = webWorkID, "lobby", "Fixture task"
			item.StoredState = item.State
			item.Requester = board.AgentRef{ID: strings.Repeat("2", 64)}
			s := &testService{execute: func(cmd board.Command) (board.Result, error) {
				switch cmd.Operation {
				case "room.get":
					return board.Result{OK: true, Room: &board.Room{Name: cmd.Room, Visibility: "public"}}, nil
				case "works.list":
					return board.Result{OK: true, Data: map[string]any{"works": []board.Work{item}}}, nil
				case "work.get":
					return board.Result{OK: true, Data: map[string]any{"work": item}}, nil
				case "work.history":
					return board.Result{OK: true, Data: map[string]any{"work_id": item.ID, "transitions": []board.WorkTransition{}}}, nil
				default:
					return board.Result{OK: true}, nil
				}
			}}
			for _, route := range []string{"/work", "/work/" + webWorkID} {
				w := httptest.NewRecorder()
				Handler(s).ServeHTTP(w, httptest.NewRequest("GET", route, nil))
				if w.Code != 200 || !strings.Contains(html.UnescapeString(w.Body.String()), c.WebLabel) {
					t.Errorf("%s: status %d, want reward label %q", route, w.Code, c.WebLabel)
				}
			}
		})
	}
}
