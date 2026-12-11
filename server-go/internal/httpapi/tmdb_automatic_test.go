package httpapi

import (
	"testing"

	"github.com/lartheca/server/server-go/internal/store"
)

func TestAutomaticTMDBRequiresUniqueTitleAndYear(t *testing.T) {
	year := 2018
	adult := false
	item := store.CatalogItem{Kind: "movie", Title: "Venom", Year: &year}
	result := automaticTMDBResult{ID: 335983, Adult: &adult, Title: "Venom", ReleaseDate: "2018-10-03", PosterPath: "/example.jpg"}
	page := automaticTMDBPage{Page: 1, TotalPages: 1, Results: []automaticTMDBResult{result}}
	if got := chooseAutomaticTMDB(item, page, "fr"); got == nil || got.ID != result.ID || got.Language != "fr" {
		t.Fatalf("valid match: %+v", got)
	}
	tests := []struct {
		name string
		edit func(*store.CatalogItem, *automaticTMDBPage)
	}{
		{"missing year", func(i *store.CatalogItem, _ *automaticTMDBPage) { i.Year = nil }},
		{"wrong year", func(_ *store.CatalogItem, p *automaticTMDBPage) { p.Results[0].ReleaseDate = "2021-10-01" }},
		{"other title", func(_ *store.CatalogItem, p *automaticTMDBPage) { p.Results[0].Title = "Venom 2" }},
		{"ambiguous", func(_ *store.CatalogItem, p *automaticTMDBPage) {
			other := p.Results[0]
			other.ID++
			p.Results = append(p.Results, other)
		}},
		{"unknown adult status", func(_ *store.CatalogItem, p *automaticTMDBPage) { p.Results[0].Adult = nil }},
		{"adult", func(_ *store.CatalogItem, p *automaticTMDBPage) { yes := true; p.Results[0].Adult = &yes }},
		{"incomplete page", func(_ *store.CatalogItem, p *automaticTMDBPage) { p.TotalPages = 2 }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			i, p := item, page
			p.Results = append([]automaticTMDBResult(nil), page.Results...)
			tc.edit(&i, &p)
			if got := chooseAutomaticTMDB(i, p, "fr"); got != nil {
				t.Fatalf("unexpected match: %+v", got)
			}
		})
	}
}

func TestAutomaticTMDBSeriesOriginalTitle(t *testing.T) {
	year, adult := 2005, false
	item := store.CatalogItem{Kind: "series", Title: "Doctor Who", Year: &year}
	page := automaticTMDBPage{Page: 1, TotalPages: 1, Results: []automaticTMDBResult{
		{ID: 57243, Adult: &adult, Name: "Dr Who", OriginalName: "Doctor Who", FirstAirDate: "2005-03-26"},
	}}
	if got := chooseAutomaticTMDB(item, page, "fr"); got == nil || got.ID != 57243 {
		t.Fatalf("original series title: %+v", got)
	}
}

func TestAutomaticTMDBScannerPunctuation(t *testing.T) {
	adult := false
	for _, tt := range []struct {
		local, title, original, date string
		year                         int
		id                           int64
	}{
		{"Avengers - Endgame", "Avengers : Endgame", "Avengers: Endgame", "2019-04-24", 2019, 299534},
		{"Venom", "Venom", "Venom", "2018-10-03", 2018, 335983},
		{"Thor - Love and Thunder", "Thor : Love and Thunder", "Thor: Love and Thunder", "2022-07-06", 2022, 616037},
	} {
		item := store.CatalogItem{Kind: "movie", Title: tt.local, Year: &tt.year}
		page := automaticTMDBPage{Page: 1, TotalPages: 1, Results: []automaticTMDBResult{
			{ID: tt.id, Adult: &adult, Title: tt.title, OriginalTitle: tt.original, ReleaseDate: tt.date},
		}}
		if got := chooseAutomaticTMDB(item, page, "fr"); got == nil || got.ID != tt.id {
			t.Errorf("%s: automatic match failed: %+v", tt.local, got)
		}
	}
}
