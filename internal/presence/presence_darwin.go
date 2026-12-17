//go:build darwin && cgo

// Package presence asks the person at the Mac to confirm an action through
// LocalAuthentication (Touch ID, or the login password as fallback).
package presence

/*
#cgo CFLAGS: -x objective-c -fobjc-arc
#cgo LDFLAGS: -framework LocalAuthentication -framework Foundation
#include <stdlib.h>
#include <string.h>
#import <Foundation/Foundation.h>
#import <LocalAuthentication/LocalAuthentication.h>

// pr_confirm blocks until the user approves or rejects. It returns 0 on
// approval; otherwise *errOut holds a malloc'd message the caller frees.
static int pr_confirm(const char *reason, char **errOut) {
	@autoreleasepool {
		LAContext *ctx = [[LAContext alloc] init];
		NSError *canErr = nil;
		if (![ctx canEvaluatePolicy:LAPolicyDeviceOwnerAuthentication error:&canErr]) {
			NSString *m = canErr ? canErr.localizedDescription : @"device owner authentication unavailable";
			*errOut = strdup(m.UTF8String);
			return 1;
		}
		dispatch_semaphore_t done = dispatch_semaphore_create(0);
		__block BOOL approved = NO;
		__block NSString *msg = nil;
		[ctx evaluatePolicy:LAPolicyDeviceOwnerAuthentication
		    localizedReason:[NSString stringWithUTF8String:reason]
		              reply:^(BOOL success, NSError *err) {
			approved = success;
			if (!success) {
				msg = err ? [err.localizedDescription copy] : @"authentication failed";
			}
			dispatch_semaphore_signal(done);
		}];
		dispatch_semaphore_wait(done, DISPATCH_TIME_FOREVER);
		if (approved) {
			return 0;
		}
		*errOut = strdup(msg.UTF8String);
		return 1;
	}
}
*/
import "C"

import (
	"errors"
	"unsafe"
)

// Confirm shows the system authentication dialog with reason and returns nil
// only when the user authenticates. Cancel, failure, or an unavailable policy
// return an error.
func Confirm(reason string) error {
	r := C.CString(reason)
	defer C.free(unsafe.Pointer(r))
	var msg *C.char
	if C.pr_confirm(r, &msg) == 0 {
		return nil
	}
	defer C.free(unsafe.Pointer(msg))
	return errors.New(C.GoString(msg))
}
