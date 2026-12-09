package goonsesh

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// "Share tags with the community": switched in this app, per computer, and no
// longer on goonsesh.com's computer page. The member's choice is kept beside the settings and goes to
// goonsesh with every heartbeat (functions/main.py home_server_heartbeat, shareTags); goonsesh then
// keeps or forgets what this computer sent. Never chosen here (an install from before 0.2.17): nothing
// is said and goonsesh's record stands.
const shareTagsFile = "goonsesh-share-tags"

func (a *Agent) shareTagsPath() string {
	dir := a.DataDir()
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, shareTagsFile)
}

// ShareTagsChoice: the member's choice in this app, and whether there is one.
func (a *Agent) ShareTagsChoice() (on bool, chosen bool) {
	path := a.shareTagsPath()
	if path == "" {
		return false, false
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return false, false
	}
	switch strings.TrimSpace(string(raw)) {
	case "on":
		return true, true
	case "off":
		return false, true
	}
	return false, false
}

// SetShareTags keeps the member's choice and tells goonsesh at once.
func (a *Agent) SetShareTags(on bool) error {
	path := a.shareTagsPath()
	if path == "" {
		return errors.New("no data folder")
	}
	value := "off\n"
	if on {
		value = "on\n"
	}
	if err := writeFileAtomic(path, []byte(value)); err != nil {
		return err
	}
	a.mu.Lock()
	if !on {
		a.fingerprints = false // not one more hash before goonsesh has heard it
	}
	a.mu.Unlock()
	a.BeatNow()
	return nil
}

// SharesTags: the member's "Share tags" switch in this app, for this computer. Never chosen (an
// install from before 0.2.17): on, as goonsesh's record is.
func (a *Agent) SharesTags() bool {
	if on, chosen := a.ShareTagsChoice(); chosen {
		return on
	}
	return true
}

// FingerprintsOffered: recognising videos is open to this member (a beta), as of the latest
// heartbeat. False before the first, and from a goonsesh that does not say.
func (a *Agent) FingerprintsOffered() bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.state != nil && a.fpOffered
}
