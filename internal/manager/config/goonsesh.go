package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// Goonsesh Server keeps its OWN data folder and port. It never reads a Stash install's config by
// accident (Stash looks in ~/.stash), never writes into it, and both can run on the same machine at
// the same time. Bringing an existing Stash library over is an explicit step in the setup screen
// (internal/goonsesh/stashimport.go), which copies the database rather than sharing it.
const (
	goonseshPortDefault = 9977
	goonseshConfigName  = "config.yml"
)

// GoonseshDataDir is where config, database, cache and generated files live by default:
// ~/Library/Application Support/Goonsesh Server, %AppData%\Goonsesh Server, ~/.config/goonsesh-server.
// GOONSESH_DATA_DIR overrides it (Docker, tests).
func GoonseshDataDir() string {
	if dir := os.Getenv("GOONSESH_DATA_DIR"); dir != "" {
		return dir
	}
	base, err := os.UserConfigDir()
	if err != nil || base == "" {
		base = homeDir
	}
	name := "Goonsesh Server"
	if runtime.GOOS == "linux" {
		name = "goonsesh-server"
	}
	return filepath.Join(base, name)
}

// GoonseshLogFile is where the server writes its log unless the config names another file: an app
// started from the Finder or the Start menu has no terminal to print to.
func GoonseshLogFile() string {
	return filepath.Join(GoonseshDataDir(), "goonsesh-server.log")
}

// GoonseshUsePort makes this run listen on another port than the config's (which something else
// has taken), without writing it down: the next start tries the configured one again.
func (i *Config) GoonseshUsePort(port int) {
	i.Lock()
	defer i.Unlock()
	_ = i.overrides.Set(Port, port)
}

// GoonseshDefaultConfigFile is the config file a fresh install is set up into.
func GoonseshDefaultConfigFile() string {
	return filepath.Join(GoonseshDataDir(), goonseshConfigName)
}

// GoonseshScanOptions reads Stash's saved task choices, including explicit
// false values. The UI saves partial objects. Older installs used defaults.*.
// A scan follows the generate task where it has no choice of its own. The other
// way round only what a scan was told to make counts: Stash's Tasks page begins
// with nearly every scan option off and saves the whole set with the first
// switch, so "off" there would end the previews its generate task still shows as on.
func (i *Config) GoonseshScanOptions() (scan, generate ScanMetadataOptions) {
	i.RLock()
	defer i.RUnlock()
	// A legacy task is a typed struct immediately after saving it, and
	// a map with lower-case YAML keys after a restart.
	task := func(legacy, key string) map[string]bool {
		values := map[string]bool{}
		for _, path := range []string{legacy, UI + ".taskDefaults." + key} {
			value := i.forKey(path).Get(path)
			if value == nil {
				continue
			}
			fields, ok := value.(map[string]any)
			if !ok {
				raw, err := json.Marshal(value)
				if err != nil || json.Unmarshal(raw, &fields) != nil {
					continue
				}
			}
			for k, v := range fields {
				if flag, ok := v.(bool); ok {
					values[strings.ToLower(k)] = flag
				}
			}
		}
		return values
	}
	scans := task(DefaultScanSettings, "scan")
	generates := task(DefaultGenerateSettings, "generate")
	pair := func(scanKey, genKey string, fallback bool) (bool, bool) {
		a, hasScan := scans[strings.ToLower(scanKey)]
		b, hasGen := generates[strings.ToLower(genKey)]
		if !hasScan && !hasGen {
			return fallback, fallback
		}
		if !hasScan {
			a = b
		}
		if !hasGen {
			b = a || fallback
		}
		return a, b
	}
	scan.ScanGenerateCovers, generate.ScanGenerateCovers = pair("scanGenerateCovers", "covers", true)
	scan.ScanGeneratePreviews, generate.ScanGeneratePreviews = pair("scanGeneratePreviews", "previews", true)
	scan.ScanGenerateSprites, generate.ScanGenerateSprites = pair("scanGenerateSprites", "sprites", true)
	scan.ScanGeneratePhashes, generate.ScanGeneratePhashes = pair("scanGeneratePhashes", "phashes", true)
	scan.ScanGenerateImagePreviews, generate.ScanGenerateImagePreviews = pair("scanGenerateImagePreviews", "imagePreviews", false)
	scan.ScanGenerateImagePhashes, generate.ScanGenerateImagePhashes = pair("scanGenerateImagePhashes", "imagePhashes", false)
	scan.ScanGenerateClipPreviews, generate.ScanGenerateClipPreviews = pair("scanGenerateClipPreviews", "clipPreviews", false)
	v := i.forKey(WriteImageThumbnails)
	if !v.Exists(WriteImageThumbnails) || v.Bool(WriteImageThumbnails) {
		scan.ScanGenerateThumbnails, generate.ScanGenerateThumbnails = pair("scanGenerateThumbnails", "imageThumbnails", true)
	}
	return
}
