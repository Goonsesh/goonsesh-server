//go:build !goonsesh_headless && darwin

package main

/*
#cgo CFLAGS: -x objective-c
#cgo LDFLAGS: -framework Cocoa
#import <Cocoa/Cocoa.h>

static void goonseshShowInDock(int shown) {
	dispatch_async(dispatch_get_main_queue(), ^{
		if (shown) {
			[NSApp setActivationPolicy:NSApplicationActivationPolicyRegular];
			[NSApp activateIgnoringOtherApps:YES];
		} else {
			[NSApp setActivationPolicy:NSApplicationActivationPolicyAccessory];
		}
	});
}
*/
import "C"

// showInDock: while the window is open the app is in the Dock and the app switcher like any app;
// closed, it is the menu-bar app again and the server runs on in the background.
func showInDock(shown bool) {
	if shown {
		C.goonseshShowInDock(1)
	} else {
		C.goonseshShowInDock(0)
	}
}
