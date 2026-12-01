package library

import "testing"

func TestParseMovie(t *testing.T) {
	cases := []struct {
		path  string
		title string
		year  int
	}{
		{"The Matrix (1999)/The Matrix (1999).mkv", "The Matrix", 1999},
		{"The.Matrix.1999.1080p.BluRay.x264.mkv", "The Matrix", 1999},
		{"Amélie [2001].mp4", "Amélie", 2001},
		{"Blade Runner 2049 (2017).mkv", "Blade Runner 2049", 2017},
		{"Dune (2021) {tmdb-438631}/Dune (2021) {tmdb-438631}.mkv", "Dune", 2021},
		{"Le Fabuleux Destin (2001)/movie.mkv", "Le Fabuleux Destin", 2001},
		{"Inception.MULTi.1080p.WEB-DL.mkv", "Inception", 0},
		{"Home Movie.mkv", "Home Movie", 0},
		// "French", "Multi" and "Proper" are release tags only at the end of a title.
		{"The.French.Connection.1971.mkv", "The French Connection", 1971},
		{"The French Dispatch (2021).mkv", "The French Dispatch", 2021},
		{"A.Proper.Violence.1080p.mkv", "A Proper Violence", 0},
		{"Amelie.FRENCH.2001.mkv", "Amelie", 2001},
		{"Inception.PROPER.FRENCH.mkv", "Inception", 0},
		// A year in the title: the release year is the last one.
		{"Blade.Runner.2049.2017.1080p.mkv", "Blade Runner 2049", 2017},
		{"Wonder.Woman.1984.2020.2160p.mkv", "Wonder Woman 1984", 2020},
		{"2001.A.Space.Odyssey.1968.mkv", "2001 A Space Odyssey", 1968},
	}
	for _, tc := range cases {
		got := ParseMovie(tc.path)
		if got.Title != tc.title || got.Year != tc.year {
			t.Errorf("ParseMovie(%q) = %+v, want %q (%d)", tc.path, got, tc.title, tc.year)
		}
	}
}

func TestParseEpisode(t *testing.T) {
	cases := []struct {
		path    string
		want    Episode
		wantErr bool
	}{
		{
			path: "Breaking Bad (2008)/Season 01/Breaking Bad - S01E02 - Cat's in the Bag.mkv",
			want: Episode{Series: "Breaking Bad", SeriesYear: 2008, Season: 1, Episode: 2, EndEpisode: 2, Title: "Cat's in the Bag"},
		},
		{
			path: "Mr. Robot/Saison 2/Mr. Robot - s02e05.mkv",
			want: Episode{Series: "Mr. Robot", Season: 2, Episode: 5, EndEpisode: 5},
		},
		{
			path: "The.Office.US.S03E10E11.720p.HDTV.mkv",
			want: Episode{Series: "The Office US", Season: 3, Episode: 10, EndEpisode: 11},
		},
		{
			path: "Kaamelott/Livre 1/Kaamelott 1x05 Le Fort.avi",
			want: Episode{Series: "Kaamelott", Season: 1, Episode: 5, EndEpisode: 5, Title: "Le Fort"},
		},
		{
			// Folder says season 2: it wins over the mislabelled file.
			path: "Show/Season 02/Show S01E03.mkv",
			want: Episode{Series: "Show", Season: 2, Episode: 3, EndEpisode: 3},
		},
		{
			path: "Show/Specials/Show S00E01 - Pilot.mkv",
			want: Episode{Series: "Show", Season: 0, Episode: 1, EndEpisode: 1, Title: "Pilot"},
		},
		{path: "Show/Random clip.mkv", wantErr: true},
	}
	for _, tc := range cases {
		got, ok := ParseEpisode(tc.path)
		if tc.wantErr {
			if ok {
				t.Errorf("ParseEpisode(%q) = %+v, want no match", tc.path, got)
			}
			continue
		}
		if !ok || got != tc.want {
			t.Errorf("ParseEpisode(%q)\n got  %+v (ok=%v)\n want %+v", tc.path, got, ok, tc.want)
		}
	}
}

func TestIgnore(t *testing.T) {
	for _, name := range []string{".hidden.mkv", "movie.mkv.!qB", "movie.part", "sample.mkv", "movie-sample.mkv", "movie-trailer.mp4"} {
		if !IgnoreFile(name) {
			t.Errorf("IgnoreFile(%q) = false", name)
		}
	}
	for _, name := range []string{"movie.mkv", "Sample Size (2020).mkv"} {
		if IgnoreFile(name) {
			t.Errorf("IgnoreFile(%q) = true", name)
		}
	}
	for _, name := range []string{"Extras", "featurettes", ".git", "@eaDir"} {
		if !IgnoreDir(name) {
			t.Errorf("IgnoreDir(%q) = false", name)
		}
	}
	if IgnoreDir("Season 01") {
		t.Error("IgnoreDir(Season 01) = true")
	}
	if !IsVideo("a.MKV") || IsVideo("a.srt") {
		t.Error("IsVideo wrong")
	}
}
