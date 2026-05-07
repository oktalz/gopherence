package model

import (
	"strings"
	"testing"
)

func TestValidateChartContent_Valid(t *testing.T) {
	cases := []struct {
		name string
		raw  ChartContent
	}{
		{
			name: "bar with categories",
			raw: ChartContent{
				Type:       "bar",
				Categories: []string{"Q1", "Q2", "Q3"},
				Series: []ChartSeries{
					{Name: "A", Values: []float64{1, 2, 3}},
					{Name: "B", Values: []float64{4, 5, 6}},
				},
			},
		},
		{
			name: "line without categories",
			raw: ChartContent{
				Type: "line",
				Series: []ChartSeries{
					{Values: []float64{1, 2, 3, 4}},
				},
			},
		},
		{
			name: "pie single series, all non-negative",
			raw: ChartContent{
				Type:   "pie",
				Series: []ChartSeries{{Values: []float64{10, 20, 30}}},
			},
		},
		{
			name: "scatter with points",
			raw: ChartContent{
				Type:   "scatter",
				Series: []ChartSeries{{Points: []ChartPoint{{X: 0, Y: 0}, {X: 1, Y: 2}}}},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateChartContent("e1", mustJSON(t, tc.raw)); err != nil {
				t.Fatalf("expected valid, got %v", err)
			}
		})
	}
}

func TestValidateChartContent_Invalid(t *testing.T) {
	cases := []struct {
		name string
		raw  ChartContent
		want string // substring expected in error
	}{
		{
			name: "unknown type",
			raw:  ChartContent{Type: "spaghetti", Series: []ChartSeries{{Values: []float64{1}}}},
			want: "unknown type",
		},
		{
			name: "no series",
			raw:  ChartContent{Type: "bar"},
			want: "at least one series",
		},
		{
			name: "pie with two series",
			raw: ChartContent{Type: "pie", Series: []ChartSeries{
				{Values: []float64{1, 2}},
				{Values: []float64{3, 4}},
			}},
			want: "exactly one series",
		},
		{
			name: "pie with negative",
			raw:  ChartContent{Type: "pie", Series: []ChartSeries{{Values: []float64{1, -2, 3}}}},
			want: "negative",
		},
		{
			name: "bar values length mismatch",
			raw: ChartContent{
				Type:       "bar",
				Categories: []string{"a", "b", "c"},
				Series:     []ChartSeries{{Values: []float64{1, 2}}},
			},
			want: "values but",
		},
		{
			name: "scatter without points",
			raw:  ChartContent{Type: "scatter", Series: []ChartSeries{{Values: []float64{1, 2}}}},
			want: "uses points",
		},
		{
			name: "yAxis min >= max",
			raw: ChartContent{
				Type:   "bar",
				Series: []ChartSeries{{Values: []float64{1}}},
				YAxis:  ChartAxis{Min: ptr(10), Max: ptr(5)},
			},
			want: "yAxis min",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateChartContent("e1", mustJSON(t, tc.raw))
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected error containing %q, got %q", tc.want, err.Error())
			}
		})
	}
}

func TestValidateCharts_WalksContainersAndTables(t *testing.T) {
	bad := mustJSON(t, ChartContent{Type: "bar"}) // no series

	containerChild := Element{ID: "c1", Type: "chart", Content: bad}
	containerEl := Element{
		ID:   "ctn",
		Type: "container",
		Content: mustJSON(t, ContainerContent{
			Children: []Element{containerChild},
		}),
	}
	if err := ValidateCharts([]Element{containerEl}); err == nil {
		t.Fatal("expected ValidateCharts to fail on bad chart inside container")
	}

	tableEl := Element{
		ID:   "tbl",
		Type: "table",
		Content: mustJSON(t, TableContent{
			Rows: []TableRow{{
				Cells: []TableCell{{
					Mode:     "container",
					Elements: []Element{{ID: "c2", Type: "chart", Content: bad}},
				}},
			}},
		}),
	}
	if err := ValidateCharts([]Element{tableEl}); err == nil {
		t.Fatal("expected ValidateCharts to fail on bad chart inside table cell")
	}
}

func ptr(v float64) *float64 { return &v }
