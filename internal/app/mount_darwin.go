//go:build darwin && cgo

package app

/*
#cgo LDFLAGS: -framework NetFS -framework CoreFoundation
#include <stdlib.h>
#include <string.h>
#include <sys/mount.h>
#include <CoreFoundation/CoreFoundation.h>
#include <NetFS/NetFS.h>

// Pass credentials separately, never through an argument, URL or the keychain.
static int sovrelVolume(const char *address,const char *password,const char *directory){
 CFURLRef url=CFURLCreateWithBytes(NULL,(const UInt8 *)address,strlen(address),kCFStringEncodingUTF8,NULL);
 CFURLRef target=CFURLCreateFromFileSystemRepresentation(NULL,(const UInt8*)directory,strlen(directory),true);
 CFStringRef secret=CFStringCreateWithCString(NULL,password,kCFStringEncodingUTF8);
 CFMutableDictionaryRef openOptions=CFDictionaryCreateMutable(NULL,0,&kCFTypeDictionaryKeyCallBacks,&kCFTypeDictionaryValueCallBacks);
 CFMutableDictionaryRef mountOptions=CFDictionaryCreateMutable(NULL,0,&kCFTypeDictionaryKeyCallBacks,&kCFTypeDictionaryValueCallBacks);
 int flags=MNT_RDONLY|MNT_NOSUID|MNT_NODEV|MNT_NOEXEC|MNT_QUARANTINE;
 CFNumberRef mountFlags=CFNumberCreate(NULL,kCFNumberIntType,&flags);
 CFDictionarySetValue(openOptions,kNAUIOptionKey,kNAUIOptionNoUI);
 CFDictionarySetValue(openOptions,kNetFSForceNewSessionKey,kCFBooleanTrue);
 CFDictionarySetValue(openOptions,kNetFSNoUserPreferencesKey,kCFBooleanTrue);
 CFDictionarySetValue(mountOptions,kNetFSNoUserPreferencesKey,kCFBooleanTrue);
 CFDictionarySetValue(mountOptions,kNetFSSoftMountKey,kCFBooleanTrue);
 CFDictionarySetValue(mountOptions,kNetFSMountAtMountDirKey,kCFBooleanTrue);
 CFDictionarySetValue(mountOptions,kNetFSMountFlagsKey,mountFlags);
 CFArrayRef mounted=NULL;
 int result=NetFSMountURLSync(url,target,CFSTR("sovrel"),secret,openOptions,mountOptions,&mounted);
 if(mounted)CFRelease(mounted);
 CFRelease(mountFlags);CFRelease(mountOptions);CFRelease(openOptions);
 CFRelease(secret);CFRelease(target);CFRelease(url);
 return result;
}
*/
import "C"

import (
	"context"
	"crypto/subtle"
	"fmt"
	"golang.org/x/sys/unix"
	"net/http"
	"strings"
	"time"
	"unsafe"
)

const nativeMount = true

func nativeVolumeAuth(w http.ResponseWriter, r *http.Request, token string) bool {
	name, value, ok := r.BasicAuth()
	if ok && name == "sovrel" && subtle.ConstantTimeCompare([]byte(value), []byte(token)) == 1 {
		return true
	}
	w.Header().Set("WWW-Authenticate", `Basic realm="Sovrel"`)
	return false
}

func runVolume(ctx context.Context, address, token, path string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	url, secret, dir := C.CString(address), C.CString(token), C.CString(path)
	defer C.free(unsafe.Pointer(url))
	defer C.free(unsafe.Pointer(secret))
	defer C.free(unsafe.Pointer(dir))
	if code := C.sovrelVolume(url, secret, dir); code != 0 {
		return fmt.Errorf("macOS could not attach the read-only volume (NetFS %d)", code)
	}
	var initial unix.Statfs_t
	if err := unix.Statfs(path, &initial); err != nil {
		return err
	}
	if unix.ByteSliceToString(initial.Fstypename[:]) != "webdav" || unix.ByteSliceToString(initial.Mntonname[:]) != path || !strings.Contains(unix.ByteSliceToString(initial.Mntfromname[:]), strings.TrimPrefix(address, "http://")) {
		return fmt.Errorf("macOS did not mount the requested volume at %s", path)
	}
	if initial.Flags&unix.MNT_RDONLY == 0 {
		_ = unix.Unmount(path, 0)
		return fmt.Errorf("macOS did not enforce a read-only mount")
	}
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
		var status unix.Statfs_t
		if err := unix.Statfs(path, &status); err != nil {
			return err
		}
		if status.Fsid != initial.Fsid {
			return nil
		}
		if ctx.Err() != nil {
			if err := unix.Unmount(path, 0); err != nil {
				return fmt.Errorf("close open files and eject %s: %w", path, err)
			}
			return ctx.Err()
		}
	}
}
