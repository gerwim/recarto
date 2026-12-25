#import <Foundation/Foundation.h>

@protocol Reader //# def interface Reader
- (int)read; //# def method Reader.read
@end

@interface Counter : NSObject <Reader> //# def class Counter; ref Reader; impl Counter of Reader
@property(nonatomic) int value; //# def property Counter.value
- (int)total; //# def declaration Counter.total
@end

@implementation Counter //# def impl Counter
- (int)read { //# def method Counter.read
    return self.value; //# ref value
}

- (int)total { //# def method Counter.total
    return [self read] * 2; //# ref read; call Counter.total -> Counter.read
}
@end

int run(Counter *item) { //# def function run; ref Counter
    return [item total]; //# ref total; call run -> Counter.total
}
