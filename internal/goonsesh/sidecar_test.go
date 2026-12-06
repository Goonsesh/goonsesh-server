package goonsesh

import (
	"os"
	"path/filepath"
	"testing"
)

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestFindSidecars(t *testing.T) {
	root := t.TempDir()
	one := filepath.Join(root, "Studio One")
	// A downloader's file: the video and photo folder by name, a path from another computer.
	write(t, filepath.Join(one, "pool_day.json"), `{"id": "15881", "site": "studioone", "title": "Pool  Day",
		"release_date": "2025-03-06", "description": "Pool day.",
		"performers": [{"name": "Jane Doe", "slug": "JaneDoe"}, {"name": "John Roe"}],
		"categories": ["Outdoor", "Pool", "outdoor"], "directors": [],
		"urls": {"public": "https://studio-one.example/scenes/pool_day.html", "members": "https://studio-one.example/members/x"},
		"video": {"filename": "pool_day.mp4", "path": "/Volumes/Other/One/pool_day.mp4"},
		"photos": {"filename": "pool_day", "type": "folder"}}`)
	write(t, filepath.Join(one, "pool_day.mp4"), "v")
	write(t, filepath.Join(one, "pool_day", "1.jpg"), "p")
	write(t, filepath.Join(one, "pool_day", "stray.json"), `{"title": "inside a photo folder", "video": "x.mp4"}`)
	// An index file is a list: not a video's.
	write(t, filepath.Join(one, "_index.json"), `[{"id": "1", "video": "pool_day.mp4"}]`)
	// The video's name differs from the metadata file's; a zip for the photos; a numeric id.
	two := filepath.Join(root, "Studio Two")
	write(t, filepath.Join(two, "TWO_100006.json"), `{"id": 100006, "site": "studiotwo", "title": "Real Model",
		"release_date": "2014-04-14T17:30:00.000Z", "performers": ["Mary Major"], "categories": ["indoor"],
		"directors": ["Richard Miles"], "urls": {"public": "https://studio-two.example/videos/real-model"},
		"file_base": "TWO_100006", "photos": {"filename": "100006-MARY-MAJOR.zip"},
		"video": {"filename": "TWO_100006_2160P.mp4"}}`)
	write(t, filepath.Join(two, "TWO_100006_1080P.mp4"), "v")
	write(t, filepath.Join(two, "100006-MARY-MAJOR.zip"), "z")
	// Its video is not there yet.
	write(t, filepath.Join(two, "TWO_100083.json"), `{"id": "100083", "title": "Later", "video": {"filename": "TWO_100083_1080P.mp4"}}`)
	// Hidden folders are not read.
	write(t, filepath.Join(root, ".trash", "x.json"), `{"title": "gone", "video": "x.mp4"}`)

	found := FindSidecars([]string{root})
	if len(found) != 3 {
		t.Fatalf("found %d metadata files, want 3: %+v", len(found), found)
	}
	byCode := map[string]Sidecar{}
	for _, sc := range found {
		byCode[sc.Code] = sc
	}
	pool := byCode["15881"]
	if pool.Video != filepath.Join(one, "pool_day.mp4") || pool.Photos != filepath.Join(one, "pool_day") {
		t.Errorf("pool files: %q %q", pool.Video, pool.Photos)
	}
	if pool.Title != "Pool Day" || pool.Date != "2025-03-06" || pool.Studio != "studioone" || pool.Details != "Pool day." {
		t.Errorf("pool fields: %+v", pool)
	}
	if pool.URL != "https://studio-one.example/scenes/pool_day.html" {
		t.Errorf("pool link: %q", pool.URL)
	}
	if len(pool.Performers) != 2 || pool.Performers[0] != "Jane Doe" {
		t.Errorf("pool performers: %v", pool.Performers)
	}
	if len(pool.Categories) != 2 { // "outdoor" twice is once
		t.Errorf("pool categories: %v", pool.Categories)
	}
	model := byCode["100006"]
	if model.Video != filepath.Join(two, "TWO_100006_1080P.mp4") || model.Photos != filepath.Join(two, "100006-MARY-MAJOR.zip") {
		t.Errorf("model files: %q %q", model.Video, model.Photos)
	}
	if model.Date != "2014-04-14" || len(model.Directors) != 1 {
		t.Errorf("model fields: %+v", model)
	}
	later := byCode["100083"]
	if later.Video != "" || later.VideoWanted != "TWO_100083_1080P.mp4" {
		t.Errorf("missing video: %+v", later)
	}

	sets := PhotoSets{pool.Photos: true, model.Photos: true}
	if !sets.Contains(filepath.Join(one, "pool_day", "1.jpg")) || !sets.Contains(model.Photos) || sets.Contains(pool.Video) {
		t.Error("photo sets")
	}
}

// yt-dlp's --write-info-json: "<video>.info.json" beside the video, dates without dashes, the
// channel as the studio, the hosting site's id is not a studio code. A playlist's file is no video's.
func TestFindSidecarsYtDlp(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "Clip [abc123].info.json"), `{"id": "abc123", "_type": "video", "extractor": "generic",
		"title": "A Clip", "description": "Words.", "upload_date": "20240131", "channel": "Some Channel",
		"uploader": "someone", "cast": ["Jane Doe", "John Roe"], "tags": ["one", "two"], "categories": ["Two", "three"],
		"webpage_url": "https://tube.example/watch?v=abc123", "ext": "mkv"}`)
	write(t, filepath.Join(root, "Clip [abc123].mkv"), "v")
	write(t, filepath.Join(root, "Some Channel.info.json"), `{"id": "chan", "_type": "playlist", "title": "Some Channel"}`)
	write(t, filepath.Join(root, "Some Channel.mp4"), "v")

	found := FindSidecars([]string{root})
	if len(found) != 1 {
		t.Fatalf("found %d metadata files, want 1: %+v", len(found), found)
	}
	clip := found[0]
	if clip.Video != filepath.Join(root, "Clip [abc123].mkv") {
		t.Errorf("video: %q", clip.Video)
	}
	if clip.Title != "A Clip" || clip.Date != "2024-01-31" || clip.Studio != "Some Channel" || clip.Code != "" {
		t.Errorf("fields: %+v", clip)
	}
	if len(clip.Performers) != 2 || len(clip.Categories) != 3 || clip.URL != "https://tube.example/watch?v=abc123" {
		t.Errorf("names and link: %+v", clip)
	}
}

// A Kodi/Jellyfin .nfo beside its video, and "movie.nfo" in a folder with one video. A plain JSON
// file beside the same video wins. A show's nfo has no video.
// A channel (or uploader, or creator) written as an object names the studio too; it used to make the
// whole file unreadable, so a video lost its title, performers and tags with it.
func TestParseJSONChannelAsObject(t *testing.T) {
	for _, field := range []string{"channel", "uploader", "creator"} {
		sc, _, _, ok := parseJSON([]byte(`{"title": "A Clip", "` + field + `": {"name": "Some Studio", "slug": "some"},
			"performers": [{"name": "Jane Doe"}], "tags": ["Outdoor"]}`))
		if !ok {
			t.Fatalf("%s as an object: the file was not read", field)
		}
		if sc.Studio != "Some Studio" || sc.Title != "A Clip" || len(sc.Performers) != 1 || len(sc.Categories) != 1 {
			t.Errorf("%s as an object: %+v", field, sc)
		}
	}
	// A plain string still is one, and one that is empty leaves the next field the word.
	sc, _, _, ok := parseJSON([]byte(`{"title": "A Clip", "channel": {"slug": "x"}, "uploader": "Uploader"}`))
	if !ok || sc.Studio != "Uploader" {
		t.Errorf("a channel without a name: ok=%v %+v", ok, sc)
	}
}

func TestFindSidecarsNFO(t *testing.T) {
	root := t.TempDir()
	nfo := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<movie>
  <title>The  Title</title>
  <plot>What happens.</plot>
  <premiered>2023-07-09</premiered>
  <studio>Some Studio</studio>
  <director>Richard Miles</director>
  <genre>Drama</genre><genre>Outdoor</genre>
  <tag>drama</tag>
  <actor><name>Jane Doe</name><role>Herself</role></actor>
  <actor><name>John Roe</name></actor>
  <uniqueid type="studio">SS-001</uniqueid>
</movie>
https://some-studio.example/ss-001`
	write(t, filepath.Join(root, "The Title (2023).nfo"), nfo)
	write(t, filepath.Join(root, "The Title (2023).mp4"), "v")
	write(t, filepath.Join(root, "Alone", "movie.nfo"), `<movie><originaltitle>Alone</originaltitle><releasedate>2020-01-02</releasedate><website>https://some-studio.example/alone</website></movie>`)
	write(t, filepath.Join(root, "Alone", "alone-1080p.mkv"), "v")
	write(t, filepath.Join(root, "Both", "x.json"), `{"title": "From the downloader"}`)
	write(t, filepath.Join(root, "Both", "x.nfo"), `<movie><title>From the manager</title></movie>`)
	write(t, filepath.Join(root, "Both", "x.mp4"), "v")
	write(t, filepath.Join(root, "Show", "tvshow.nfo"), `<tvshow><title>A Show</title></tvshow>`)
	write(t, filepath.Join(root, "Show", "s01e01.mp4"), "v")
	write(t, filepath.Join(root, "Show", "notes.nfo"), `release notes, no xml`)

	byTitle := map[string]Sidecar{}
	for _, sc := range FindSidecars([]string{root}) {
		byTitle[sc.Title] = sc
	}
	if len(byTitle) != 3 {
		t.Fatalf("found %d metadata files, want 3: %+v", len(byTitle), byTitle)
	}
	title := byTitle["The Title"]
	if title.Video != filepath.Join(root, "The Title (2023).mp4") || title.Date != "2023-07-09" || title.Studio != "Some Studio" ||
		title.Details != "What happens." {
		t.Errorf("nfo fields: %+v", title)
	}
	if len(title.Performers) != 2 || len(title.Categories) != 2 || len(title.Directors) != 1 {
		t.Errorf("nfo names: %+v", title)
	}
	alone := byTitle["Alone"]
	if alone.Video != filepath.Join(root, "Alone", "alone-1080p.mkv") || alone.Date != "2020-01-02" ||
		alone.URL != "https://some-studio.example/alone" {
		t.Errorf("movie.nfo: %+v", alone)
	}
	if _, ok := byTitle["From the downloader"]; !ok {
		t.Errorf("the JSON file should win over the nfo: %+v", byTitle)
	}
}

func TestSidecarDates(t *testing.T) {
	for in, want := range map[string]string{
		"2026-09-29": "2026-09-29", "2026-09-29T17:30:00Z": "2026-09-29", "20260929": "2026-09-29",
		"": "", "2026": "", "29.09.2026": "", "abcd-ef-gh": "",
	} {
		if got := date(in); got != want {
			t.Errorf("date(%q) = %q, want %q", in, got, want)
		}
	}
}
