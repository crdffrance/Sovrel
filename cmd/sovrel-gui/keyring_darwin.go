//go:build darwin && cgo && !ci

package main

/*
#cgo LDFLAGS: -framework Security -framework Foundation
#import <Foundation/Foundation.h>
#import <Security/Security.h>
#include <stdlib.h>

// kSecClassGenericPassword in the login keychain. Never call the security
// command with the phrase on its command line.
static int sovrelKeyring(int op,const char *account,char *buf,int n) {
 @autoreleasepool {
  NSDictionary *base=@{(id)kSecClass:(id)kSecClassGenericPassword,
   (id)kSecAttrService:@"fr.crdf.sovrel.recovery",
   (id)kSecAttrAccount:[NSString stringWithUTF8String:account]};
  NSMutableDictionary *q=[NSMutableDictionary dictionaryWithDictionary:base];
  if (op==2) return SecItemDelete((CFDictionaryRef)q)==errSecSuccess?0:-1;
  if (op==1) {
   NSData *secret=[NSData dataWithBytes:buf length:n];
   q[(id)kSecValueData]=secret;
   OSStatus rc=SecItemAdd((CFDictionaryRef)q,NULL);
   if (rc==errSecDuplicateItem) rc=SecItemUpdate((CFDictionaryRef)base,(CFDictionaryRef)@{(id)kSecValueData:secret});
   return rc==errSecSuccess?0:-1;
  }
  q[(id)kSecReturnData]=@YES;
  CFTypeRef data=NULL;
  if(SecItemCopyMatching((CFDictionaryRef)q,&data)!=errSecSuccess || data==NULL) return -1;
  int len=-1;
  if(CFGetTypeID(data)==CFDataGetTypeID() && CFDataGetLength(data)>0 && CFDataGetLength(data)<=n) {
   len=(int)CFDataGetLength(data);
   memcpy(buf,CFDataGetBytePtr(data),len);
  }
  CFRelease(data);
  return len;
 }
}
*/
import "C"
import (
	"context"
	"unsafe"
)

func nativeCredentials() recoveryCredentials { return systemCredentials{} }
func keyringCall(ctx context.Context, op int, id string, b []byte) (int, error) {
	if ctx.Err() != nil {
		return 0, ctx.Err()
	}
	key := C.CString(id)
	defer C.free(unsafe.Pointer(key))
	n := int(C.sovrelKeyring(C.int(op), key, (*C.char)(unsafe.Pointer(unsafe.SliceData(b))), C.int(len(b))))
	if n < 0 {
		return 0, errRecoveryKeyring
	}
	return n, nil
}
func (systemCredentials) load(ctx context.Context, id string) (string, error) {
	b := make([]byte, 4096)
	defer clear(b)
	n, err := keyringCall(ctx, 0, id, b)
	return string(b[:n]), err
}
func (systemCredentials) save(ctx context.Context, id, value string) error {
	b := []byte(value)
	defer clear(b)
	_, err := keyringCall(ctx, 1, id, b)
	return err
}
func (systemCredentials) forget(ctx context.Context, id string) error {
	_, err := keyringCall(ctx, 2, id, nil)
	return err
}
