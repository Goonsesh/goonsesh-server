package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/stashapp/stash/internal/goonsesh"
	"github.com/stashapp/stash/internal/goonsesh/screen"
	"github.com/stashapp/stash/internal/manager"
	"github.com/stashapp/stash/internal/manager/config"
	"github.com/stashapp/stash/pkg/file"
	"github.com/stashapp/stash/pkg/logger"
	"github.com/stashapp/stash/pkg/models"
	"github.com/stashapp/stash/pkg/txn"
)

// Photos on this computer's screen (2026-11-30): the library's photos as the desktop
// background, changing every few minutes, and in the system's own screen saver, changing every
// minute. Which photos is a filter like My Library's (performers, studios, tags; landscape and at
// least Full HD unless the member says otherwise), and they may come from another of the member's
// computers: a Mac without a library of its own shows the photos of the PC that has one.
//
// Set in the app's window and on goonsesh.com's computer page alike: both talk to this server,
// which keeps the one copy of the settings (goonsesh-screen.json) and does the work. What each
// system is told lives in internal/goonsesh/screen.
//
// A beta at first: goonsesh says in each heartbeat whether the member has it (desktop_screen).

const (
	goonseshScreenSettingsFile = "goonsesh-screen.json"
	goonseshScreenStateFile    = "goonsesh-screen-state.json"

	// How many photos the screen saver's folder keeps, and how often one of them is swapped for
	// another. While the screen saver is on the screen, one new photo comes for every one it shows,
	// so a run never shows a photo twice (40 swapped every 3 minutes went round again after 8
	// minutes at 12 seconds a photo, 2026-12-03). The rest of the time a slow swap keeps the folder
	// fresh for the next run, without reading photos all day for nobody.
	goonseshSaverPhotos         = 40
	goonseshSaverSwapEvery      = 3 * time.Minute
	goonseshSaverStreamMinEvery = 5 * time.Second
	// Windows keeps a screen saver running after the display turned off: after this long a run
	// falls back to the slow swap.
	goonseshSaverStreamFor  = time.Hour
	goonseshScreenTick      = 15 * time.Second
	goonseshScreenFillBatch = 4

	goonseshPeerPhotoTimeout = 90 * time.Second
)

// goonseshScreenSettings is what the member chose. The zero value is "nothing on the screen".
type goonseshScreenSettings struct {
	Wallpaper             bool `json:"wallpaper"`
	PerScreen             bool `json:"perScreen"`
	WallpaperEveryMinutes int  `json:"wallpaperEveryMinutes"`
	Saver                 bool `json:"saver"`
	SaverEverySeconds     int  `json:"saverEverySeconds"`
	// Windows only: after how many idle minutes the system starts it (macOS: System Settings).
	SaverIdleMinutes int `json:"saverIdleMinutes"`
	// "" this computer's library, or the server id of another of the member's computers, and that
	// computer's name when it was chosen (said before goonsesh has listed it after a start).
	Source     string               `json:"source"`
	SourceName string               `json:"sourceName,omitempty"`
	Photos     goonseshScreenPhotos `json:"photos"`
	// 2: the screen saver changes every 8 seconds unless chosen (it was every minute).
	Version int `json:"version"`
}

type goonseshScreenPhotos struct {
	Performers []goonseshRef `json:"performers"`
	Studios    []goonseshRef `json:"studios"`
	Tags       []goonseshRef `json:"tags"`
	// "landscape" (also ""), "portrait" or "any".
	Orientation string `json:"orientation"`
	// The short side at least, as the library filter's rungs: "360" … "2160", "1080" (also ""), or "any".
	Quality string `json:"quality"`
	// "random" (also ""): single photos at random; "galleries": a gallery at random, its photos in
	// order (goonsesh_screen_order.go).
	Order string `json:"order,omitempty"`
}

func (s goonseshScreenSettings) normalized() goonseshScreenSettings {
	clamp := func(v, lo, hi, def int) int {
		if v == 0 {
			return def
		}
		return min(max(v, lo), hi)
	}
	s.WallpaperEveryMinutes = clamp(s.WallpaperEveryMinutes, 1, 1440, 15)
	// A fast slideshow (2026-12-01): every 8 seconds unless chosen; settings from before kept the old
	// default of a minute, which goes to the new one once.
	if s.Version < 2 && s.SaverEverySeconds == 60 {
		s.SaverEverySeconds = 8
	}
	s.Version = 2
	s.SaverEverySeconds = clamp(s.SaverEverySeconds, 3, 3600, 8)
	s.SaverIdleMinutes = clamp(s.SaverIdleMinutes, 1, 120, 5)
	switch s.Photos.Orientation {
	case "landscape", "portrait", "any":
	default:
		s.Photos.Orientation = "landscape"
	}
	if s.Photos.Order != goonseshScreenOrderGalleries {
		s.Photos.Order = "random"
	}
	switch s.Photos.Quality {
	case "360", "480", "720", "1080", "1440", "2160", "any":
	default:
		s.Photos.Quality = "1080"
	}
	cleanRefs := func(refs []goonseshRef) []goonseshRef {
		out := []goonseshRef{}
		seen := map[int]bool{}
		for _, ref := range refs {
			if ref.ID > 0 && !seen[ref.ID] && len(out) < 50 {
				seen[ref.ID] = true
				ref.Name = strings.TrimSpace(ref.Name)
				out = append(out, ref)
			}
		}
		return out
	}
	s.Photos.Performers = cleanRefs(s.Photos.Performers)
	s.Photos.Studios = cleanRefs(s.Photos.Studios)
	s.Photos.Tags = cleanRefs(s.Photos.Tags)
	s.Source = strings.TrimSpace(s.Source)
	return s
}

// query is the filter as the library's photo routes read it: the same names as the album filter.
func (p goonseshScreenPhotos) query() url.Values {
	q := url.Values{}
	ids := func(refs []goonseshRef) string {
		parts := make([]string, 0, len(refs))
		for _, ref := range refs {
			parts = append(parts, strconv.Itoa(ref.ID))
		}
		return strings.Join(parts, ",")
	}
	if len(p.Performers) > 0 {
		q.Set("performer", ids(p.Performers))
	}
	if len(p.Studios) > 0 {
		q.Set("studio", ids(p.Studios))
	}
	if len(p.Tags) > 0 {
		q.Set("tag", ids(p.Tags))
	}
	q.Set("orientation", p.Orientation)
	q.Set("quality", p.Quality)
	if p.Order == goonseshScreenOrderGalleries {
		q.Set("order", goonseshScreenOrderGalleries)
	}
	return q
}

// goonseshScreenImageFilter turns that filter into the library's: photos credited themselves, or in
// an album that is, itself or through its video (credits are usually on the album or its video: a
// set of pictures is credited once).
func goonseshScreenImageFilter(q url.Values) *models.ImageFilterType {
	base := func() *models.ImageFilterType {
		f := &models.ImageFilterType{}
		switch q.Get("orientation") {
		case "portrait":
			f.Orientation = &models.OrientationCriterionInput{Value: []models.OrientationEnum{models.OrientationPortrait}}
		case "any":
		default:
			f.Orientation = &models.OrientationCriterionInput{Value: []models.OrientationEnum{models.OrientationLandscape}}
		}
		quality := q.Get("quality")
		if quality == "" {
			quality = "1080"
		}
		if rung, _ := strconv.Atoi(quality); goonseshQualityFloor[rung] != "" {
			f.Resolution = &models.ResolutionCriterionInput{Value: goonseshQualityFloor[rung], Modifier: models.CriterionModifierGreaterThan}
		}
		return f
	}
	performers, studios, tags := goonseshIDs(q["performer"]), goonseshIDs(q["studio"]), goonseshIDs(q["tag"])
	if len(performers)+len(studios)+len(tags) == 0 {
		return base()
	}
	own, inAlbum := base(), base()
	if len(performers) > 0 {
		own.Performers = &models.MultiCriterionInput{Value: performers, Modifier: models.CriterionModifierIncludes}
	}
	if len(studios) > 0 {
		own.Studios = goonseshStudios(studios)
	}
	if len(tags) > 0 {
		own.Tags = &models.HierarchicalMultiCriterionInput{Value: tags, Modifier: models.CriterionModifierIncludes}
	}
	// The album's names, or its video's (goonseshAlbumNamed).
	albums := &models.GalleryFilterType{}
	goonseshAlbumNamed(albums, performers, studios, tags)
	inAlbum.GalleriesFilter = albums
	own.Or = inAlbum
	return own
}

// ---- picking: every photo once before any comes again ----

type goonseshPhotoBag struct {
	count int
	order []int32
	next  int
}

// goonseshPhotoBags shuffles per filter: the wallpaper, the screen saver and another computer asking
// with the same filter share one, so they do not show the same photo twice running.
var goonseshPhotoBags = struct {
	sync.Mutex
	bags map[string]*goonseshPhotoBag
}{bags: map[string]*goonseshPhotoBag{}}

// goonseshNextIndex is the next position among count photos for this filter.
func goonseshNextIndex(key string, count int) int {
	goonseshPhotoBags.Lock()
	defer goonseshPhotoBags.Unlock()
	bag := goonseshPhotoBags.bags[key]
	if bag == nil || bag.count != count || bag.next >= len(bag.order) {
		bag = &goonseshPhotoBag{count: count, order: make([]int32, count)}
		for i := range bag.order {
			bag.order[i] = int32(i)
		}
		rand.Shuffle(len(bag.order), func(i, j int) { bag.order[i], bag.order[j] = bag.order[j], bag.order[i] })
		if len(goonseshPhotoBags.bags) > 32 {
			goonseshPhotoBags.bags = map[string]*goonseshPhotoBag{}
		}
		goonseshPhotoBags.bags[key] = bag
	}
	index := int(bag.order[bag.next])
	bag.next++
	return index
}

var errGoonseshNoPhotos = errors.New("no photos match")

// goonseshCountScreenPhotos counts this library's photos for a filter.
func goonseshCountScreenPhotos(ctx context.Context, repo models.Repository, q url.Values) (int, error) {
	var count int
	err := txn.WithReadTxn(ctx, repo.TxnManager, func(ctx context.Context) error {
		var err error
		count, err = repo.Image.QueryCount(ctx, goonseshScreenImageFilter(q), nil)
		return err
	})
	return count, err
}

// goonseshPickScreenPhoto reads the next photo of this library for a filter, ready for a screen of
// size. Clips (a video file shown as an image) and unreadable files are skipped.
func goonseshPickScreenPhoto(ctx context.Context, repo models.Repository, q url.Values, size screen.Size) ([]byte, int, error) {
	if q.Get("order") == goonseshScreenOrderGalleries {
		return goonseshPickGalleryPhoto(ctx, repo, q, size)
	}
	count, err := goonseshCountScreenPhotos(ctx, repo, q)
	if err != nil {
		return nil, 0, err
	}
	if count == 0 {
		return nil, 0, errGoonseshNoPhotos
	}
	key := q.Encode()
	var lastErr error
	for attempt := 0; attempt < 6 && attempt < count; attempt++ {
		index := goonseshNextIndex(key, count)
		var img *models.Image
		err := txn.WithReadTxn(ctx, repo.TxnManager, func(ctx context.Context) error {
			page, perPage, sortBy, dir := index+1, 1, "id", models.SortDirectionEnumAsc
			result, err := repo.Image.Query(ctx, models.ImageQueryOptions{
				QueryOptions: models.QueryOptions{FindFilter: &models.FindFilterType{Page: &page, PerPage: &perPage, Sort: &sortBy, Direction: &dir}},
				ImageFilter:  goonseshScreenImageFilter(q),
			})
			if err != nil {
				return err
			}
			images, err := result.Resolve(ctx)
			if err != nil || len(images) == 0 {
				return err
			}
			img = images[0]
			return img.LoadPrimaryFile(ctx, repo.File)
		})
		if err != nil {
			lastErr = err
			continue
		}
		if img == nil {
			continue
		}
		photo, ok := img.Files.Primary().(*models.ImageFile)
		if !ok || photo == nil {
			continue // a clip
		}
		data, err := goonseshReadPhoto(photo)
		if err != nil {
			lastErr = err
			continue
		}
		out, err := screen.Prepare(strings.NewReader(string(data)), size)
		if err != nil {
			lastErr = fmt.Errorf("%s: %w", photo.Basename, err)
			continue
		}
		return out, img.ID, nil
	}
	if lastErr == nil {
		lastErr = errGoonseshNoPhotos
	}
	return nil, 0, lastErr
}

// goonseshReadPhoto reads a photo's bytes, from a zip too, up to a sane size.
func goonseshReadPhoto(photo *models.ImageFile) ([]byte, error) {
	const limit = 80 << 20
	rc, err := photo.Base().Open(&file.OsFS{})
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	data, err := io.ReadAll(io.LimitReader(rc, limit+1))
	if err != nil {
		return nil, err
	}
	if len(data) > limit {
		return nil, errors.New("too large")
	}
	return data, nil
}

// ---- another computer's library ----

var goonseshPeerClient = &http.Client{
	Timeout: goonseshPeerPhotoTimeout,
	Transport: &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		// An address of the home network does not answer away from home: give up on it quickly.
		DialContext:           (&net.Dialer{Timeout: 4 * time.Second}).DialContext,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: goonseshPeerPhotoTimeout,
		IdleConnTimeout:       30 * time.Second,
	},
}

var goonseshPeerAddress = struct {
	sync.Mutex
	good    map[string]string    // server id → the address that answered last
	checked map[string]time.Time // "server id address" → when that address said it is that server
}{good: map[string]string{}, checked: map[string]time.Time{}}

// goonseshPeerGet asks another computer of the member, trying the address that answered last first.
func goonseshPeerGet(ctx context.Context, peer goonsesh.Peer, path string) ([]byte, int, error) {
	data, status, _, err := goonseshPeerGetFull(ctx, peer, path)
	return data, status, err
}

func goonseshPeerGetFull(ctx context.Context, peer goonsesh.Peer, path string) ([]byte, int, http.Header, error) {
	goonseshPeerAddress.Lock()
	good := goonseshPeerAddress.good[peer.ServerID]
	goonseshPeerAddress.Unlock()
	urls := append([]string{}, peer.URLs...)
	sort.SliceStable(urls, func(i, j int) bool { return urls[i] == good && urls[j] != good })
	if len(urls) == 0 {
		return nil, 0, nil, errors.New("its address is not known yet")
	}
	var lastErr error
	for _, base := range urls {
		// The token goes only to that computer: a home address on another network (a hotel's
		// 192.168.0.2) is somebody else, who must not collect a token to use through the relay.
		if err := goonseshPeerIsAt(ctx, peer.ServerID, base); err != nil {
			lastErr = err
			continue
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil)
		if err != nil {
			lastErr = err
			continue
		}
		req.Header.Set("Authorization", "Bearer "+peer.Token)
		resp, err := goonseshPeerClient.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
		resp.Body.Close()
		if err != nil {
			lastErr = err
			continue
		}
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusNotFound || resp.StatusCode >= 500 {
			// Not that computer at this address (another home network), or not now.
			lastErr = fmt.Errorf("%s answered %d", base, resp.StatusCode)
			continue
		}
		goonseshPeerAddress.Lock()
		goonseshPeerAddress.good[peer.ServerID] = base
		goonseshPeerAddress.Unlock()
		return data, resp.StatusCode, resp.Header, nil
	}
	return nil, 0, nil, lastErr
}

// goonseshPeerIsAt asks an address which server answers there (/goonsesh/identity, as the browser
// does), before a token is sent to it. A confirmed address is asked again after a minute: a laptop
// changes networks.
func goonseshPeerIsAt(ctx context.Context, serverID, base string) error {
	key := serverID + " " + base
	goonseshPeerAddress.Lock()
	at, ok := goonseshPeerAddress.checked[key]
	goonseshPeerAddress.Unlock()
	if ok && time.Since(at) < time.Minute {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+goonseshPrefix+"/identity", nil)
	if err != nil {
		return err
	}
	resp, err := goonseshPeerClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var identity struct {
		ServerID string `json:"serverId"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&identity) != nil ||
		identity.ServerID == "" || identity.ServerID != serverID {
		return fmt.Errorf("%s is not that computer", base)
	}
	goonseshPeerAddress.Lock()
	goonseshPeerAddress.checked[key] = time.Now()
	goonseshPeerAddress.Unlock()
	return nil
}

// ---- the runner ----

type goonseshScreenState struct {
	// The background before this app first changed it, put back when the member turns it off.
	Original *screen.Saved `json:"original,omitempty"`
	// This app's photo is the background now (so turning off, or the next start, puts it back).
	WallpaperOurs bool `json:"wallpaperOurs"`
	// The screen saver was installed by this app.
	SaverInstalled bool `json:"saverInstalled"`
}

type goonseshScreenRunner struct {
	mu       sync.Mutex
	agent    *goonsesh.Agent
	mgr      *manager.Manager
	dataDir  string // the settings, beside the server's other ones
	saverDir string // the data folder the native screen saver looks in
	settings goonseshScreenSettings
	state    goonseshScreenState
	wake     chan struct{}
	started  bool
	// The background is due now (turned on, other photos chosen, "next").
	wallpaperMu       sync.Mutex
	wallpaperStopping bool
	wallpaperDue      bool
	wallpaperAt       time.Time
	wallpaperErr      string
	wallpaperFiles    []string
	wallpaperLayout   []screen.Display
	saverSetUp        string // the settings the saver was installed with ("" not yet)
	saverErr          string
	saverSwapAt       time.Time
	saverAllIn        bool          // fewer photos match than the folder holds, and all of them are in it
	saverOnSince      time.Time     // the screen saver came on the screen (zero while it is not)
	saverStream       time.Duration // a photo is swapped this often because it is on the screen (0: slow)
	peersUntil        time.Time     // the settings were looked at: the other computers are wanted a while
	scrubbed          bool          // leftovers looked for once since this start (scrubLeftovers)
}

var goonseshScreen = &goonseshScreenRunner{wake: make(chan struct{}, 1)}

func (s *goonseshScreenRunner) settingsPath() string {
	return filepath.Join(s.dataDir, goonseshScreenSettingsFile)
}

func (s *goonseshScreenRunner) statePath() string {
	return filepath.Join(s.dataDir, goonseshScreenStateFile)
}

// startGoonseshScreen loads the settings and starts the loop (desktop app only: without a screen it
// waits quietly and the settings say why).
func startGoonseshScreen(agent *goonsesh.Agent, mgr *manager.Manager) {
	s := goonseshScreen
	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return
	}
	s.started = true
	s.agent, s.mgr = agent, mgr
	s.dataDir, s.saverDir = agent.DataDir(), config.GoonseshDataDir()
	if raw, err := os.ReadFile(s.settingsPath()); err == nil {
		_ = json.Unmarshal(raw, &s.settings)
	}
	s.settings = s.settings.normalized()
	if raw, err := os.ReadFile(s.statePath()); err == nil {
		_ = json.Unmarshal(raw, &s.state)
	}
	s.wallpaperDue = true
	s.mu.Unlock()

	goonsesh.AttachLibraryHooks(goonseshOwnLibrary, s.wantPeers)
	go s.run()
}

// goonseshOwnLibrary: whether this computer keeps a library of its own (folders to scan). One set up
// to use another computer's has none, and My Library on goonsesh.com then shows that one.
func goonseshOwnLibrary() bool {
	cfg := config.GetInstance()
	if cfg.IsNewSystem() {
		return true
	}
	return len(cfg.GetStashPaths().Paths()) > 0
}

func (s *goonseshScreenRunner) wantPeers() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.settings.Source != "" || time.Now().Before(s.peersUntil) || config.GetInstance().IsNewSystem()
}

// lookingAtPeers: the member opened the settings (or the setup's library step): know the other
// computers for the next quarter hour, and ask for them now if none are known.
func (s *goonseshScreenRunner) lookingAtPeers() {
	s.mu.Lock()
	s.peersUntil = time.Now().Add(15 * time.Minute)
	agent := s.agent
	s.mu.Unlock()
	if agent != nil && len(agent.Peers()) == 0 {
		agent.BeatNow()
	}
}

func (s *goonseshScreenRunner) kick() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *goonseshScreenRunner) saveLocked() error {
	raw, err := json.MarshalIndent(s.settings, "", "  ")
	if err != nil {
		return err
	}
	return screen.WriteFileAtomic(s.settingsPath(), raw)
}

func (s *goonseshScreenRunner) saveStateLocked() {
	if raw, err := json.MarshalIndent(s.state, "", "  "); err == nil {
		if err := screen.WriteFileAtomic(s.statePath(), raw); err != nil {
			logger.Warnf("[goonsesh] screen: could not save its state: %v", err)
		}
	}
}

func (s *goonseshScreenRunner) run() {
	for {
		s.step(context.Background())
		s.mu.Lock()
		wait := goonseshScreenTick
		if s.saverStream > 0 {
			wait = min(wait, s.saverStream/2)
		}
		s.mu.Unlock()
		select {
		case <-s.wake:
		case <-time.After(wait):
		}
	}
}

// allowed: the member has it, and there is a screen.
func (s *goonseshScreenRunner) allowed() bool {
	return s.agent != nil && s.agent.ScreenAllowed() && !config.GetInstance().IsNewSystem()
}

// decided: goonsesh has said yes or no since this start (allowed is false until then).
func (s *goonseshScreenRunner) decided() bool {
	return s.agent != nil && s.agent.ScreenDecided()
}

func (s *goonseshScreenRunner) step(ctx context.Context) {
	defer func() {
		if r := recover(); r != nil {
			logger.Errorf("[goonsesh] screen: %v", r)
		}
	}()
	s.mu.Lock()
	settings := s.settings
	s.mu.Unlock()
	support := screen.Supported()
	size, hasScreen := screen.MainSize()
	allowed := s.allowed()

	// The background.
	if allowed && hasScreen && support.Wallpaper && settings.Wallpaper {
		displays := screen.WallpaperLayout(screen.Screens(), settings.PerScreen && support.PerScreen)
		s.mu.Lock()
		due := s.wallpaperDue || !slices.Equal(s.wallpaperLayout, displays) || time.Since(s.wallpaperAt) >= time.Duration(settings.WallpaperEveryMinutes)*time.Minute
		s.mu.Unlock()
		if due && len(displays) > 0 {
			s.changeWallpaper(ctx, settings, displays)
		}
	} else {
		s.putBackWallpaper()
		s.scrubLeftovers(hasScreen)
	}

	// The screen saver. It is taken away only when the member turned it off or goonsesh said no.
	// While goonsesh has not answered since this start, or the desktop app has not handed in the
	// screens yet, it stays as it is: taking it away at every start and filling its folder again
	// from nothing left it without photos whenever the library's computer was off (2026-12-03).
	switch {
	case !settings.Saver:
		s.removeSaver()
	case allowed && hasScreen && support.Saver:
		s.keepSaver(ctx, settings, size)
	case s.decided() && !allowed:
		s.removeSaver()
	}
	s.tellMenu()
}

// nextPhotoWithID picks from the local library or the selected computer.
// seq names who asks ("wallpaper", "saver"): in galleries order each keeps its own place.
func (s *goonseshScreenRunner) nextPhotoWithID(ctx context.Context, settings goonseshScreenSettings, size screen.Size, seq string) ([]byte, string, error) {
	q := settings.Photos.query()
	if q.Get("order") == goonseshScreenOrderGalleries {
		q.Set("seq", seq)
	}
	if settings.Source == "" {
		data, id, err := goonseshPickScreenPhoto(ctx, s.mgr.Repository, q, size)
		return data, strconv.Itoa(id), err
	}
	peer, ok := s.agent.Peer(settings.Source)
	if !ok {
		s.agent.BeatNow()
		return nil, "", errors.New("waiting for the other computer")
	}
	if !peer.Online {
		// Off: no address answers now; try again once goonsesh sees it back.
		return nil, "", fmt.Errorf("%s is off", goonseshPeerName(peer))
	}
	q.Set("w", strconv.Itoa(size.Width))
	q.Set("h", strconv.Itoa(size.Height))
	data, status, header, err := goonseshPeerGetFull(ctx, peer, goonseshPrefix+"/api/screen/photo?"+q.Encode())
	if err != nil {
		return nil, "", fmt.Errorf("%s did not answer", goonseshPeerName(peer))
	}
	if status == http.StatusNoContent {
		return nil, "", errGoonseshNoPhotos
	}
	if status != http.StatusOK || len(data) == 0 {
		return nil, "", fmt.Errorf("%s answered %d", goonseshPeerName(peer), status)
	}
	id := ""
	if header != nil {
		if n, err := strconv.Atoi(header.Get("X-Goonsesh-Photo")); err == nil && n > 0 {
			id = strconv.Itoa(n)
		}
	}
	return data, id, nil
}

func goonseshPeerName(peer goonsesh.Peer) string {
	if peer.Name != "" {
		return peer.Name
	}
	return "the other computer"
}

func (s *goonseshScreenRunner) wallpaperDir() string {
	return filepath.Join(s.dataDir, "wallpaper")
}

// Retry a repeat at a shuffle boundary. A small library or an older peer
// without photo IDs must still be able to fill the desktop.
func wallpaperPhotos(displays []screen.Display, pick func(screen.Size) ([]byte, string, error)) ([][]byte, error) {
	used := map[string]bool{}
	photos := make([][]byte, 0, len(displays))
	for _, display := range displays {
		for attempt := 0; ; attempt++ {
			data, id, err := pick(screen.Clamp(display.Size))
			if err != nil {
				return nil, err
			}
			if id != "" && used[id] && attempt < len(used) {
				continue
			}
			used[id] = true
			photos = append(photos, data)
			break
		}
	}
	return photos, nil
}

func (s *goonseshScreenRunner) changeWallpaper(ctx context.Context, settings goonseshScreenSettings, displays []screen.Display) {
	s.mu.Lock()
	if s.wallpaperStopping || !s.settings.Wallpaper || settings.PerScreen != s.settings.PerScreen || settings.Source != s.settings.Source || settings.Photos.query().Encode() != s.settings.Photos.query().Encode() {
		s.mu.Unlock()
		return
	}
	s.wallpaperDue = false
	s.wallpaperLayout = displays
	s.mu.Unlock()
	photos, err := wallpaperPhotos(displays, func(size screen.Size) ([]byte, string, error) {
		return s.nextPhotoWithID(ctx, settings, size, "wallpaper")
	})
	if err == nil {
		// Never delay restoring the original wallpaper for a slow remote photo.
		s.wallpaperMu.Lock()
		defer s.wallpaperMu.Unlock()
		base := filepath.Join(s.wallpaperDir(), fmt.Sprintf("wallpaper-%d", time.Now().UnixNano()))
		var paths []string
		paths, err = screen.PrepareWallpapers(base, displays, photos)
		if err == nil {
			s.mu.Lock()
			if s.wallpaperStopping || !s.settings.Wallpaper || s.wallpaperDue {
				s.mu.Unlock()
				for _, p := range paths {
					_ = os.Remove(p)
				}
				return
			}
			if !s.state.WallpaperOurs && s.state.Original == nil {
				s.state.Original = screen.CurrentWallpaper()
			}
			s.state.WallpaperOurs = true
			s.saveStateLocked()
			previous := s.wallpaperFiles
			s.mu.Unlock()
			err = screen.SetWallpapers(paths, len(displays) > 1)
			if err == nil {
				s.mu.Lock()
				s.wallpaperFiles = paths
				s.mu.Unlock()
			}
			goonseshKeepNewest(s.wallpaperDir(), "wallpaper-", 0, append(previous, paths...)...)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.wallpaperAt = time.Now()
	if err != nil {
		if s.wallpaperErr != err.Error() {
			logger.Warnf("[goonsesh] screen: background not changed: %v", err)
		}
		s.wallpaperErr = err.Error()
		// Try again in a minute, not at the next full interval.
		s.wallpaperAt = time.Now().Add(-time.Duration(settings.WallpaperEveryMinutes)*time.Minute + time.Minute)
		return
	}
	s.wallpaperErr = ""
}

// goonseshKeepNewest deletes older pictures with the prefix, keeping keep files and the named ones.
func goonseshKeepNewest(dir, prefix string, keep int, keepPaths ...string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	var names []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), prefix) {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	keepSet := map[string]bool{}
	for _, p := range keepPaths {
		keepSet[filepath.Base(p)] = true
	}
	for i, name := range names {
		if i >= len(names)-keep || keepSet[name] {
			continue
		}
		_ = os.Remove(filepath.Join(dir, name))
	}
}

// putBackWallpaper gives the member their own background back, once.
func (s *goonseshScreenRunner) putBackWallpaper() {
	s.wallpaperMu.Lock()
	defer s.wallpaperMu.Unlock()
	s.mu.Lock()
	ours, original := s.state.WallpaperOurs, s.state.Original
	s.mu.Unlock()
	if !ours {
		return
	}
	if len(screen.Screens()) == 0 {
		return // not now: no screen (yet); the next start with one does it
	}
	// What this app draws itself goes first (macOS since 0.2.13).
	screen.ClearOverlay()
	// Only while one of this app's photos is still the background: a member who chose another
	// background meanwhile keeps it.
	if screen.ShowsOneFrom(s.wallpaperDir()) {
		if err := screen.RestoreWallpaper(original); err != nil {
			logger.Warnf("[goonsesh] screen: could not put the background back: %v", err)
		}
	}
	// Whatever happened, no photo of the library stays anywhere the system keeps one: macOS keeps a
	// picture per Space and display, and its lock screen shows it (2026-12-01: a member turned it
	// off, chose his own picture, and the lock screen still showed a library photo).
	if n, err := screen.ScrubWallpaper(s.wallpaperDir()); err != nil {
		logger.Warnf("[goonsesh] screen: could not clear the photos from the system's background settings: %v", err)
	} else if n > 0 {
		logger.Infof("[goonsesh] screen: took %d leftover library photo(s) out of the background settings", n)
	}
	s.mu.Lock()
	s.state.WallpaperOurs, s.state.Original = false, nil
	s.wallpaperFiles = nil
	s.wallpaperLayout = nil
	s.saveStateLocked()
	s.mu.Unlock()
	_ = os.RemoveAll(s.wallpaperDir())
}

// scrubLeftovers looks once per start, while the background is off, for library photos the system
// still keeps (0.2.7 left them on the Spaces of a Mac it had already given the background back to).
func (s *goonseshScreenRunner) scrubLeftovers(hasScreen bool) {
	s.mu.Lock()
	done := s.scrubbed
	s.scrubbed = true
	s.mu.Unlock()
	if done || !hasScreen {
		if !hasScreen {
			s.mu.Lock()
			s.scrubbed = false // not yet: no screen to ask
			s.mu.Unlock()
		}
		return
	}
	if n, err := screen.ScrubWallpaper(s.wallpaperDir()); err != nil {
		logger.Warnf("[goonsesh] screen: could not look for leftover photos in the background settings: %v", err)
	} else if n > 0 {
		logger.Infof("[goonsesh] screen: took %d leftover library photo(s) out of the background settings", n)
	}
}

// keepSaver installs the screen saver, writes its settings and keeps its folder full and fresh.
func (s *goonseshScreenRunner) keepSaver(ctx context.Context, settings goonseshScreenSettings, size screen.Size) {
	inOrder := settings.Photos.Order == goonseshScreenOrderGalleries
	order := "shuffle"
	if inOrder {
		order = "sequence"
	}
	setup := fmt.Sprintf("%d/%d/%s", settings.SaverEverySeconds, settings.SaverIdleMinutes, order)
	s.mu.Lock()
	setUp := s.saverSetUp
	s.mu.Unlock()
	if setUp != setup {
		err := screen.InstallSaver(s.saverDir, settings.SaverIdleMinutes)
		if err == nil {
			// order "sequence": the saver shows its photos by name, oldest first (galleries in order;
			// the names start with the time they came). Savers from before read no such word.
			raw, _ := json.Marshal(map[string]any{"everySeconds": settings.SaverEverySeconds, "version": 1, "order": order})
			err = screen.WriteFileAtomic(filepath.Join(screen.SaverDir(s.saverDir), "settings.json"), raw)
		}
		s.mu.Lock()
		if err != nil {
			s.saverErr = err.Error()
			s.mu.Unlock()
			logger.Warnf("[goonsesh] screen: screen saver not installed: %v", err)
			return
		}
		s.saverSetUp, s.saverErr = setup, ""
		s.state.SaverInstalled = true
		s.saveStateLocked()
		s.mu.Unlock()
	}

	dir := screen.SaverPhotosDir(s.saverDir)
	photos := goonseshSaverPhotoNames(dir)
	showing := screen.SaverShowing()
	if chosen, ok := screen.SaverChosen(s.saverDir); showing && ok && !chosen {
		showing = false // another screen saver is on the screen (Windows says which)
	}
	now := time.Now()
	s.mu.Lock()
	switch {
	case !showing:
		s.saverOnSince = time.Time{}
	case s.saverOnSince.IsZero():
		s.saverOnSince = now
	}
	stream := goonseshSaverStreamEvery(s.saverOnSince, now, settings.SaverEverySeconds, s.saverAllIn)
	if (stream > 0) != (s.saverStream > 0) {
		if stream > 0 {
			logger.Infof("[goonsesh] screen: the screen saver is on the screen, a new photo every %s", stream)
		} else {
			logger.Infof("[goonsesh] screen: the screen saver is off the screen, photos change slowly again")
		}
	}
	s.saverStream = stream
	interval := goonseshSaverSwapEvery
	if stream > 0 {
		interval = stream
	}
	add, swapAt := goonseshSaverDue(len(photos), s.saverAllIn, s.saverSwapAt, now, interval)
	s.saverSwapAt = swapAt
	s.mu.Unlock()
	have := map[string]bool{}
	for _, name := range photos {
		have[goonseshSaverPhotoID(name)] = true
	}
	for i := 0; i < add; i++ {
		// A photo already in the folder is drawn again a couple of times before the folder counts
		// as holding every match: after a restart the shuffle starts afresh while the folder still
		// holds the last run's photos, and one such draw must not end the stream. Galleries in order
		// take the next photo as it comes: a draw again would skip one.
		var data []byte
		var id string
		var err error
		for try := 0; try < 3; try++ {
			data, id, err = s.nextPhotoWithID(ctx, settings, size, "saver")
			if inOrder || err != nil || id == "" || !have[id] {
				break
			}
		}
		if err != nil {
			s.mu.Lock()
			if errors.Is(err, errGoonseshNoPhotos) {
				s.saverErr = "no-photos"
			} else {
				s.saverErr = err.Error()
			}
			s.mu.Unlock()
			return
		}
		if id != "" && have[id] && !inOrder {
			// Every matching photo is in the folder already (fewer match than it holds): look again
			// at the next swap, in case more match by then.
			s.mu.Lock()
			s.saverAllIn = true
			s.mu.Unlock()
			break
		}
		s.mu.Lock()
		s.saverAllIn = false
		s.mu.Unlock()
		have[id] = id != ""
		if id == "" {
			id = fmt.Sprintf("x%04d", rand.IntN(10000))
		}
		name := fmt.Sprintf("photo-%d-%s.jpg", time.Now().UnixMilli(), id)
		if err := screen.WriteFileAtomic(filepath.Join(dir, name), data); err != nil {
			s.mu.Lock()
			s.saverErr = err.Error()
			s.mu.Unlock()
			return
		}
	}
	if add > 0 {
		goonseshKeepNewest(dir, "photo-", goonseshSaverPhotos)
		s.mu.Lock()
		s.saverErr = ""
		s.mu.Unlock()
	}
}

// goonseshSaverStreamEvery is how often a photo of the screen saver's folder is swapped while the
// screen saver is on the screen: as often as it shows one (at most every 5 seconds). 0: it is not
// on the screen, it has been for an hour, or every matching photo is in the folder already.
func goonseshSaverStreamEvery(onSince, now time.Time, everySeconds int, allIn bool) time.Duration {
	if onSince.IsZero() || allIn || now.Sub(onSince) >= goonseshSaverStreamFor {
		return 0
	}
	return max(time.Duration(everySeconds)*time.Second, goonseshSaverStreamMinEvery)
}

// goonseshSaverDue says how many photos the screen saver's folder gets now and where the swap
// clock then stands. A folder not full yet is filled in batches. A full one gets one photo every
// interval; a step that came late catches up a few at once, and one far behind (the first step,
// a run that just began) takes a batch and starts the clock again from now.
func goonseshSaverDue(have int, allIn bool, swapAt, now time.Time, interval time.Duration) (int, time.Time) {
	if have < goonseshSaverPhotos && !allIn {
		return min(goonseshSaverPhotos-have, goonseshScreenFillBatch), swapAt
	}
	since := now.Sub(swapAt)
	if since < interval {
		return 0, swapAt
	}
	n := int(since / interval)
	if n > goonseshScreenFillBatch {
		return goonseshScreenFillBatch, now
	}
	return n, swapAt.Add(time.Duration(n) * interval)
}

// goonseshSaverPhotoID is the library's photo id in a folder name (photo-<time>-<id>.jpg).
func goonseshSaverPhotoID(name string) string {
	name = strings.TrimSuffix(name, ".jpg")
	if i := strings.LastIndex(name, "-"); i >= 0 {
		return name[i+1:]
	}
	return ""
}

func goonseshSaverPhotoNames(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var names []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "photo-") && strings.HasSuffix(e.Name(), ".jpg") {
			names = append(names, e.Name())
		}
	}
	return names
}

// removeSaver takes the screen saver away once it was turned off, with its photos.
func (s *goonseshScreenRunner) removeSaver() {
	s.mu.Lock()
	installed := s.state.SaverInstalled || s.saverSetUp != ""
	s.mu.Unlock()
	if !installed {
		return
	}
	if err := screen.RemoveSaver(s.saverDir); err != nil {
		logger.Warnf("[goonsesh] screen: could not remove the screen saver: %v", err)
	}
	_ = os.RemoveAll(screen.SaverPhotosDir(s.saverDir))
	_ = os.Remove(filepath.Join(screen.SaverDir(s.saverDir), "settings.json"))
	s.mu.Lock()
	s.saverSetUp, s.saverErr = "", ""
	s.state.SaverInstalled = false
	s.saveStateLocked()
	s.mu.Unlock()
}

// goonseshScreenShutdown puts the member's own background back when the app quits: the photos are
// this app's, and a computer without it running shows the member's own. A few seconds at most.
func goonseshScreenShutdown() {
	s := goonseshScreen
	s.mu.Lock()
	s.wallpaperStopping = true
	ours := s.state.WallpaperOurs
	s.mu.Unlock()
	if !ours {
		return
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.putBackWallpaper()
	}()
	select {
	case <-done:
	case <-time.After(4 * time.Second):
	}
}

// ---- what the settings screens see and change ----

type goonseshScreenSource struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Online  bool   `json:"online"`
	Library bool   `json:"library"`
	This    bool   `json:"this,omitempty"`
}

func (s *goonseshScreenRunner) view(ctx context.Context) map[string]any {
	s.mu.Lock()
	settings := s.settings
	out := map[string]any{
		"settings": settings,
		"wallpaper": map[string]any{
			"changedAt": goonseshTime(s.wallpaperAt),
			"error":     s.wallpaperErr,
			"on":        s.state.WallpaperOurs,
		},
		"saver": map[string]any{
			"installed": s.state.SaverInstalled,
			"error":     s.saverErr,
		},
	}
	s.mu.Unlock()
	out["allowed"] = s.allowed()
	out["support"] = screen.Supported()
	if size, ok := screen.MainSize(); ok {
		out["screen"] = size
	}
	if chosen, ok := screen.SaverChosen(s.saverDir); ok {
		out["saver"].(map[string]any)["chosen"] = chosen
	}
	out["saver"].(map[string]any)["photos"] = len(goonseshSaverPhotoNames(screen.SaverPhotosDir(s.saverDir)))

	own := goonseshOwnLibrary()
	if !own && settings.Source != "" {
		// For the computer's page: whose library this computer shows.
		out["libraryOf"] = goonseshScreenLibraryOf()
	}
	sources := []goonseshScreenSource{{ID: "", Name: s.agent.ServerName(), Online: true, Library: own, This: true}}
	for _, p := range s.agent.Peers() {
		if p.Library {
			sources = append(sources, goonseshScreenSource{ID: p.ServerID, Name: p.Name, Online: p.Online, Library: true})
		}
	}
	out["sources"] = sources

	// The count may ask the other computer: briefly, and an answer without it is calm, not an error
	// (it is off; its photos come back when it is on).
	if settings.Source != "" {
		peer, known := s.agent.Peer(settings.Source)
		out["sourceName"] = goonseshPeerName(peer)
		if !known {
			out["sourceName"] = goonseshScreenSourceName()
		}
		if !known || !peer.Online {
			out["sourceAway"] = true
			return out
		}
	}
	countCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	if count, err := s.countPhotos(countCtx, settings); err == nil {
		out["count"] = count
	} else if settings.Source != "" {
		out["sourceAway"] = true
	} else {
		out["countError"] = err.Error()
	}
	return out
}

// goonseshScreenLibraryOf names the computer whose library this one uses, when it keeps none of its
// own (the window's home screen says so instead of counting an empty library).
func goonseshScreenLibraryOf() string {
	if goonseshOwnLibrary() {
		return ""
	}
	s := goonseshScreen
	s.mu.Lock()
	source, agent := s.settings.Source, s.agent
	s.mu.Unlock()
	if source == "" || agent == nil {
		return ""
	}
	if peer, ok := agent.Peer(source); ok {
		return goonseshPeerName(peer)
	}
	return goonseshScreenSourceName()
}

// goonseshScreenSourceName is the chosen computer's name as kept with the settings.
func goonseshScreenSourceName() string {
	s := goonseshScreen
	s.mu.Lock()
	name := s.settings.SourceName
	s.mu.Unlock()
	if name == "" {
		return "the other computer"
	}
	return name
}

func (s *goonseshScreenRunner) countPhotos(ctx context.Context, settings goonseshScreenSettings) (int, error) {
	q := settings.Photos.query()
	if settings.Source == "" {
		return goonseshCountScreenPhotos(ctx, s.mgr.Repository, q)
	}
	peer, ok := s.agent.Peer(settings.Source)
	if !ok {
		return 0, errors.New("waiting for the other computer")
	}
	data, status, err := goonseshPeerGet(ctx, peer, goonseshPrefix+"/api/screen/count?"+q.Encode())
	if err != nil || status != http.StatusOK {
		return 0, fmt.Errorf("%s did not answer", goonseshPeerName(peer))
	}
	var body struct {
		Count int `json:"count"`
	}
	if err := json.Unmarshal(data, &body); err != nil {
		return 0, err
	}
	return body.Count, nil
}

// goonseshScreenInput is a change from a settings screen: only what it names changes.
type goonseshScreenInput struct {
	Wallpaper             *bool                 `json:"wallpaper"`
	PerScreen             *bool                 `json:"perScreen"`
	WallpaperEveryMinutes *int                  `json:"wallpaperEveryMinutes"`
	Saver                 *bool                 `json:"saver"`
	SaverEverySeconds     *int                  `json:"saverEverySeconds"`
	SaverIdleMinutes      *int                  `json:"saverIdleMinutes"`
	Source                *string               `json:"source"`
	Photos                *goonseshScreenPhotos `json:"photos"`
}

func (s *goonseshScreenRunner) apply(in goonseshScreenInput) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.settings
	if in.Wallpaper != nil {
		next.Wallpaper = *in.Wallpaper
	}
	if in.PerScreen != nil {
		next.PerScreen = *in.PerScreen
	}
	if in.WallpaperEveryMinutes != nil {
		next.WallpaperEveryMinutes = *in.WallpaperEveryMinutes
	}
	if in.Saver != nil {
		next.Saver = *in.Saver
	}
	if in.SaverEverySeconds != nil {
		next.SaverEverySeconds = *in.SaverEverySeconds
	}
	if in.SaverIdleMinutes != nil {
		next.SaverIdleMinutes = *in.SaverIdleMinutes
	}
	if in.Source != nil {
		next.Source, next.SourceName = *in.Source, ""
		if next.Source != "" {
			peer, ok := s.agent.Peer(next.Source)
			if !ok {
				return errors.New("That computer isn't connected to your account.")
			}
			next.SourceName = peer.Name
		}
	}
	if in.Photos != nil {
		next.Photos = *in.Photos
	}
	next = next.normalized()
	photosChanged := next.Source != s.settings.Source || next.Photos.query().Encode() != s.settings.Photos.query().Encode()
	turnedOn := next.Wallpaper && !s.settings.Wallpaper
	prev := s.settings
	s.settings = next
	if err := s.saveLocked(); err != nil {
		s.settings = prev
		return err
	}
	if photosChanged || turnedOn || next.PerScreen != prev.PerScreen {
		s.wallpaperDue = true
	}
	if photosChanged {
		// Other photos: the screen saver's folder starts again with them.
		_ = os.RemoveAll(screen.SaverPhotosDir(s.saverDir))
		s.saverAllIn = false
	}
	go s.kick()
	return nil
}

// ---- routes ----

// goonseshScreenGet: GET …/screen — the settings with what this computer can do.
func goonseshScreenGet(w http.ResponseWriter, r *http.Request) {
	goonseshScreen.lookingAtPeers()
	writeGoonseshJSON(w, http.StatusOK, goonseshScreen.view(r.Context()))
}

// goonseshScreenPost: POST …/screen — change any of them; answers the new state.
func goonseshScreenPost(w http.ResponseWriter, r *http.Request) {
	var in goonseshScreenInput
	if err := readGoonseshBody(r, &in); err != nil {
		writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
		return
	}
	if err := goonseshScreen.apply(in); err != nil {
		writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeGoonseshJSON(w, http.StatusOK, goonseshScreen.view(r.Context()))
}

// goonseshScreenNext: POST …/screen/next — another background now.
func goonseshScreenNext(w http.ResponseWriter, r *http.Request) {
	s := goonseshScreen
	s.mu.Lock()
	settings := s.settings
	s.mu.Unlock()
	displays := screen.WallpaperLayout(screen.Screens(), settings.PerScreen && screen.Supported().PerScreen)
	if !s.allowed() || len(displays) == 0 || !settings.Wallpaper {
		writeGoonseshJSON(w, http.StatusConflict, map[string]string{"error": "The background is off."})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), goonseshPeerPhotoTimeout)
	defer cancel()
	s.changeWallpaper(ctx, settings, displays)
	writeGoonseshJSON(w, http.StatusOK, s.view(r.Context()))
}

// goonseshScreenOpenSaverSettings: POST …/screen/saver/settings — the system's screen saver settings,
// on this computer (where the member picks Goonsesh, on a Mac).
func goonseshScreenOpenSaverSettings(w http.ResponseWriter, r *http.Request) {
	if err := screen.OpenSaverSettings(); err != nil {
		writeGoonseshJSON(w, http.StatusConflict, map[string]string{"error": "Couldn't open the settings."})
		return
	}
	writeGoonseshJSON(w, http.StatusOK, map[string]bool{"opened": true})
}

// goonseshScreenNames: GET …/screen/names?type=performer&q=… — names to choose photos by, from the
// library the photos come from (this one's, or the other computer's).
func goonseshScreenNames(repo models.Repository) http.HandlerFunc {
	local := goonseshNames(repo)
	return func(w http.ResponseWriter, r *http.Request) {
		s := goonseshScreen
		s.mu.Lock()
		source := s.settings.Source
		s.mu.Unlock()
		if v := r.URL.Query().Get("source"); v != "" || r.URL.Query().Has("source") {
			source = v
		}
		q := r.URL.Query()
		q.Del("source")
		// Names with albums only, most albums first: a name without photos chooses nothing.
		q.Set("of", "albums")
		q.Set("counts", "1")
		if source == "" {
			r2 := r.Clone(r.Context())
			r2.URL.RawQuery = q.Encode()
			local(w, r2)
			return
		}
		peer, ok := s.agent.Peer(source)
		if !ok {
			writeGoonseshJSON(w, http.StatusConflict, map[string]string{"error": "That computer isn't known yet."})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		data, status, err := goonseshPeerGet(ctx, peer, goonseshPrefix+"/api/names?"+q.Encode())
		if err != nil {
			writeGoonseshJSON(w, http.StatusBadGateway, map[string]string{"error": goonseshPeerName(peer) + " did not answer."})
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write(data)
	}
}

// goonseshScreenPhoto: GET /goonsesh/api/screen/photo?<filter>&w=&h= — for another computer of the
// member: the next photo of this library for its filter, made to its screen's size. 204: none match.
func goonseshScreenPhoto(repo models.Repository) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		width, _ := strconv.Atoi(q.Get("w"))
		height, _ := strconv.Atoi(q.Get("h"))
		if width <= 0 || height <= 0 {
			writeGoonseshJSON(w, http.StatusBadRequest, map[string]string{"error": "size missing"})
			return
		}
		q.Del("w")
		q.Del("h")
		data, id, err := goonseshPickScreenPhoto(r.Context(), repo, q, screen.Clamp(screen.Size{Width: width, Height: height}))
		if errors.Is(err, errGoonseshNoPhotos) {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if err != nil {
			logger.Warnf("[goonsesh] screen: photo for another computer: %v", err)
			writeGoonseshJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": "no photo"})
			return
		}
		w.Header().Set("Content-Type", "image/jpeg")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Goonsesh-Photo", strconv.Itoa(id))
		_, _ = w.Write(data)
	}
}

// goonseshScreenCount: GET /goonsesh/api/screen/count?<filter> — how many photos match.
func goonseshScreenCount(repo models.Repository) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		count, err := goonseshCountScreenPhotos(r.Context(), repo, r.URL.Query())
		if err != nil {
			writeGoonseshJSON(w, http.StatusInternalServerError, map[string]string{"error": "count failed"})
			return
		}
		writeGoonseshJSON(w, http.StatusOK, map[string]int{"count": count})
	}
}

// ---- the tray menu (cmd/goonsesh): "Library photos as background" and "Next background" ----

var goonseshScreenMenu struct {
	sync.Mutex
	update    func(shown, on bool)
	lastShown bool
	lastOn    bool
	told      bool
}

// AttachGoonseshScreenMenu is called by the desktop app with how its menu shows the background's
// state: shown only to a member who has the feature on a computer that can do it.
func AttachGoonseshScreenMenu(update func(shown, on bool)) {
	goonseshScreenMenu.Lock()
	goonseshScreenMenu.update, goonseshScreenMenu.told = update, false
	goonseshScreenMenu.Unlock()
	goonseshScreen.kick()
}

func (s *goonseshScreenRunner) tellMenu() {
	s.mu.Lock()
	on := s.settings.Wallpaper
	s.mu.Unlock()
	shown := s.allowed() && screen.Supported().Wallpaper
	goonseshScreenMenu.Lock()
	update := goonseshScreenMenu.update
	changed := !goonseshScreenMenu.told || goonseshScreenMenu.lastShown != shown || goonseshScreenMenu.lastOn != on
	goonseshScreenMenu.lastShown, goonseshScreenMenu.lastOn, goonseshScreenMenu.told = shown, on, true
	goonseshScreenMenu.Unlock()
	if update != nil && changed {
		update(shown, on)
	}
}

// GoonseshScreenSetWallpaper turns the photos as background on or off (the tray's checkbox): off is
// the quick way back to the member's own background, before sharing the screen.
func GoonseshScreenSetWallpaper(on bool) error {
	return goonseshScreen.apply(goonseshScreenInput{Wallpaper: &on})
}

// GoonseshScreenNextWallpaper shows another photo now.
func GoonseshScreenNextWallpaper() {
	s := goonseshScreen
	s.mu.Lock()
	s.wallpaperDue = true
	s.mu.Unlock()
	s.kick()
}
