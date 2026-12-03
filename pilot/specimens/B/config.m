#import <Foundation/Foundation.h>
#import <CoreFoundation/CoreFoundation.h>
#include <stdio.h>

static BOOL readWorkerCount(NSDictionary *config, NSInteger *result) {
    id value = config[@"workers"];
    if (!value) {
        *result = 1;
        return YES;
    }
    if (![value isKindOfClass:[NSNumber class]] ||
        CFGetTypeID((__bridge CFTypeRef)value) == CFBooleanGetTypeID() ||
        CFNumberIsFloatType((__bridge CFNumberRef)value)) return NO;
    NSNumber *number = value;
    if ([number compare:@1] == NSOrderedAscending ||
        [number compare:@4] != NSOrderedAscending) return NO;
    *result = number.integerValue;
    return YES;
}

int main(void) {
    @autoreleasepool {
        NSData *input = [[NSFileHandle fileHandleWithStandardInput] readDataToEndOfFile];
        id config = [NSJSONSerialization JSONObjectWithData:input options:0 error:NULL];
        NSInteger count = 0;
        if (![config isKindOfClass:[NSDictionary class]] || !readWorkerCount(config, &count)) {
            fputs("Invalid configuration\n", stderr);
            return 65;
        }
        printf("{\"workers\":%ld}\n", (long)count);
    }
    return 0;
}
