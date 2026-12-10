package goonsesh

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Metadata files: a file beside a video that says what the video is — its title, date, performers,
// studio (or the site it comes from), categories, the page it was published on and its photo set (a
// folder or a zip beside it). Downloaders and media managers write them; the import reads them after
// a scan and fills the library with them (internal/api/goonsesh_sidecar.go). Three kinds are read:
//
// A plain JSON file, named like its video or naming it:
//
//	{"id": "17381", "studio": "Some Studio" (or "site": "somestudio"), "title": "…",
//	 "release_date": "2026-09-29", "description": "…",
//	 "performers": [{"name": "Jane Doe"}] or ["Jane Doe"],
//	 "categories": ["…"], "tags": ["…"], "directors": ["…"], "urls": {"public": "https://…"},
//	 "video": {"filename": "x.mp4"}, "photos": {"filename": "x" (folder) or "x.zip"},
//	 "file_base": "STUDIO_100006"}
//
// yt-dlp's "<video>.info.json" (--write-info-json): title, description, upload_date, channel or
// uploader as the studio, cast, tags and categories, webpage_url.
//
// A Kodi/Jellyfin style "<video>.nfo" (or "movie.nfo" in a folder with one video), as media managers
// and scrapers write it: title, plot, premiered, studio, director, genre, tag, actor.
//
// Paths inside a file are never trusted: the drive may hang in another computer under another
// name, so the video and photos are looked for by file name in the metadata file's own folder.

const sidecarMaxBytes = 2 << 20

var videoExtensions = map[string]bool{
	".mp4": true, ".m4v": true, ".mkv": true, ".mov": true, ".avi": true, ".wmv": true, ".webm": true,
	".mpg": true, ".mpeg": true, ".ts": true, ".flv": true, ".3gp": true,
}

// IsVideoName says whether a file name looks like a video.
func IsVideoName(name string) bool {
	return videoExtensions[strings.ToLower(filepath.Ext(name))]
}

// Sidecar is one metadata file, read.
type Sidecar struct {
	Path        string   `json:"path"` // the metadata file
	Hash        string   `json:"hash"` // of its content: an unchanged file is read once
	Code        string   `json:"code"`
	Studio      string   `json:"studio"` // the studio, else the site
	Title       string   `json:"title"`
	Date        string   `json:"date"` // YYYY-MM-DD
	Details     string   `json:"details"`
	Performers  []string `json:"performers"`
	Categories  []string `json:"categories"`
	Directors   []string `json:"directors"`
	URL         string   `json:"url"`    // where it was published
	Video       string   `json:"video"`  // the video beside it, "" while it is not there
	Photos      string   `json:"photos"` // its photo folder or zip, "" when it has none here
	VideoWanted string   `json:"-"`      // the video's name, also when it is missing
}

type sidecarJSON struct {
	ID          json.RawMessage   `json:"id"`
	Code        string            `json:"code"`
	Site        string            `json:"site"`
	Studio      json.RawMessage   `json:"studio"`
	Title       string            `json:"title"`
	ReleaseDate string            `json:"release_date"`
	Date        string            `json:"date"`
	Description string            `json:"description"`
	Details     string            `json:"details"`
	Performers  []json.RawMessage `json:"performers"`
	Categories  []json.RawMessage `json:"categories"`
	Tags        []json.RawMessage `json:"tags"`
	Directors   []json.RawMessage `json:"directors"`
	Director    string            `json:"director"`
	URLs        json.RawMessage   `json:"urls"`
	URL         string            `json:"url"`
	PublicURL   string            `json:"public_url"`
	Video       json.RawMessage   `json:"video"`
	Photos      json.RawMessage   `json:"photos"`
	FileBase    string            `json:"file_base"`

	// yt-dlp's info file.
	Type       string            `json:"_type"`
	Extractor  string            `json:"extractor"`
	WebpageURL string            `json:"webpage_url"`
	UploadDate string            `json:"upload_date"`
	Channel    json.RawMessage   `json:"channel"`
	Uploader   json.RawMessage   `json:"uploader"`
	Creator    json.RawMessage   `json:"creator"`
	Cast       []json.RawMessage `json:"cast"`
}

// A Kodi/Jellyfin .nfo: <movie>, <episodedetails> or <musicvideo> — the root's name is not looked at.
type sidecarNFO struct {
	Title         string   `xml:"title"`
	OriginalTitle string   `xml:"originaltitle"`
	Plot          string   `xml:"plot"`
	Outline       string   `xml:"outline"`
	Premiered     string   `xml:"premiered"`
	ReleaseDate   string   `xml:"releasedate"`
	Aired         string   `xml:"aired"`
	Studios       []string `xml:"studio"`
	Directors     []string `xml:"director"`
	Genres        []string `xml:"genre"`
	Tags          []string `xml:"tag"`
	Actors        []struct {
		Name string `xml:"name"`
	} `xml:"actor"`
	ID      string   `xml:"id"`
	Website string   `xml:"website"`
	URLs    []string `xml:"url"`
}

// nameOf reads "x", {"name": "x"} or {"filename": "x"}; a number as its digits.
func nameOf(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return strings.TrimSpace(text)
	}
	var number json.Number
	if json.Unmarshal(raw, &number) == nil {
		return number.String()
	}
	var object struct {
		Name     string `json:"name"`
		Filename string `json:"filename"`
		Public   string `json:"public"`
	}
	if json.Unmarshal(raw, &object) == nil {
		for _, value := range []string{object.Name, object.Filename, object.Public} {
			if value = strings.TrimSpace(value); value != "" {
				return value
			}
		}
	}
	return ""
}

func namesOf(lists ...[]json.RawMessage) []string {
	seen := map[string]bool{}
	var out []string
	for _, list := range lists {
		for _, raw := range list {
			name := strings.Join(strings.Fields(nameOf(raw)), " ")
			if key := strings.ToLower(name); name != "" && len(name) <= 200 && !seen[key] {
				seen[key] = true
				out = append(out, name)
			}
		}
	}
	return out
}

func webLink(value string) string {
	value = strings.TrimSpace(value)
	if len(value) > 2000 || !(strings.HasPrefix(value, "https://") || strings.HasPrefix(value, "http://")) {
		return ""
	}
	return value
}

// publicURL: urls.public (or urls as a list, its first), else url / public_url / webpage_url. A page
// behind a login (a "members" address) is never the one kept.
func publicURL(in sidecarJSON) string {
	if len(in.URLs) > 0 {
		var list []string
		if json.Unmarshal(in.URLs, &list) == nil {
			for _, item := range list {
				if link := webLink(item); link != "" && !strings.Contains(link, "members") {
					return link
				}
			}
		}
		if link := webLink(nameOf(in.URLs)); link != "" {
			return link
		}
	}
	for _, value := range []string{in.URL, in.PublicURL, in.WebpageURL} {
		if link := webLink(value); link != "" {
			return link
		}
	}
	return ""
}

// date keeps the day of "2026-09-29", "2026-09-29T17:30:00Z" or "20260929".
func date(values ...string) string {
	for _, value := range values {
		value = strings.TrimSpace(value)
		if len(value) >= 10 && value[4] == '-' && value[7] == '-' && digits(value[:4]+value[5:7]+value[8:10]) {
			return value[:10]
		}
		if len(value) == 8 && digits(value) {
			return value[:4] + "-" + value[4:6] + "-" + value[6:]
		}
	}
	return ""
}

func digits(value string) bool {
	for _, r := range value {
		if r < '0' || r > '9' {
			return false
		}
	}
	return value != ""
}

// IsMetadataName says whether a file name can be a metadata file: a .json or .nfo that is not hidden.
func IsMetadataName(name string) bool {
	if strings.HasPrefix(name, ".") {
		return false
	}
	ext := strings.ToLower(filepath.Ext(name))
	return ext == ".json" || ext == ".nfo"
}

// ParseSidecar reads one metadata file; ok is false for anything else (a list like an index file,
// a file of another kind, a file without a video).
func ParseSidecar(path string, raw []byte, dirEntries []string) (Sidecar, bool) {
	var (
		sc       Sidecar
		fileBase string
		photos   string
		ok       bool
	)
	if strings.EqualFold(filepath.Ext(path), ".nfo") {
		sc, ok = parseNFO(raw)
	} else {
		sc, fileBase, photos, ok = parseJSON(raw)
	}
	if !ok {
		return Sidecar{}, false
	}
	sum := sha256.Sum256(raw)
	sc.Path, sc.Hash = path, hex.EncodeToString(sum[:])

	dir := filepath.Dir(path)
	present := map[string]string{} // lower-case name → name as it is on disk
	for _, name := range dirEntries {
		present[strings.ToLower(name)] = name
	}
	find := func(name string) string {
		if name == "" {
			return ""
		}
		if actual, ok := present[strings.ToLower(name)]; ok {
			return filepath.Join(dir, actual)
		}
		return ""
	}
	sc.Video = find(sc.VideoWanted)
	if sc.Video == "" {
		if name := videoBeside(path, fileBase, dirEntries); name != "" {
			sc.Video = filepath.Join(dir, name)
			if sc.VideoWanted == "" {
				sc.VideoWanted = name
			}
		}
	}
	sc.Photos = find(photos)
	if sc.VideoWanted == "" {
		return Sidecar{}, false
	}
	return sc, true
}

// videoBeside finds the video a metadata file is about when the file does not name it (or names
// one that is not there): the same name as the metadata file ("x.json", "x.info.json", "x.nfo"
// beside "x.mp4"), its file_base with a suffix ("STUDIO_100006.json" beside
// "STUDIO_100006_1080P.mp4"), or — for "movie.nfo" — the folder's only video.
func videoBeside(path, fileBase string, dirEntries []string) string {
	base := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	stems := []string{base}
	if trimmed := strings.TrimSuffix(strings.ToLower(base), ".info"); len(trimmed) != len(base) {
		stems = append(stems, base[:len(trimmed)]) // yt-dlp: "x.info.json"
	}
	var same, based, videos []string
	for _, name := range dirEntries {
		if !IsVideoName(name) || strings.HasPrefix(name, ".") {
			continue
		}
		videos = append(videos, name)
		stem := strings.TrimSuffix(name, filepath.Ext(name))
		for _, want := range stems {
			if strings.EqualFold(stem, want) {
				same = append(same, name)
			}
		}
		if fileBase != "" && len(stem) > len(fileBase) && strings.EqualFold(stem[:len(fileBase)], fileBase) &&
			strings.ContainsRune("_-. ", rune(stem[len(fileBase)])) {
			based = append(based, name)
		}
	}
	switch {
	case len(same) > 0:
		return same[0]
	case len(based) > 0:
		return based[0]
	case strings.EqualFold(filepath.Base(path), "movie.nfo") && len(videos) == 1:
		return videos[0]
	}
	return ""
}

func baseName(name string) string {
	// A path written on another system keeps its own separators.
	name = strings.ReplaceAll(strings.TrimSpace(name), "\\", "/")
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	if name == "." || name == ".." {
		return ""
	}
	return name
}

// parseJSON reads the plain JSON format and yt-dlp's info file: the fields, the file_base and the
// photo set's name.
func parseJSON(raw []byte) (sc Sidecar, fileBase, photos string, ok bool) {
	if !strings.HasPrefix(strings.TrimSpace(string(raw)), "{") {
		return sc, "", "", false
	}
	var in sidecarJSON
	if err := json.Unmarshal(raw, &in); err != nil {
		return sc, "", "", false
	}
	// yt-dlp also writes one for a playlist or a channel: that is no video's.
	if in.Type != "" && in.Type != "video" {
		return sc, "", "", false
	}
	video := baseName(nameOf(in.Video))
	if video == "" && in.Title == "" {
		return sc, "", "", false
	}
	sc = Sidecar{
		Code:        strings.TrimSpace(in.Code),
		Studio:      nameOf(in.Studio),
		Title:       strings.Join(strings.Fields(in.Title), " "),
		Date:        date(in.ReleaseDate, in.Date, in.UploadDate),
		Details:     strings.TrimSpace(in.Description),
		Performers:  namesOf(in.Performers, in.Cast),
		Categories:  namesOf(in.Categories, in.Tags),
		Directors:   namesOf(in.Directors),
		URL:         publicURL(in),
		VideoWanted: video,
	}
	fromYtDlp := in.Extractor != "" || in.WebpageURL != ""
	// A downloader's id is the studio's own number for the scene; yt-dlp's is the hosting site's.
	if sc.Code == "" && !fromYtDlp {
		sc.Code = nameOf(in.ID)
	}
	for _, value := range []string{in.Site, nameOf(in.Channel), nameOf(in.Uploader), nameOf(in.Creator)} {
		if sc.Studio == "" {
			sc.Studio = strings.TrimSpace(value)
		}
	}
	if sc.Details == "" {
		sc.Details = strings.TrimSpace(in.Details)
	}
	if director := strings.TrimSpace(in.Director); director != "" && len(sc.Directors) == 0 {
		sc.Directors = []string{director}
	}
	return sc, strings.TrimSpace(in.FileBase), baseName(nameOf(in.Photos)), true
}

// parseNFO reads a Kodi/Jellyfin .nfo. Some tools put a link on a line after the XML; the decoder
// stops at the root's end, so that does no harm.
func parseNFO(raw []byte) (Sidecar, bool) {
	var in sidecarNFO
	decoder := xml.NewDecoder(strings.NewReader(string(raw)))
	decoder.Strict = false
	if err := decoder.Decode(&in); err != nil {
		return Sidecar{}, false
	}
	title := strings.Join(strings.Fields(in.Title), " ")
	if title == "" {
		title = strings.Join(strings.Fields(in.OriginalTitle), " ")
	}
	if title == "" {
		return Sidecar{}, false
	}
	names := func(values ...[]string) []string {
		var raws []json.RawMessage
		for _, list := range values {
			for _, value := range list {
				quoted, _ := json.Marshal(value)
				raws = append(raws, quoted)
			}
		}
		return namesOf(raws)
	}
	var actors []string
	for _, actor := range in.Actors {
		actors = append(actors, actor.Name)
	}
	sc := Sidecar{
		Code:       strings.TrimSpace(in.ID),
		Title:      title,
		Date:       date(in.Premiered, in.ReleaseDate, in.Aired),
		Details:    strings.TrimSpace(in.Plot),
		Performers: names(actors),
		Categories: names(in.Genres, in.Tags),
		Directors:  names(in.Directors),
	}
	if sc.Details == "" {
		sc.Details = strings.TrimSpace(in.Outline)
	}
	if studios := names(in.Studios); len(studios) > 0 {
		sc.Studio = studios[0]
	}
	for _, value := range append([]string{in.Website}, in.URLs...) {
		if link := webLink(value); link != "" && sc.URL == "" {
			sc.URL = link
		}
	}
	return sc, true
}

// FindSidecars reads every metadata file in the folders (and their subfolders). A folder whose name
// starts with a dot is skipped, and so are photo folders' insides (they hold pictures, not metadata).
// A video with several metadata files beside it takes the first that names it; the order within a
// folder is .json before .nfo, so a downloader's own file wins over a media manager's.
func FindSidecars(roots []string) []Sidecar {
	var out []Sidecar
	seen := map[string]bool{}
	taken := map[string]bool{} // videos that have their metadata file
	photoDirs := map[string]bool{}
	for _, root := range roots {
		_ = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				if entry != nil && entry.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			if !entry.IsDir() {
				return nil
			}
			if path != root && (strings.HasPrefix(entry.Name(), ".") || photoDirs[path]) {
				return fs.SkipDir
			}
			entries, err := os.ReadDir(path)
			if err != nil {
				return fs.SkipDir
			}
			names := make([]string, 0, len(entries))
			var files []fs.DirEntry
			for _, e := range entries {
				names = append(names, e.Name())
				if !e.IsDir() && IsMetadataName(e.Name()) {
					files = append(files, e)
				}
			}
			sort.SliceStable(files, func(i, j int) bool {
				return strings.EqualFold(filepath.Ext(files[i].Name()), ".json") && !strings.EqualFold(filepath.Ext(files[j].Name()), ".json")
			})
			for _, e := range files {
				full := filepath.Join(path, e.Name())
				if seen[full] {
					continue
				}
				info, err := e.Info()
				if err != nil || info.Size() > sidecarMaxBytes {
					continue
				}
				raw, err := os.ReadFile(full)
				if err != nil {
					continue
				}
				sc, ok := ParseSidecar(full, raw, names)
				if !ok || (sc.Video != "" && taken[sc.Video]) {
					continue
				}
				seen[full] = true
				if sc.Video != "" {
					taken[sc.Video] = true
				}
				out = append(out, sc)
				if sc.Photos != "" {
					photoDirs[sc.Photos] = true
				}
			}
			return nil
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

// PhotoSets is a set of photo folders and zips: whether a path is one or lies in one.
type PhotoSets map[string]bool

func (p PhotoSets) Contains(path string) bool {
	path = filepath.Clean(path)
	for {
		if p[path] {
			return true
		}
		parent := filepath.Dir(path)
		if parent == path {
			return false
		}
		path = parent
	}
}
