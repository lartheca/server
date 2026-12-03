// Package library scans media folders and keeps the catalogue in sync with
// what is on disk.
package library

import (
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// videoExtensions are the containers the scanner indexes in video libraries.
var videoExtensions = map[string]bool{
	".mkv": true, ".mp4": true, ".m4v": true, ".avi": true, ".mov": true,
	".wmv": true, ".ts": true, ".m2ts": true, ".webm": true, ".mpg": true,
	".mpeg": true, ".flv": true, ".ogv": true,
}

// IsVideo reports whether name has a known video extension.
func IsVideo(name string) bool {
	return videoExtensions[strings.ToLower(filepath.Ext(name))]
}

// ignoredDirs hold bonus material, not library items (Plex/Jellyfin conventions).
var ignoredDirs = map[string]bool{
	"extras": true, "featurettes": true, "behind the scenes": true,
	"deleted scenes": true, "interviews": true, "scenes": true, "shorts": true,
	"trailers": true, "samples": true, "sample": true, "other": true,
	"@eadir": true, "#recycle": true, "$recycle.bin": true, "lost+found": true,
}

// IgnoreDir reports whether the scanner should skip a directory entirely.
func IgnoreDir(name string) bool {
	return strings.HasPrefix(name, ".") || ignoredDirs[strings.ToLower(name)]
}

// IgnoreFile reports whether a file is hidden, incomplete or a sample.
func IgnoreFile(name string) bool {
	lower := strings.ToLower(name)
	if strings.HasPrefix(name, ".") ||
		strings.HasSuffix(lower, ".!qb") || strings.HasSuffix(lower, ".part") ||
		strings.HasSuffix(lower, ".partial") || strings.HasSuffix(lower, ".tmp") {
		return true
	}
	stem := strings.TrimSuffix(lower, filepath.Ext(lower))
	return stem == "sample" || strings.HasSuffix(stem, "-sample") ||
		strings.HasSuffix(stem, ".sample") || strings.HasSuffix(stem, "-trailer")
}

// Movie is what can be read from a movie file or folder name.
type Movie struct {
	Title string
	Year  int // 0 if unknown
}

// Episode is what can be read from a series file path.
type Episode struct {
	Series     string
	SeriesYear int
	Season     int
	Episode    int
	EndEpisode int // last episode of a multi-episode file, else = Episode
	Title      string
}

var (
	// "Title (2010)" or "Title [2010]".
	reYearParen = regexp.MustCompile(`^(.*?)[\s._-]*[(\[]((?:19|20)\d{2})[)\]]`)
	// "Title.2010.1080p…": a bare year followed by a separator or the end.
	// Greedy, so that the last year wins: "Blade.Runner.2049.2017".
	reYearBare = regexp.MustCompile(`^(.*)[\s._-]+((?:19|20)\d{2})(?:[\s._-]|$)`)
	// Trailing provider tags: "{tmdb-1234}", "[imdbid-tt…]".
	reTags = regexp.MustCompile(`\s*[{\[][a-z]+(?:id)?-[^}\]]+[}\]]`)
	// "S01E02", "s1e2", "S01E02E03", "S01E02-E03".
	reSxE = regexp.MustCompile(`(?i)\bs(\d{1,3})[\s._-]?e(\d{1,4})(?:-?e(\d{1,4}))*`)
	// "1x02".
	reNxN = regexp.MustCompile(`(?i)\b(\d{1,2})x(\d{1,3})\b`)
	// "Season 1", "Saison 01", "S01" folders.
	reSeasonDir = regexp.MustCompile(`(?i)^(?:season|saison|series|staffel|temporada)?[\s._-]*s?(\d{1,3})$`)
	// Quality and release tokens that end a title.
	reJunk = regexp.MustCompile(`(?i)[\s._-](?:2160p|1080p|1080i|720p|576p|480p|4k|uhd|hdr|bluray|blu-ray|bdrip|brrip|web-?dl|webrip|hdtv|dvdrip|remux|x26[45]|h\.?26[45]|hevc|avc|multi|vff|vfq|vostfr|truefrench|repack)\b.*$`)
	// Release tags that are also ordinary words ("The French Connection"):
	// dropped only when nothing but tags follows them.
	reTrailingWords = regexp.MustCompile(`(?i)(?:[\s._-]+(?:french|multi|proper))+[\s._-]*$`)
)

// cleanTitle turns "The.Matrix" or "The_Matrix " into "The Matrix".
func cleanTitle(s string) string {
	s = reTags.ReplaceAllString(s, "")
	// Dots and underscores are word separators unless the title has spaces
	// already ("Mr. Robot" keeps its dot).
	dotted := !strings.Contains(strings.TrimSpace(s), " ")
	// Leading space so a title that starts with a junk token ("720p.HDTV") is
	// emptied too.
	s = reJunk.ReplaceAllString(" "+s, "")
	s = reTrailingWords.ReplaceAllString(s, "")
	if dotted {
		s = strings.NewReplacer(".", " ", "_", " ").Replace(s)
	}
	s = strings.Join(strings.Fields(s), " ")
	return strings.Trim(s, " -")
}

func stem(name string) string {
	return strings.TrimSuffix(name, filepath.Ext(name))
}

// ParseMovie reads a title and year from a movie file name, falling back to
// its folder name when the file name carries no year ("Movie (2010)/movie.mkv").
func ParseMovie(relPath string) Movie {
	file := stem(filepath.Base(relPath))
	m := parseTitleYear(file)
	if m.Year != 0 {
		return m
	}
	if dir := filepath.Base(filepath.Dir(relPath)); dir != "." && dir != "/" {
		if d := parseTitleYear(dir); d.Year != 0 {
			return d
		}
	}
	return m
}

func parseTitleYear(s string) Movie {
	s = reTags.ReplaceAllString(s, "")
	for _, re := range []*regexp.Regexp{reYearParen, reYearBare} {
		if m := re.FindStringSubmatch(s); m != nil && strings.TrimSpace(m[1]) != "" {
			y, _ := strconv.Atoi(m[2])
			return Movie{Title: cleanTitle(m[1]), Year: y}
		}
	}
	return Movie{Title: cleanTitle(s)}
}

// ParseEpisode reads series, season and episode numbers from a path relative
// to the library root. The expected layout is
// "Series (Year)/Season 01/Series - S01E02 - Title.mkv", but the season
// folder is optional and "1x02" is accepted. ok is false when no episode
// number can be found.
func ParseEpisode(relPath string) (ep Episode, ok bool) {
	parts := strings.Split(filepath.ToSlash(relPath), "/")
	file := stem(parts[len(parts)-1])

	var seasonFromDir = -1
	if len(parts) >= 3 {
		if m := reSeasonDir.FindStringSubmatch(parts[len(parts)-2]); m != nil {
			seasonFromDir, _ = strconv.Atoi(m[1])
		}
	}

	var titleStart int
	if loc := reSxE.FindStringSubmatchIndex(file); loc != nil {
		ep.Season, _ = strconv.Atoi(file[loc[2]:loc[3]])
		ep.Episode, _ = strconv.Atoi(file[loc[4]:loc[5]])
		ep.EndEpisode = ep.Episode
		// Multi-episode: take the last "E" number in the match.
		all := regexp.MustCompile(`(?i)e(\d{1,4})`).FindAllStringSubmatch(file[loc[0]:loc[1]], -1)
		if n, err := strconv.Atoi(all[len(all)-1][1]); err == nil && n > ep.Episode {
			ep.EndEpisode = n
		}
		ep.Title = file[loc[1]:]
		titleStart = loc[0]
	} else if loc := reNxN.FindStringSubmatchIndex(file); loc != nil {
		ep.Season, _ = strconv.Atoi(file[loc[2]:loc[3]])
		ep.Episode, _ = strconv.Atoi(file[loc[4]:loc[5]])
		ep.EndEpisode = ep.Episode
		ep.Title = file[loc[1]:]
		titleStart = loc[0]
	} else {
		return Episode{}, false
	}
	if seasonFromDir >= 0 && ep.Season != seasonFromDir {
		// The folder wins over a mislabelled file name.
		ep.Season = seasonFromDir
	}

	// Series name: the top-level folder, else what precedes SxxEyy.
	var seriesSrc string
	if len(parts) >= 2 {
		seriesSrc = parts[0]
	} else {
		seriesSrc = file[:titleStart]
	}
	s := parseTitleYear(seriesSrc)
	ep.Series, ep.SeriesYear = s.Title, s.Year

	ep.Title = cleanTitle(strings.TrimLeft(ep.Title, " ._-"))
	return ep, ep.Series != ""
}
