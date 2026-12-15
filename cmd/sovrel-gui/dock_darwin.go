//go:build darwin && cgo && !ci

package main

/*
#cgo CFLAGS: -x objective-c
#cgo LDFLAGS: -framework AppKit
#import <AppKit/AppKit.h>
#include <stdbool.h>

static bool sovrelReduceMotion(void) {
    @autoreleasepool {
        return [[NSWorkspace sharedWorkspace] accessibilityDisplayShouldReduceMotion];
    }
}

static bool sovrelSetDockIconVisible(bool visible) {
	NSApplicationActivationPolicy policy = visible ? NSApplicationActivationPolicyRegular : NSApplicationActivationPolicyAccessory;
	if ([NSThread isMainThread]) {
		return [[NSApplication sharedApplication] setActivationPolicy:policy];
	}
	__block BOOL changed;
	dispatch_sync(dispatch_get_main_queue(), ^{
		changed = [[NSApplication sharedApplication] setActivationPolicy:policy];
	});
	return changed;
}
*/
import "C"

import "errors"

func reduceMotion() bool { return bool(C.sovrelReduceMotion()) }

func setDockIconVisible(visible bool) error {
	if !C.sovrelSetDockIconVisible(C.bool(visible)) {
		return errors.New("macOS could not change the Dock icon")
	}
	return nil
}
