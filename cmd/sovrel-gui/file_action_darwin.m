//go:build darwin && cgo && !ci

#import <AppKit/AppKit.h>
extern void sovrelRequestFile(char *path);

@interface SovrelFileService : NSObject
@end

@implementation SovrelFileService
- (void)sovrelRestore:(NSPasteboard *)board userData:(NSString *)data error:(NSString **)error {
    NSArray *urls = [board readObjectsForClasses:@[[NSURL class]]
        options:@{NSPasteboardURLReadingFileURLsOnlyKey: @YES}];
    if (urls.count != 1) {
        if (error) *error = @"Select a single file.";
        return;
    }
    NSURL *url = urls.firstObject;
    if (url.isFileURL) sovrelRequestFile((char *)url.fileSystemRepresentation);
}
@end

void sovrelRegisterService(void) {
    dispatch_async(dispatch_get_main_queue(), ^{
        static SovrelFileService *service;
        if (!service) service = [SovrelFileService new];
        [NSApp setServicesProvider:service];
    });
}
