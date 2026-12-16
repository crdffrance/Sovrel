//go:build darwin && cgo && !ci

// Package testpasteboard drives the native file service with a private pasteboard.
// Only the desktop integration test imports it.
package testpasteboard

/*
#cgo CFLAGS: -x objective-c
#cgo LDFLAGS: -framework AppKit
#import <AppKit/AppKit.h>
@protocol SovrelRestoreProvider
- (void)sovrelRestore:(NSPasteboard *)board userData:(NSString *)data error:(NSString **)error;
@end
static int finderActive(void) {
    @autoreleasepool {
        return [[[NSWorkspace sharedWorkspace] frontmostApplication].bundleIdentifier isEqualToString:@"com.apple.finder"];
    }
}
static int requestFile(const char *file, int multiple) {
    @autoreleasepool {
        id<SovrelRestoreProvider> provider = [NSApp servicesProvider];
        if (!provider) return -1;
        NSURL *url = [NSURL fileURLWithPath:[NSString stringWithUTF8String:file] isDirectory:NO];
        NSPasteboard *board = [NSPasteboard pasteboardWithUniqueName];
        NSArray *items = multiple ? @[url, [url URLByAppendingPathExtension:@"second"]] : @[url];
        BOOL wrote = [board writeObjects:items];
        NSString *error = nil;
        if (wrote) [provider sovrelRestore:board userData:nil error:&error];
        [board releaseGlobally];
        if (!wrote) return -2;
        return error ? 0 : 1;
    }
}
*/
import "C"
import "unsafe"

func FinderActive() bool { return C.finderActive() != 0 }

func Request(name string, multiple bool) int {
	path := C.CString(name)
	defer C.free(unsafe.Pointer(path))
	var many C.int
	if multiple {
		many = 1
	}
	return int(C.requestFile(path, many))
}
