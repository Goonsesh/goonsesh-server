//go:build darwin
// +build darwin

package desktop

import (
	"fmt"
	"os"
	"os/exec"

	"github.com/stashapp/stash/pkg/logger"
)

func isService() bool {
	// MacOS /does/ support services, using launchd, but there is no straightforward way to check if it was used.
	return false
}

func isServerDockerized() bool {
	return false
}

// A notification through macOS itself (2026-12-09). gosx-notifier unpacked a helper app into the
// temp folder when the program loaded and ended the program (log.Fatalf) where it could not: the
// app then quit at every start without a word in its log.
func sendNotification(notificationTitle string, notificationText string) {
	if err := notificationCommand(notificationTitle, notificationText).Run(); err != nil {
		logger.Errorf("Could not send MacOS notification: %s", err.Error())
	}
}

// notificationCommand hands the words to AppleScript as arguments, never as part of the script.
func notificationCommand(title string, text string) *exec.Cmd {
	return exec.Command("osascript",
		"-e", "on run argv",
		"-e", "display notification (item 2 of argv) with title (item 1 of argv)",
		"-e", "end run",
		title, text)
}

func revealInFileManager(path string, _ os.FileInfo) error {
	if err := exec.Command(`open`, `-R`, path).Run(); err != nil {
		return fmt.Errorf("error revealing path in Finder: %w", err)
	}
	return nil
}

func isDoubleClickLaunched() bool {
	return false
}

func hideConsole() {

}
