package services

import (
	"math"
	"testing"
)

// Before August 1987 NSIDC v4 is every other day: a year with no row on the
// day but rows either side still counts, as their mean, so n_years and the
// anomaly do not zig-zag with the date's parity (bug bounty r16 a93058ee).
func TestSeaIceSameDayFillsEveryOtherDayYears(t *testing.T) {
	s := pdSeries{
		D: []string{"1980-11-28", "1980-11-30", "1981-11-29", "1981-12-01", "2023-02-28", "2023-03-01", "2024-02-28", "2024-03-01", "2024-11-29", "2024-11-30", "2025-11-29"},
		V: []float64{10.0, 10.4, 10.1, 10.3, 14.0, 14.2, 14.5, 14.7, 8.0, 8.1, 7.9},
	}
	for _, c := range []struct {
		mmdd string
		want []float64
	}{
		{"11-29", []float64{10.2, 10.1, 8.0, 7.9}}, // 1980 filled from 11-28 and 11-30
		{"11-30", []float64{10.4, 10.2, 8.1}},      // 1981 filled from 11-29 and 12-01; 2025 has no 12-01
		{"02-29", []float64{14.6}},                 // only the leap year 2024; 2023 has no Feb 29
		{"07-01", nil},                             // no year has the day or both neighbours
	} {
		got := seaIceSameDay(s, c.mmdd)
		if len(got) != len(c.want) {
			t.Fatalf("%s: %v, want %v", c.mmdd, got, c.want)
		}
		for i := range got {
			if math.Abs(got[i]-c.want[i]) > 1e-9 {
				t.Errorf("%s: %v, want %v", c.mmdd, got, c.want)
				break
			}
		}
	}
	if got := seaIceSameDay(pdSeries{}, "11-29"); got != nil {
		t.Errorf("empty series: %v", got)
	}
}
