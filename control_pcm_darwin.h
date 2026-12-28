#import <AVFoundation/AVFoundation.h>

// 一次采集独占一个缓冲区。常驻时只暂存本句，取出后不重新打开设备。
@interface LatheVoiceBuffer : NSObject
- (instancetype)initWithRate:(double)rate recording:(BOOL)recording;
- (NSString *)append:(AVAudioPCMBuffer *)pcm;
- (void)enableListening:(BOOL)direct;
- (BOOL)takeHeartbeat;
- (uint64_t)receivedFrames;
- (AVAudioPCMBuffer *)readListening:(NSString *)action ready:(BOOL)ready state:(NSMutableDictionary *)state;
+ (NSData *)convertToWAV:(AVAudioPCMBuffer *)mono issue:(NSString **)issue;
- (int)level;
- (void)seal;
- (NSData *)recordingWAV:(NSString **)issue;
@end
