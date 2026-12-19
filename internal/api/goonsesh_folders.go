package api

import (
	"context"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/stashapp/stash/internal/goonsesh"
	"github.com/stashapp/stash/internal/manager"
	"github.com/stashapp/stash/internal/manager/config"
)

// The library's folders, from goonsesh.com's computer page: look into them, scan one (with its
// metadata files), add one, take one out, and say whether its photos belong to the library. What can
// be LOOKED INTO is bounded — the library's own folders, the drives of this computer (/media,
// /run/media, /mnt; /Volumes on a Mac; the drive letters on Windows) and the places videos usually
// are (the home folder's Videos, Movies and Downloads) — never the whole home folder or the system: a
// page holding a session token sees no more of the machine than it needs. A folder anywhere else is
// added by its path, which the member types: that needs no looking around.

type goonseshFolder struct {
	Name      string `json:"name"`
	Path      string `json:"path"`
	InLibrary bool   `json:"inLibrary"`
	// A library folder itself (not one inside): whether its photos are in the library too, and
	// whether it is on this computer right now (a drive that is unplugged is not).
	Root      bool `json:"root,omitempty"`
	Photos    bool `json:"photos,omitempty"`
	Missing   bool `json:"missing,omitempty"`
	Videos    int  `json:"videos"`    // directly inside
	Metadata  int  `json:"metadata"`  // metadata files directly inside
	Folders   int  `json:"folders"`   // folders inside that are no photo set
	PhotoSets int  `json:"photoSets"` // photo folders and zips named by its metadata files
	Images    int  `json:"images"`    // pictures directly inside
}

var goonseshImageExtensions = map[string]bool{".jpg": true, ".jpeg": true, ".png": true, ".webp": true, ".gif": true}

// goonseshLibraryRoots are the library's folders as Stash has them.
func goonseshLibraryRoots() []string {
	return config.GetInstance().GetStashPaths().Paths()
}

// goonseshInside: path is root or lies in it. Windows and the Mac do not tell "Videos" from "videos".
func goonseshInside(path, root string) bool {
	root = filepath.Clean(root)
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		path, root = strings.ToLower(path), strings.ToLower(root)
	}
	if path == root {
		return true
	}
	if !strings.HasSuffix(root, string(filepath.Separator)) {
		root += string(filepath.Separator) // "D:\" already ends in one
	}
	return strings.HasPrefix(path, root)
}

// goonseshLibraryFolder: the path, cleaned, when it is a library folder or lies in one.
func goonseshLibraryFolder(path string) (string, bool) {
	path = filepath.Clean(strings.TrimSpace(path))
	if !filepath.IsAbs(path) {
		return "", false
	}
	for _, root := range goonseshLibraryRoots() {
		if goonseshInside(path, root) {
			if info, err := os.Stat(path); err == nil && info.IsDir() {
				return path, true
			}
		}
	}
	return "", false
}

// goonseshDrives: the drives plugged into this computer.
func goonseshDrives() []string {
	var bases []string
	name := ""
	switch runtime.GOOS {
	case "darwin":
		bases = []string{"/Volumes"}
	case "windows":
		return goonseshDriveLetters()
	default:
		name = os.Getenv("USER")
		if u, err := user.Current(); err == nil && u.Username != "" {
			name = u.Username
		}
		bases = []string{"/mnt", "/media"}
		if name != "" {
			bases = append(bases, filepath.Join("/media", name), filepath.Join("/run/media", name))
		}
	}
	var out []string
	for _, base := range bases {
		entries, err := os.ReadDir(base)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			full := filepath.Join(base, entry.Name())
			if strings.HasPrefix(entry.Name(), ".") {
				continue
			}
			// The Mac's own disk shows in /Volumes as a link to "/".
			if target, err := filepath.EvalSymlinks(full); err == nil && target == "/" {
				continue
			}
			info, err := os.Stat(full)
			if err != nil || !info.IsDir() {
				continue
			}
			// /media/<user> is a folder of drives, not one.
			if base == "/media" && name != "" && entry.Name() == name {
				continue
			}
			out = append(out, full)
		}
	}
	return out
}

// goonseshDriveLetters: Windows' drives other than the one Windows itself is on — a second disk, a
// USB drive, a network share mapped to a letter.
func goonseshDriveLetters() []string {
	system := strings.ToUpper(filepath.VolumeName(os.Getenv("SystemRoot")))
	if system == "" {
		system = "C:"
	}
	var out []string
	for letter := 'A'; letter <= 'Z'; letter++ {
		drive := string(letter) + ":"
		if drive == system {
			continue
		}
		if info, err := os.Stat(drive + `\`); err == nil && info.IsDir() {
			out = append(out, drive+`\`)
		}
	}
	return out
}

// goonseshPlaces: where videos usually are on the computer's own disk — the home folder's Videos
// (Windows, Linux), Movies (Mac) and Downloads — those that exist.
func goonseshPlaces() []string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return nil
	}
	var out []string
	for _, name := range []string{"Videos", "Movies", "Downloads"} {
		full := filepath.Join(home, name)
		if info, err := os.Stat(full); err == nil && info.IsDir() {
			out = append(out, full)
		}
	}
	return out
}

// goonseshFolderName: a folder's name for a list — "D:" for a drive, not "\".
func goonseshFolderName(path string) string {
	if volume := filepath.VolumeName(path); volume != "" && len(strings.Trim(strings.TrimPrefix(path, volume), `\/`)) == 0 {
		return volume
	}
	return filepath.Base(path)
}

// goonseshAddable: a folder the member typed, cleaned, when it can become a library folder: a
// folder that is there, not a whole system disk ("/", the home folder's own drive) and not this
// server's own data.
func goonseshAddable(path string) (string, bool) {
	path = filepath.Clean(strings.TrimSpace(path))
	if path == "" || !filepath.IsAbs(path) {
		return "", false
	}
	info, err := os.Stat(path)
	if err != nil || !info.IsDir() {
		return "", false
	}
	if goonseshInside(path, config.GoonseshDataDir()) || goonseshInside(config.GoonseshDataDir(), path) {
		return "", false
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" && goonseshInside(home, path) {
		return "", false // the home folder or a folder it lies in: everything the member has
	}
	if filepath.Dir(path) == path && runtime.GOOS != "windows" {
		return "", false // "/"
	}
	return path, true
}

// goonseshBrowsable: the path, cleaned, when it may be looked into — and whether it is in the library.
func goonseshBrowsable(path string) (string, bool, bool) {
	if p, ok := goonseshLibraryFolder(path); ok {
		return p, true, true
	}
	path = filepath.Clean(strings.TrimSpace(path))
	for _, drive := range append(goonseshDrives(), goonseshPlaces()...) {
		if goonseshInside(path, drive) {
			if info, err := os.Stat(path); err == nil && info.IsDir() {
				return path, false, true
			}
		}
	}
	return "", false, false
}

func goonseshFolderInfo(path string, inLibrary bool) goonseshFolder {
	folder := goonseshFolder{Name: goonseshFolderName(path), Path: path, InLibrary: inLibrary}
	entries, err := os.ReadDir(path)
	if err != nil {
		return folder
	}
	var jsonNames []string
	all := make([]string, 0, len(entries))
	for _, e := range entries {
		all = append(all, e.Name())
	}
	sets := map[string]bool{}
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		if !e.IsDir() && goonsesh.IsMetadataName(name) {
			jsonNames = append(jsonNames, name)
		}
	}
	for _, name := range jsonNames {
		full := filepath.Join(path, name)
		if info, err := os.Stat(full); err != nil || info.Size() > 2<<20 {
			continue
		}
		raw, err := os.ReadFile(full)
		if err != nil {
			continue
		}
		if sc, ok := goonsesh.ParseSidecar(full, raw, all); ok {
			folder.Metadata++
			if sc.Photos != "" {
				sets[filepath.Base(sc.Photos)] = true
			}
		}
	}
	folder.PhotoSets = len(sets)
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") || sets[name] {
			continue
		}
		switch {
		case e.IsDir():
			folder.Folders++
		case goonsesh.IsVideoName(name):
			folder.Videos++
		case goonseshImageExtensions[strings.ToLower(filepath.Ext(name))]:
			folder.Images++
		}
	}
	return folder
}

// goonseshFolders: GET /goonsesh/api/folders — without ?path, the library's folders and the drives;
// with it, that folder and what is in it (photo sets, which are part of a video, left out).
func goonseshFolders(w http.ResponseWriter, r *http.Request) {
	query := strings.TrimSpace(r.URL.Query().Get("path"))
	if query == "" {
		roots := []goonseshFolder{}
		for _, stash := range config.GetInstance().GetStashPaths() {
			if stash == nil {
				continue
			}
			root := filepath.Clean(stash.Path)
			info := goonseshFolderInfo(root, true)
			if _, err := os.Stat(root); err != nil {
				info = goonseshFolder{Name: goonseshFolderName(root), Path: root, InLibrary: true, Missing: true}
			}
			info.Root, info.Photos = true, !stash.ExcludeImage
			roots = append(roots, info)
		}
		offered := func(paths []string) []goonseshFolder {
			out := []goonseshFolder{}
			for _, path := range paths {
				inLibrary := false
				for _, root := range goonseshLibraryRoots() {
					if goonseshInside(path, root) {
						inLibrary = true
					}
				}
				out = append(out, goonseshFolder{Name: goonseshFolderName(path), Path: path, InLibrary: inLibrary})
			}
			return out
		}
		writeGoonseshJSON(w, http.StatusOK, map[string]any{
			"library": roots, "drives": offered(goonseshDrives()), "places": offered(goonseshPlaces()),
			// This server takes a folder by its path, takes one out and switches its photos.
			"canType": true,
		})
		return
	}
	path, inLibrary, ok := goonseshBrowsable(query)
	if !ok {
		writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "not a folder of your library or a drive"})
		return
	}
	here := goonseshFolderInfo(path, inLibrary)
	if root, _ := goonseshLibraryRoot(path); root != nil {
		here.Root, here.Photos = true, !root.ExcludeImage
	}
	sets := map[string]bool{}
	if entries, err := os.ReadDir(path); err == nil {
		all := make([]string, 0, len(entries))
		for _, e := range entries {
			all = append(all, e.Name())
		}
		for _, e := range entries {
			if e.IsDir() || !goonsesh.IsMetadataName(e.Name()) {
				continue
			}
			full := filepath.Join(path, e.Name())
			if raw, err := os.ReadFile(full); err == nil {
				if sc, ok := goonsesh.ParseSidecar(full, raw, all); ok && sc.Photos != "" {
					sets[sc.Photos] = true
				}
			}
		}
		folders := []goonseshFolder{}
		for _, e := range entries {
			full := filepath.Join(path, e.Name())
			if !e.IsDir() || strings.HasPrefix(e.Name(), ".") || strings.HasPrefix(e.Name(), "$") || sets[full] {
				continue
			}
			// A folder on a drive may be a library folder of its own.
			_, own := goonseshLibraryFolder(full)
			folders = append(folders, goonseshFolderInfo(full, inLibrary || own))
		}
		sort.Slice(folders, func(i, j int) bool { return strings.ToLower(folders[i].Name) < strings.ToLower(folders[j].Name) })
		parent := ""
		if dir := filepath.Dir(path); dir != path {
			if _, _, ok := goonseshBrowsable(dir); ok {
				parent = dir
			}
		}
		writeGoonseshJSON(w, http.StatusOK, map[string]any{"folder": here, "parent": parent, "folders": folders})
		return
	}
	writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "can't open this folder"})
}

// goonseshAddFolder: POST /goonsesh/api/folders {"path", "typed"?, "photos"?} — a folder becomes a
// library folder and is scanned (with its metadata files). One the member picked from the drives and
// places, or — typed — any folder by its path (goonseshAddable). Videos only unless photos is set:
// without it photos come in as the photo sets of metadata files.
func goonseshAddFolder(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Path   string `json:"path"`
		Typed  bool   `json:"typed"`
		Photos bool   `json:"photos"`
	}
	if err := readGoonseshBody(r, &in); err != nil {
		writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
		return
	}
	path, inLibrary, ok := goonseshBrowsable(in.Path)
	if !ok && in.Typed {
		if path, ok = goonseshAddable(in.Path); !ok {
			writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{
				"error": "That folder can't be used. Type the full path of a folder that holds your videos — not your whole home folder or disk.",
			})
			return
		}
	}
	if !ok {
		writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "not a drive of this computer"})
		return
	}
	if inLibrary {
		writeGoonseshJSON(w, http.StatusOK, map[string]any{"added": false, "inLibrary": true})
		return
	}
	cfg := config.GetInstance()
	stashes := cfg.GetStashPaths()
	// A library folder inside the new one is taken over by it.
	kept := []*config.StashConfig{}
	for _, s := range stashes {
		if s != nil && !goonseshInside(filepath.Clean(s.Path), path) {
			kept = append(kept, s)
		}
	}
	kept = append(kept, &config.StashConfig{Path: path, ExcludeImage: !in.Photos})
	cfg.SetInterface(config.Stash, kept)
	if err := cfg.Write(); err != nil {
		writeGoonseshJSON(w, http.StatusInternalServerError, map[string]string{"error": "couldn't save the library folders"})
		return
	}
	goonseshBoard.startPipeline(manager.GetInstance(), path)
	writeGoonseshJSON(w, http.StatusOK, map[string]any{"added": true, "path": path})
}

// goonseshLibraryRoot: the library folder that is exactly this path, and the others.
func goonseshLibraryRoot(path string) (found *config.StashConfig, others []*config.StashConfig) {
	path = filepath.Clean(strings.TrimSpace(path))
	for _, s := range config.GetInstance().GetStashPaths() {
		if s == nil {
			continue
		}
		root := filepath.Clean(s.Path)
		if found == nil && goonseshInside(path, root) && goonseshInside(root, path) {
			found = s
			continue
		}
		others = append(others, s)
	}
	return found, others
}

// goonseshRemoveFolder: POST /goonsesh/api/folders/delete {"path"} — a folder leaves the library.
// Its videos are forgotten by the library (their tags and history with them); the files stay on the
// disk untouched. A folder that is not there right now — an unplugged drive — is forgotten the same
// way, which is the one way to drop a drive that is gone for good.
func goonseshRemoveFolder(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Path string `json:"path"`
	}
	if err := readGoonseshBody(r, &in); err != nil {
		writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
		return
	}
	found, others := goonseshLibraryRoot(in.Path)
	if found == nil {
		writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "not a folder of your library"})
		return
	}
	cfg := config.GetInstance()
	if others == nil {
		others = []*config.StashConfig{}
	}
	cfg.SetInterface(config.Stash, others)
	if err := cfg.Write(); err != nil {
		writeGoonseshJSON(w, http.StatusInternalServerError, map[string]string{"error": "couldn't save the library folders"})
		return
	}
	// What was in it is no longer in any library folder: the clean-up forgets exactly that.
	removed := filepath.Clean(found.Path)
	mgr := manager.GetInstance()
	go func() {
		// A scan that runs may be in this very folder: it ends first, and starts again for the
		// folders that are left.
		goonseshBoard.mu.Lock()
		scanning := goonseshBoard.running
		goonseshBoard.mu.Unlock()
		if scanning {
			stopGoonseshLibraryWork(context.Background(), mgr)
		}
		goonseshBoard.runStep(mgr, "clean", "Taking "+goonseshFolderName(removed)+" out of your library", func() (int, error) {
			return mgr.Clean(context.Background(), manager.CleanMetadataInput{Paths: []string{removed}}), nil
		})
		// Their smaller copies go with them (goonsesh_lowres.go).
		goonseshLowRes.kick()
		if scanning && len(others) > 0 {
			goonseshBoard.startPipeline(mgr)
		}
	}()
	writeGoonseshJSON(w, http.StatusOK, map[string]any{"removed": true, "path": removed})
}

// goonseshWithPhotos: the library's folders with one of them switched, each in its old place. The
// folder is found by its path: every read of the folders hands out new values, so two of them are
// never the same pointer (compared that way, the switch saved what was there before and sprang back).
func goonseshWithPhotos(folders []*config.StashConfig, path string, photos bool) []*config.StashConfig {
	path = filepath.Clean(path)
	all := []*config.StashConfig{}
	for _, s := range folders {
		if s == nil {
			continue
		}
		if filepath.Clean(s.Path) == path {
			s = &config.StashConfig{Path: s.Path, ExcludeVideo: s.ExcludeVideo, ExcludeImage: !photos}
		}
		all = append(all, s)
	}
	return all
}

// goonseshFolderSettings: POST /goonsesh/api/folders/settings {"path", "photos"} — whether a
// library folder's photos belong to the library (its picture folders and zips become albums). On:
// the folder is scanned for them. Off: the albums it has stay until the folder is scanned again.
func goonseshFolderSettings(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Path   string `json:"path"`
		Photos *bool  `json:"photos"`
	}
	if err := readGoonseshBody(r, &in); err != nil || in.Photos == nil {
		writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
		return
	}
	found, _ := goonseshLibraryRoot(in.Path)
	if found == nil {
		writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "not a folder of your library"})
		return
	}
	cfg := config.GetInstance()
	cfg.SetInterface(config.Stash, goonseshWithPhotos(cfg.GetStashPaths(), found.Path, *in.Photos))
	if *in.Photos {
		// What the switch says it does: a folder of pictures becomes a gallery (Stash's default
		// leaves such pictures loose, and My Library shows galleries).
		cfg.SetInterface(config.CreateGalleriesFromFolders, true)
	}
	if err := cfg.Write(); err != nil {
		writeGoonseshJSON(w, http.StatusInternalServerError, map[string]string{"error": "couldn't save the library folders"})
		return
	}
	if *in.Photos {
		goonseshBoard.startPipeline(manager.GetInstance(), filepath.Clean(found.Path))
	}
	writeGoonseshJSON(w, http.StatusOK, map[string]any{"path": filepath.Clean(found.Path), "photos": *in.Photos})
}
