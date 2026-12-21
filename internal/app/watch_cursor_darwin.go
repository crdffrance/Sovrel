//go:build darwin && cgo

package app

/*
#cgo LDFLAGS: -framework CoreServices -framework CoreFoundation
#include <CoreServices/CoreServices.h>
#include <dispatch/dispatch.h>
#include <stdint.h>
#include <stdlib.h>

extern void sovrelChange(uintptr_t, char *, int);
static void sovrelEvents(ConstFSEventStreamRef stream, void *ctx, size_t count,
                         void *paths, const FSEventStreamEventFlags *flags,
                         const FSEventStreamEventId *ids) {
  char **names=(char **)paths;
  for(size_t i=0;i<count;i++){
    unsigned lost=flags[i] & (kFSEventStreamEventFlagMustScanSubDirs |
        kFSEventStreamEventFlagUserDropped | kFSEventStreamEventFlagKernelDropped |
        kFSEventStreamEventFlagEventIdsWrapped | kFSEventStreamEventFlagRootChanged |
        kFSEventStreamEventFlagUnmount | kFSEventStreamEventFlagMount);
    if (!lost && (flags[i] & kFSEventStreamEventFlagHistoryDone)) continue;
    sovrelChange((uintptr_t)ctx,names[i],lost!=0);
  }
}
static CFMutableArrayRef sovrelPaths(void) {
 return CFArrayCreateMutable(NULL,0,&kCFTypeArrayCallBacks);
}
static void sovrelFreePaths(CFMutableArrayRef paths){CFRelease(paths);}
static int sovrelAppend(CFMutableArrayRef a, char *path){
 CFStringRef s=CFStringCreateWithFileSystemRepresentation(NULL,path);
 if (!s) return 0;
 CFArrayAppendValue(a,s);
 CFRelease(s);
 return 1;
}
typedef struct {FSEventStreamRef stream; dispatch_queue_t queue;} sovrelWatch;
static sovrelWatch *sovrelOpen(CFMutableArrayRef paths,uintptr_t token,uint64_t since){
 FSEventStreamContext c={0,(void *)token,NULL,NULL,NULL};
 FSEventStreamRef s=FSEventStreamCreate(NULL,sovrelEvents,&c,paths,since,0.25,
     kFSEventStreamCreateFlagFileEvents|kFSEventStreamCreateFlagWatchRoot);
 if (!s) return NULL;
 sovrelWatch *w=calloc(1,sizeof(*w));
 if(!w){FSEventStreamRelease(s);return NULL;}
 w->queue=dispatch_queue_create("fr.crdf.sovrel.events",DISPATCH_QUEUE_SERIAL);
 w->stream=s;
 FSEventStreamSetDispatchQueue(s,w->queue);
 if(FSEventStreamStart(s))return w;
 FSEventStreamInvalidate(s);
 FSEventStreamRelease(s);
 dispatch_release(w->queue);
 free(w);
 return NULL;
}
static void sovrelDrain(void *unused){}
static void sovrelClose(sovrelWatch *w){
 FSEventStreamStop(w->stream);
 FSEventStreamInvalidate(w->stream);
 dispatch_sync_f(w->queue,NULL,sovrelDrain);
 FSEventStreamRelease(w->stream);
 dispatch_release(w->queue);
 free(w);
}
*/
import "C"

import (
	"context"
	"runtime/cgo"
	"strconv"
	"strings"
	"unsafe"
)

type appleChangeSink struct {
	ctx  context.Context
	skip func(string) bool
	out  chan struct{}
}

//export sovrelChange
func sovrelChange(token C.uintptr_t, path *C.char, lost C.int) {
	sink := cgo.Handle(token).Value().(appleChangeSink)
	if lost != 0 || path == nil {
		requestChange(sink.ctx, sink.out, "")
	} else if name := C.GoString(path); !sink.skip(name) {
		requestChange(sink.ctx, sink.out, name)
	}
}

func sourceCursor(roots []string) string {
	if len(roots) == 0 {
		return ""
	}
	return watchScope(roots) + ":" + strconv.FormatUint(uint64(C.FSEventsGetCurrentEventId()), 10)
}

func nativeWatch(ctx context.Context, roots []string, previous string, catchUp bool, skip func(string) bool, out chan struct{}, log *runLog) bool {
	since := uint64(C.FSEventsGetCurrentEventId())
	if catchUp {
		scope, id, ok := strings.Cut(previous, ":")
		value, e := strconv.ParseUint(id, 10, 64)
		if ok && scope == watchScope(roots) && e == nil && value != 0 && value <= since {
			since = value
		} else {
			requestChange(ctx, out, "")
		}
	}
	paths := C.sovrelPaths()
	if paths == nil {
		return false
	}
	defer C.sovrelFreePaths(paths)
	for _, path := range roots {
		s := C.CString(path)
		ok := C.sovrelAppend(paths, s)
		C.free(unsafe.Pointer(s))
		if ok == 0 {
			return false
		}
	}
	handle := cgo.NewHandle(appleChangeSink{ctx, skip, out})
	defer handle.Delete()
	w := C.sovrelOpen(paths, C.uintptr_t(handle), C.uint64_t(since))
	if w == nil {
		log.warn("FSEvents unavailable. Using directory monitoring.")
		return false
	}
	defer C.sovrelClose(w)
	<-ctx.Done()
	return true
}
