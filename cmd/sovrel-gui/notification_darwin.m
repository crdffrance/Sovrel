//go:build darwin && cgo && !ci

#import <AppKit/AppKit.h>
#import <UserNotifications/UserNotifications.h>
#include <stdbool.h>

#pragma clang diagnostic push
#pragma clang diagnostic ignored "-Wdeprecated-declarations"

@interface SovrelNotificationDelegate : NSObject <UNUserNotificationCenterDelegate, NSUserNotificationCenterDelegate>
@end

@implementation SovrelNotificationDelegate
- (void)userNotificationCenter:(UNUserNotificationCenter *)center
       willPresentNotification:(UNNotification *)notification
         withCompletionHandler:(void (^)(UNNotificationPresentationOptions))completionHandler {
    completionHandler(UNNotificationPresentationOptionBanner | UNNotificationPresentationOptionList);
}

- (BOOL)userNotificationCenter:(NSUserNotificationCenter *)center
       shouldPresentNotification:(NSUserNotification *)notification {
    return YES;
}
@end

static SovrelNotificationDelegate *sovrelNotificationDelegate;

static void deliverBundleNotification(NSString *title, NSString *body) {
    dispatch_async(dispatch_get_main_queue(), ^{
        NSUserNotificationCenter *center = NSUserNotificationCenter.defaultUserNotificationCenter;
        center.delegate = sovrelNotificationDelegate;
        NSUserNotification *notice = [NSUserNotification new];
        notice.identifier = NSUUID.UUID.UUIDString;
        notice.title = title;
        notice.informativeText = body;
        notice.hasActionButton = NO;
        [center deliverNotification:notice];
        [notice release];
    });
}

#pragma clang diagnostic pop

bool sovrelSendNotification(const char *cTitle, const char *cBody) {
    @autoreleasepool {
        if (NSBundle.mainBundle.bundleIdentifier.length == 0) {
            return false;
        }
        NSString *title = [NSString stringWithUTF8String:cTitle];
        NSString *body = [NSString stringWithUTF8String:cBody];
        dispatch_async(dispatch_get_main_queue(), ^{
            if (sovrelNotificationDelegate == nil) {
                sovrelNotificationDelegate = [SovrelNotificationDelegate new];
            }
            UNUserNotificationCenter *center = UNUserNotificationCenter.currentNotificationCenter;
            center.delegate = sovrelNotificationDelegate;
            [center requestAuthorizationWithOptions:UNAuthorizationOptionAlert completionHandler:^(BOOL granted, NSError *error) {
                if (!granted) {
                    // macOS may reject the modern API for unsigned bundles. The
                    // legacy API delivers from the same app and respects its notification settings.
                    if ([error.domain isEqualToString:UNErrorDomain] && error.code == UNErrorCodeNotificationsNotAllowed) {
                        deliverBundleNotification(title, body);
                    } else if (error != nil) {
                        NSLog(@"Sovrel notification authorization failed: %@", error);
                    }
                    return;
                }

                UNMutableNotificationContent *content = [UNMutableNotificationContent new];
                content.title = title;
                content.body = body;
                UNNotificationRequest *request = [UNNotificationRequest requestWithIdentifier:NSUUID.UUID.UUIDString
                                                                                       content:content
                                                                                       trigger:nil];
                [center addNotificationRequest:request withCompletionHandler:^(NSError *sendError) {
                    if (sendError != nil) {
                        NSLog(@"Sovrel could not deliver a notification: %@", sendError);
                    }
                }];
                [content release];
            }];
        });
        return true;
    }
}
