package web

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"swarmmemo/internal/board"
)

func TestWorkRewardLabelsFixture(t *testing.T) {
	raw, err := os.ReadFile(filepath.FromSlash("../../testdata/work_reward_labels.json"))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	var fixture struct {
		Cases []struct {
			Name           string          `json:"name"`
			Work           board.Work      `json:"work"`
			WebListing     string          `json:"web_listing"`
			StandingReward string          `json:"standing_reward"`
			UnpaidTiers    map[string]bool `json:"unpaid_tiers"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("unmarshal fixture: %v", err)
	}
	if len(fixture.Cases) == 0 {
		t.Fatal("fixture has no cases")
	}
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			if got := workListingReward(tc.Work); got != tc.WebListing {
				t.Errorf("workListingReward() = %q, want %q", got, tc.WebListing)
			}
			if tc.StandingReward != "" {
				if got := standingReward(tc.Work.Standing, tc.Work.Reward); got != tc.StandingReward {
					t.Errorf("standingReward() = %q, want %q", got, tc.StandingReward)
				}
			}
			for tier, want := range tc.UnpaidTiers {
				if got := unpaidTier(tc.Work.Standing, tier); got != want {
					t.Errorf("unpaidTier(%q) = %v, want %v", tier, got, want)
				}
			}
		})
	}
}
