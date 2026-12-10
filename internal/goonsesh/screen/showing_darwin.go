//go:build darwin && cgo

package screen

/*
#cgo CFLAGS: -x objective-c -fobjc-arc
#cgo LDFLAGS: -framework Foundation -framework CoreGraphics
#import <Foundation/Foundation.h>
#import <CoreGraphics/CoreGraphics.h>
#include <stdatomic.h>

// When the system's screen saver came on (CFAbsoluteTime), 0 while it is off. Set from the
// broadcasts macOS sends at every start and stop of a screen saver (still sent by macOS 27,
// checked 2026-12-03). They arrive through the main run loop, which the desktop app runs.
static _Atomic double gsSaverOnSince;

static void gsWatchSaver(void) {
	dispatch_async(dispatch_get_main_queue(), ^{
		NSDistributedNotificationCenter *center = NSDistributedNotificationCenter.defaultCenter;
		[center addObserverForName:@"com.apple.screensaver.didstart" object:nil queue:nil usingBlock:^(NSNotification *note) {
			atomic_store(&gsSaverOnSince, CFAbsoluteTimeGetCurrent());
		}];
		[center addObserverForName:@"com.apple.screensaver.didstop" object:nil queue:nil usingBlock:^(NSNotification *note) {
			atomic_store(&gsSaverOnSince, 0);
		}];
	});
}

// 1 while a screen saver is on a screen someone could look at.
static int gsSaverShowing(void) {
	double since = atomic_load(&gsSaverOnSince);
	if (since <= 0) return 0;
	// The display went to sleep: the screen saver may still run, nobody sees it.
	if (CGDisplayIsAsleep(CGMainDisplayID())) return 0;
	// Any key or mouse movement ends a screen saver: input after it came on means it is gone,
	// whatever broadcast was missed (a Mac waking from sleep).
	double on = CFAbsoluteTimeGetCurrent() - since;
	double idle = CGEventSourceSecondsSinceLastEventType(kCGEventSourceStateCombinedSessionState, kCGAnyInputEventType);
	if (idle + 3 < on) {
		atomic_compare_exchange_strong(&gsSaverOnSince, &since, 0);
		return 0;
	}
	return 1;
}
*/
import "C"

import "sync"

var watchSaverOnce sync.Once

func saverShowing() bool {
	watchSaverOnce.Do(func() { C.gsWatchSaver() })
	return C.gsSaverShowing() != 0
}
