package goonsesh

import (
	"archive/zip"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unicode"
)

// Photo sets without a metadata file: a zip that is also there unpacked, and which video a photo
// set belongs to.

// ---- a zip and its unpacked folder ----

var photoExtensions = map[string]bool{
	".jpg": true, ".jpeg": true, ".png": true, ".webp": true, ".gif": true, ".heic": true, ".heif": true,
	".avif": true, ".bmp": true, ".tif": true, ".tiff": true, ".jxl": true,
}

// unpackedWalkLimit bounds the look into the folder beside a zip.
const unpackedWalkLimit = 20000

type unpackedAnswer struct {
	size    int64
	modTime int64
	answer  bool
}

var unpackedSeen = struct {
	mu   sync.Mutex
	zips map[string]unpackedAnswer
}{zips: map[string]unpackedAnswer{}}

// UnpackedBeside says whether a zip of photos lies beside its own unpacked folder: "105061.zip" and
// a folder "105061" in the same place that holds every picture the zip holds (by file name). Such a
// zip is the same photo set a second time, and the library takes the folder. A zip with no pictures
// in it, or with one the folder lacks, is not that.
func UnpackedBeside(zipPath string) bool {
	info, err := os.Stat(zipPath)
	if err != nil || info.IsDir() {
		return false
	}
	folder := strings.TrimSuffix(zipPath, filepath.Ext(zipPath))
	if dir, err := os.Stat(folder); err != nil || !dir.IsDir() || folder == zipPath {
		return false
	}
	unpackedSeen.mu.Lock()
	seen, ok := unpackedSeen.zips[zipPath]
	unpackedSeen.mu.Unlock()
	// The folder may change while the zip stays: only a yes is kept, and a yes is cheap to lose
	// (the zip comes into the library again with the next scan).
	if ok && seen.answer && seen.size == info.Size() && seen.modTime == info.ModTime().UnixNano() {
		return true
	}
	answer := unpackedHolds(zipPath, folder)
	unpackedSeen.mu.Lock()
	unpackedSeen.zips[zipPath] = unpackedAnswer{size: info.Size(), modTime: info.ModTime().UnixNano(), answer: answer}
	unpackedSeen.mu.Unlock()
	return answer
}

func unpackedHolds(zipPath, folder string) bool {
	reader, err := zip.OpenReader(zipPath)
	if err != nil {
		return false
	}
	defer reader.Close()
	var wanted []string
	for _, entry := range reader.File {
		name := filepath.Base(filepath.FromSlash(entry.Name))
		if entry.FileInfo().IsDir() || strings.HasPrefix(name, ".") || !photoExtensions[strings.ToLower(filepath.Ext(name))] {
			continue
		}
		wanted = append(wanted, strings.ToLower(name))
	}
	if len(wanted) == 0 {
		return false
	}
	have := map[string]bool{}
	seen := 0
	_ = filepath.WalkDir(folder, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if seen++; seen > unpackedWalkLimit {
			return filepath.SkipAll
		}
		if !entry.IsDir() {
			have[strings.ToLower(entry.Name())] = true
		}
		return nil
	})
	for _, name := range wanted {
		if !have[name] {
			return false
		}
	}
	return true
}

// ---- which video a photo set belongs to ----

// Words a photo set's name carries that say "photos", not which ones.
var photoSetWords = map[string]bool{
	"photos": true, "photo": true, "pics": true, "pictures": true, "images": true, "image": true, "gallery": true,
	"galleries": true, "set": true, "photoset": true, "photosets": true, "stills": true, "pictureset": true,
	"bilder": true, "fotos": true, "screens": true, "screenshots": true, "caps": true,
}

// Words of a file name that say how a video is stored, not which it is.
var videoFormatWords = map[string]bool{
	"480p": true, "540p": true, "720p": true, "1080p": true, "1440p": true, "2160p": true, "4320p": true,
	"480": true, "540": true, "720": true, "1080": true, "1440": true, "2160": true, "4k": true, "8k": true,
	"uhd": true, "fhd": true, "hd": true, "sd": true, "hq": true, "hevc": true, "h264": true, "h265": true,
	"x264": true, "x265": true, "av1": true, "mp4": true, "mkv": true, "wmv": true, "avi": true, "mov": true,
	"webm": true, "xxx": true, "web": true, "webrip": true, "webdl": true, "full": true, "video": true,
}

// nameWords: a name's words — lower case, split wherever it is not a letter or a digit.
func nameWords(name string) []string {
	return strings.FieldsFunc(strings.ToLower(name), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}

// without drops the words that are in a set.
func without(words []string, drop map[string]bool) []string {
	out := []string{}
	for _, word := range words {
		if !drop[word] {
			out = append(out, word)
		}
	}
	return out
}

// runIn says whether the words of short are a run of words in long, in order and unbroken.
func runIn(short, long []string) bool {
	if len(short) == 0 || len(short) > len(long) {
		return false
	}
	for start := 0; start+len(short) <= len(long); start++ {
		same := true
		for i, word := range short {
			if long[start+i] != word {
				same = false
				break
			}
		}
		if same {
			return true
		}
	}
	return false
}

// telling says whether words name something: five letters or digits at least, and not only words
// about how a video is stored or a year.
func telling(words []string) bool {
	length := 0
	for _, word := range words {
		length += len([]rune(word))
	}
	return length >= 5 && len(without(words, videoFormatWords)) > 0
}

// SameNames says whether a photo set and a video are named after the same thing: one name's words
// are an unbroken run of the other's — "105976" and "BLACKED_105976_2160P", "Pool Party photos" and
// "Pool Party", "Studio - Pool Party - 1080p" and "pool.party". The shared run has to name
// something: "1080p", "2024" or "set" alone do not.
func SameNames(setName, videoName string) bool {
	set := without(nameWords(setName), photoSetWords)
	video := without(nameWords(videoName), videoFormatWords)
	if len(set) == 0 || len(video) == 0 {
		return false
	}
	// The set's name as it stands may itself carry format words the video's has too.
	if setPlain := without(set, videoFormatWords); len(setPlain) > 0 {
		set = setPlain
	}
	short, long := set, video
	if len(short) > len(long) {
		short, long = long, short
	}
	return telling(short) && runIn(short, long)
}

// VideoForPhotoSet picks the video a photo set (a folder or a zip, by its path) belongs to, out of
// the library's video files; "" when there is none or more than one that fits as well.
//
// A set fits a video named after the same thing (SameNames). A set that is only called "photos",
// "pics" … fits the one video that lies in the folder it lies in. The nearest wins: the same
// folder before the folder above or below, before anywhere else in the library — and within one of
// these, two videos that fit are no answer unless exactly one is named just like the set.
func VideoForPhotoSet(setPath string, videos []string) string {
	setPath = filepath.Clean(setPath)
	home := filepath.Dir(setPath)
	name := filepath.Base(setPath)
	if info, err := os.Stat(setPath); err != nil || !info.IsDir() {
		name = strings.TrimSuffix(name, filepath.Ext(name))
	}
	unnamed := len(without(nameWords(name), photoSetWords)) == 0

	var beside []string // videos in the set's own folder
	tiers := make([][]string, 3)
	for _, video := range videos {
		video = filepath.Clean(video)
		dir := filepath.Dir(video)
		if dir == home {
			beside = append(beside, video)
		}
		if unnamed || !SameNames(name, strings.TrimSuffix(filepath.Base(video), filepath.Ext(video))) {
			continue
		}
		switch {
		case dir == home || dir == setPath:
			tiers[0] = append(tiers[0], video)
		case filepath.Dir(dir) == home || filepath.Dir(home) == dir:
			tiers[1] = append(tiers[1], video)
		default:
			tiers[2] = append(tiers[2], video)
		}
	}
	if unnamed {
		if len(beside) == 1 {
			return beside[0]
		}
		return ""
	}
	for _, tier := range tiers {
		if len(tier) == 1 {
			return tier[0]
		}
		if len(tier) > 1 {
			// Several fit: the one that is named exactly like the set, if there is one such.
			exact := ""
			for _, video := range tier {
				stem := without(nameWords(strings.TrimSuffix(filepath.Base(video), filepath.Ext(video))), videoFormatWords)
				if strings.Join(stem, " ") != strings.Join(without(without(nameWords(name), photoSetWords), videoFormatWords), " ") {
					continue
				}
				if exact != "" {
					return ""
				}
				exact = video
			}
			return exact
		}
	}
	return ""
}
