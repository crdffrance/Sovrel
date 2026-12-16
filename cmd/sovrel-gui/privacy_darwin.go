//go:build darwin && cgo && !ci

package main

/*
#cgo CFLAGS: -x objective-c -fblocks
#cgo LDFLAGS: -framework LocalAuthentication -framework Foundation
#import <LocalAuthentication/LocalAuthentication.h>
#include <stdlib.h>
static int sovrelBiometry(const char *text){
 @autoreleasepool {
  LAContext *context=[[LAContext alloc] init];
  LAPolicy policy=LAPolicyDeviceOwnerAuthenticationWithBiometrics;
  if (![context canEvaluatePolicy:policy error:NULL]) { [context release]; return 0; }
  context.localizedFallbackTitle=@"";
  dispatch_semaphore_t done=dispatch_semaphore_create(0);
  dispatch_retain(done);
  __block BOOL ok=NO;
  [context evaluatePolicy:policy localizedReason:[NSString stringWithUTF8String:text]
    reply:^(BOOL success, NSError *error){
      ok=success && !error;
      dispatch_semaphore_signal(done);
      dispatch_release(done);
    }];
  long timeout=dispatch_semaphore_wait(done,dispatch_time(DISPATCH_TIME_NOW,60*NSEC_PER_SEC));
  [context invalidate];
  [context release];
  dispatch_release(done);
  return !timeout && ok;
 }
}
*/
import "C"
import (
	"fyne.io/fyne/v2"
	"unsafe"
)

const nativeUnlockSupported = true

func nativeUnlock(_ fyne.Window, reason string) func() bool {
	return func() bool {
		c := C.CString(reason)
		defer C.free(unsafe.Pointer(c))
		return C.sovrelBiometry(c) == 1
	}
}
