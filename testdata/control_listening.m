// 由 control_voice_darwin_test.go 单独编译。保留实际的分段、状态机和 JSON 序列化，
// 只替换硬件、权限、听写服务和调度；不访问系统输入设备。
#import <Cocoa/Cocoa.h>
#import <AVFoundation/AVFoundation.h>
#import <CoreAudio/CoreAudio.h>
#import <Speech/Speech.h>
#import "control_pcm_darwin.h"
#import "control_voice_darwin.h"

#define CHECK(x) do { if (!(x)) { fprintf(stderr, "line %d: %s\n", __LINE__, #x); exit(1); } } while (0)
static NSMutableDictionary *timers;
static void schedule(uint64_t delay, dispatch_queue_t queue, dispatch_block_t block) {
    CHECK(queue == dispatch_get_main_queue());
    if (!timers[@(delay)]) timers[@(delay)] = [NSMutableArray array];
    [timers[@(delay)] addObject:[[block copy] autorelease]];
}

static void fire(int ms) {
    NSNumber *key = @(ms * NSEC_PER_MSEC);
    NSArray *pending = [[timers[key] retain] autorelease];
    [timers removeObjectForKey:key];
    for (dispatch_block_t block in pending) block();
}

static AudioDeviceID device = 41;
static UInt32 online = 1;
static BOOL micAllowed = YES, speechAllowed = YES, running = YES;
static double rate = 16000;
static int starts, stops, permissions, restarts;
static BOOL failStart;
static OSStatus queryError;
static AVAudioFormat *hardwareOverride, *engineOverride;
static AVAudioNodeTapBlock tap;

static OSStatus readProperty(AudioObjectID object, const AudioObjectPropertyAddress *property,
                             UInt32 length, const void *data, UInt32 *size, void *out) {
    CHECK(*size == sizeof(UInt32) && property->mScope == kAudioObjectPropertyScopeGlobal);
    if (queryError) return queryError;
    if (property->mSelector == kAudioHardwarePropertyDefaultInputDevice) {
        CHECK(object == kAudioObjectSystemObject);
        *(AudioDeviceID *)out = device;
    } else {
        CHECK(object == device && property->mSelector == kAudioDevicePropertyDeviceIsAlive);
        *(UInt32 *)out = online;
    }
    return noErr;
}

@interface FakeMic : NSObject
@end
@implementation FakeMic
+ (AVAuthorizationStatus)authorizationStatusForMediaType:(AVMediaType)type {
    return micAllowed ? AVAuthorizationStatusAuthorized : AVAuthorizationStatusDenied;
}
+ (void)requestAccessForMediaType:(AVMediaType)type completionHandler:(void (^)(BOOL))done {
    ++permissions;
    done(micAllowed);
}
@end

// 模拟启动时 CoreAudio 尚未给出可用格式，不能用真实 AVAudioFormat 构造非法声道。
@interface PendingFormat : NSObject
@property(nonatomic) double sampleRate;
@property(nonatomic) AVAudioChannelCount channelCount;
@end
@implementation PendingFormat
@end

static AVAudioFormat *pendingFormat(double hz, unsigned channels) {
    PendingFormat *format = [[[PendingFormat alloc] init] autorelease];
    format.sampleRate = hz;
    format.channelCount = channels;
    return (AVAudioFormat *)format;
}

@interface FakeEngine : NSObject
@property(nonatomic, readonly, getter=isRunning) BOOL running;
@end
@implementation FakeEngine
- (FakeEngine *)inputNode { return self; }
- (AVAudioFormat *)inputFormatForBus:(AVAudioNodeBus)bus {
    return hardwareOverride ?: [[[AVAudioFormat alloc] initStandardFormatWithSampleRate:rate channels:1] autorelease];
}
- (AVAudioFormat *)outputFormatForBus:(AVAudioNodeBus)bus {
    return engineOverride ?: [[[AVAudioFormat alloc] initStandardFormatWithSampleRate:rate channels:1] autorelease];
}
- (void)installTapOnBus:(AVAudioNodeBus)bus bufferSize:(AVAudioFrameCount)size
                format:(AVAudioFormat *)format block:(AVAudioNodeTapBlock)block {
    CHECK(!tap && format.sampleRate == rate);
    tap = [block copy];
}
- (void)removeTapOnBus:(AVAudioNodeBus)bus { CHECK(tap); [tap release]; tap = nil; }
- (void)prepare { CHECK(tap); }
- (BOOL)startAndReturnError:(NSError **)error {
    if (failStart) {
        *error = [NSError errorWithDomain:@"PRIVATE-domain" code:-10868 userInfo:@{NSLocalizedDescriptionKey: @"PRIVATE-device"}];
        return NO;
    }
    if (running) ++starts;
    else { ++restarts; running = YES; }
    return YES;
}
- (BOOL)isRunning { return running; }
- (void)stop { CHECK(!tap); ++stops; }
@end

@interface FakeSpeech : NSObject
@property(nonatomic) BOOL requiresOnDeviceRecognition, shouldReportPartialResults;
@property(nonatomic, readonly) BOOL supportsOnDeviceRecognition, available;
@end
@implementation FakeSpeech
- (id)initWithLocale:(NSLocale *)locale { return [super init]; }
+ (SFSpeechRecognizerAuthorizationStatus)authorizationStatus {
    return speechAllowed ? SFSpeechRecognizerAuthorizationStatusAuthorized : SFSpeechRecognizerAuthorizationStatusDenied;
}
+ (void)requestAuthorization:(void (^)(SFSpeechRecognizerAuthorizationStatus))done { done(self.authorizationStatus); }
- (BOOL)supportsOnDeviceRecognition { return YES; }
- (BOOL)available { return YES; }
- (FakeSpeech *)recognitionTaskWithRequest:(FakeSpeech *)req resultHandler:(void (^)(SFSpeechRecognitionResult *, NSError *))result {
    CHECK(req.requiresOnDeviceRecognition && !req.shouldReportPartialResults);
    result(nil, [NSError errorWithDomain:@"kAFAssistantErrorDomain" code:1110 userInfo:nil]);
    return [[[FakeSpeech alloc] init] autorelease];
}
- (void)appendAudioPCMBuffer:(AVAudioPCMBuffer *)pcm { CHECK(pcm.frameLength); }
- (void)endAudio {}
- (void)cancel {}
@end

@interface FailedConversion : LatheVoiceBuffer
@end
@implementation FailedConversion
- (NSData *)recordingWAV:(NSString **)issue {
    CHECK(!tap);
    *issue = @"PRIVATE-conversion";
    return nil;
}
@end

// 独立编译时捕获生产回调的参数；与测试状态 stdout 分流，不接收音频或用户可见错误原文。
static FILE *diagnostics;
static uintptr_t nextTrace;
static const char *captureMode;
void latheMicDiagnostic(uintptr_t trace, LatheMicEvent event) {
    CHECK(trace && NSThread.isMainThread);
    fprintf(diagnostics, "{\"trace\":%lu,\"captureMode\":\"%s\",\"phase\":\"%s\",\"attempt\":%d,\"errorCode\":\"%s\",\"systemCode\":%lld",
            (unsigned long)trace, captureMode, event.phase, event.attempt, event.code ?: "", (long long)event.systemCode);
    if (!strcmp(event.phase, "format")) {
        fprintf(diagnostics, ",\"inputFormat\":{\"hardwareHz\":%g,\"hardwareChannels\":%u,\"engineHz\":%g,\"engineChannels\":%u}",
                event.hardwareHz, event.hardwareChannels, event.engineHz, event.engineChannels);
    }
    fputs("}\n", diagnostics);
}

#define AVCaptureDevice FakeMic
#define AudioObjectGetPropertyData readProperty
#define AVAudioEngine FakeEngine
#define AVAudioInputNode FakeEngine
#define SFSpeechRecognizer FakeSpeech
#define SFSpeechAudioBufferRecognitionRequest FakeSpeech
#define SFSpeechRecognitionTask FakeSpeech
#define dispatch_time(now,delta) (delta)
#define dispatch_after schedule
#define dispatch_async(queue,block) schedule(0,queue,block)
#import "control_voice_darwin.m"

static NSDictionary *emit(char *raw, NSString *expected) {
    CHECK(raw);
    NSDictionary *state = [NSJSONSerialization JSONObjectWithData:[NSData dataWithBytes:raw length:strlen(raw)] options:0 error:NULL];
    CHECK([state[@"phase"] isEqual:expected]);
    puts(raw); // 交给 Go 生产解码器，不用 NSNumber.boolValue 掩盖 JSON 数值类型。
    free(raw);
    return state;
}

static int begin(int mode) {
    captureMode = mode == 0 ? "continuous_local" : mode == 1 ? "continuous_whisper" : "continuous_direct";
    int token = [emit(latheListeningStart(0, mode != 0, mode == 2, ++nextTrace), @"authorizing")[@"id"] intValue];
    fire(0);
    fire(0);
    return token;
}

static NSDictionary *readPhase(int token, NSString *phase) {
    return emit(latheListeningRead(token, "read"), phase);
}

static void cancelStream(int token) {
    emit(latheSpeechState(token, 0, 1), @"error");
    CHECK(!capturing && !tap && !engine && !voiceBuffer && !task && !deviceObserver);
}

static void feedPCM(AVAudioPCMBuffer *pcm) {
    tap(pcm, [AVAudioTime timeWithSampleTime:0 atRate:rate]);
}

static void feed(int tenths, BOOL speech) {
    CHECK(tap);
    AVAudioFormat *fmt = [[[AVAudioFormat alloc] initStandardFormatWithSampleRate:rate channels:1] autorelease];
    AVAudioPCMBuffer *pcm = [[[AVAudioPCMBuffer alloc] initWithPCMFormat:fmt frameCapacity:rate / 10] autorelease];
    pcm.frameLength = pcm.frameCapacity;
    for (int i = 0; i < pcm.frameLength; i++) {
        double t = i / rate;
        pcm.floatChannelData[0][i] = speech ? (0.13 + 0.07 * sin(2 * M_PI * 10 * t)) * sin(2 * M_PI * 200 * t) : 0;
    }
    for (int i = 0; i < tenths; i++) feedPCM(pcm);
    fire(0);
}

static void settle(int token) {
    feed(3, NO); fire(300); readPhase(token, @"starting");
    feed(3, NO); fire(300); readPhase(token, @"listening");
}

static void notifyChange(void) {
    [NSNotificationCenter.defaultCenter postNotificationName:AVAudioEngineConfigurationChangeNotification object:engine];
    fire(0);
}

static void testWireStates(void) {
    for (int mode = 0; mode < 3; mode++) {
        int token = begin(mode);
        settle(token);
        feed(2, YES);
        readPhase(token, @"listening");
        emit(latheListeningRead(token, "mute"), @"listening");
        fire(0);
        emit(latheListeningRead(token, "resume"), @"listening");
        if (mode == 2) {
            feed(600, YES);
            readPhase(token, @"listening");
            emit(latheListeningRead(token, "cut"), @"listening");
        }
        cancelStream(token);
    }
}

static void testSilence(void) {
    for (int mode = 0; mode < 3; mode++) {
        rate = mode == 0 ? 44100 : mode == 1 ? 48000 : 16000;
        int token = begin(mode);
        settle(token);
        AVAudioFormat *fmt = [[[AVAudioFormat alloc] initStandardFormatWithSampleRate:rate channels:1] autorelease];
        AVAudioPCMBuffer *pcm = [[[AVAudioPCMBuffer alloc] initWithPCMFormat:fmt frameCapacity:rate / 10] autorelease];
        pcm.frameLength = pcm.frameCapacity;
        for (int i = 0; i < pcm.frameLength; i++) pcm.floatChannelData[0][i] = 0.025 * sin(2 * M_PI * 100 * i / rate);
        // 稳定底噪、静音和键击均不消耗配额；持续时间超过整条录音上限。
        for (int i = 0; i < 70; ++i) {
            for (int j = 0; j < 10; j++) feedPCM(pcm);
            NSDictionary *state = readPhase(token, @"listening");
            CHECK(![state[@"activeMs"] intValue] && ![state[@"full"] boolValue] && !state[@"wav"] && !task);
            if (i % 5 == 4) fire(5000);
        }
        memset(pcm.floatChannelData[0], 0, pcm.frameLength * sizeof(float));
        pcm.floatChannelData[0][4] = 0.9;
        feedPCM(pcm); feed(15, NO);
        NSDictionary *quiet = readPhase(token, @"listening");
        CHECK(!quiet[@"wav"] && ![quiet[@"activeMs"] intValue] && !task);
        // 小声短句保留首音和短尾；无识别结果仍可录入下一句。
        for (int i = 0; i < pcm.frameLength; ++i) {
            double t = i / rate;
            pcm.floatChannelData[0][i] = (0.013 + 0.005 * sin(2 * M_PI * 10 * t)) * sin(2 * M_PI * 200 * t);
        }
        feedPCM(pcm);
        CHECK([readPhase(token, @"listening")[@"activeMs"] intValue] == 280);
        feed(7, NO);
        CHECK([readPhase(token, @"listening")[@"activeMs"] intValue] == 480);
        feed(4, NO);
        NSDictionary *part = readPhase(token, @"listening");
        if (mode == 0) { CHECK(task && [part[@"processing"] boolValue]); fire(0); CHECK(!task); }
        else {
            NSData *wav = [[[NSData alloc] initWithBase64EncodedString:part[@"wav"] options:0] autorelease];
            CHECK(wav.length == 44 + 480 * 32);
        }
        feed(2, YES);
        CHECK([readPhase(token, @"listening")[@"activeMs"] intValue] == 200);
        cancelStream(token);
    }
}

static void changeFormat(void) {
    rate = rate == 16000 ? 48000 : 16000;
    notifyChange();
    fire(300);
}

static void testNotifications(void) {
    for (int mode = 0; mode < 3; mode++) {
        int before = starts, attempts = restarts;
        int token = begin(mode);
        for (int i = 0; i < 4; i++) notifyChange();
        feed(3, NO); fire(300); readPhase(token, @"starting");
        notifyChange(); feed(3, NO); fire(300); readPhase(token, @"listening");
        CHECK(starts == before + 1 && restarts == attempts);
        if (mode == 2) {
            // 启动静音中保留 180 ms 前导；暂停封段后则无前导。
            feed(2, YES);
            CHECK([readPhase(token, @"listening")[@"activeMs"] intValue] == 380);
        }
        for (int i = 0; i < 5; i++) notifyChange();
        feed(3, YES); fire(300);
        NSDictionary *live = readPhase(token, @"listening");
        if (mode == 2) CHECK([live[@"activeMs"] intValue] == 680);
        emit(latheListeningRead(token, "mute"), @"listening");
        [NSNotificationCenter.defaultCenter postNotificationName:NSApplicationDidResignActiveNotification object:nil];
        notifyChange(); feed(3, YES); fire(300);
        CHECK(starts == before + 1 && restarts == attempts);
        running = NO; notifyChange(); fire(300);
        CHECK(restarts == attempts + 1 && starts == before + 1);
        feed(15, YES); fire(1500);
        NSDictionary *muted = readPhase(token, @"listening");
        CHECK(![muted[@"activeMs"] intValue] && !muted[@"wav"] && ![muted[@"level"] intValue]);
        emit(latheListeningRead(token, "resume"), @"listening");
        feed(2, YES); CHECK([readPhase(token, @"listening")[@"activeMs"] intValue] == 200);
        running = NO; notifyChange(); fire(300); fire(5000);
        feed(3, YES); fire(1500);
        CHECK([readPhase(token, @"listening")[@"activeMs"] intValue] == 500);
        CHECK(restarts == attempts + 2 && starts == before + 1 && !checkingInput);
        notifyChange(); cancelStream(token); fire(300); fire(1500);
        CHECK(!tap && starts == stops);
    }
    int token = begin(0);
    running = NO; fire(300); settle(token);
    running = NO; notifyChange(); fire(300); feed(3, NO); fire(1500);
    running = NO; notifyChange(); fire(300);
    CHECK([readPhase(token, @"error")[@"issue"] containsString:@"恢复两次"] && !tap);
    running = YES;
    token = begin(2); settle(token); notifyChange(); fire(300); fire(1500);
    CHECK([readPhase(token, @"error")[@"issue"] containsString:@"未恢复"] && !tap);
    token = begin(0); settle(token); notifyChange(); fire(300);
    // 在合并通知的观察期内先返回新帧，随后引擎才停转。
    feed(3, YES); running = NO; notifyChange(); fire(1500);
    CHECK(running && checkingInput && recoveries == 1);
    feed(2, YES); fire(1500);
    CHECK([readPhase(token, @"listening")[@"activeMs"] intValue] == 680 && !checkingInput);
    cancelStream(token);
    token = begin(1); settle(token); notifyChange(); fire(300); feed(1, NO);
    rate = 48000; notifyChange(); fire(1500);
    CHECK([readPhase(token, @"error")[@"issue"] containsString:@"采样率"] && !tap);
    rate = 16000;
    token = begin(2); settle(token);
    [NSNotificationCenter.defaultCenter postNotificationName:NSApplicationDidHideNotification object:nil];
    CHECK([readPhase(token, @"error")[@"issue"] containsString:@"隐藏"] && !tap);
    token = begin(2); settle(token); lastRead = -30; fire(5000);
    CHECK([readPhase(token, @"error")[@"issue"] containsString:@"12 秒"] && !tap);
}

static void testStartup(void) {
    int before = starts, prompts = permissions;
    int token = begin(0);
    changeFormat(); readPhase(token, @"restarting"); fire(400);
    feed(1, NO); fire(300); readPhase(token, @"starting");
    changeFormat(); readPhase(token, @"restarting"); fire(400);
    settle(token);
    CHECK(starts == before + 3 && permissions == prompts + 1);
    changeFormat(); readPhase(token, @"error"); // 已经开始交付时不静默重录。
    fire(400); CHECK(!tap && starts == before + 3);
    rate = 16000;

    token = begin(1);
    feed(1, NO); fire(300); fire(300); readPhase(token, @"starting");
    fire(5000); readPhase(token, @"error"); CHECK(!tap);

    token = begin(2);
    rate = 48000; fire(300); readPhase(token, @"restarting"); fire(400);
    changeFormat(); readPhase(token, @"restarting"); fire(400);
    changeFormat(); CHECK([readPhase(token, @"error")[@"issue"] containsString:@"重试两次"]);
    fire(400); CHECK(!tap); rate = 16000;
}

static void testInterruptions(void) {
    int token = begin(2);
    changeFormat(); device++; fire(400);
    CHECK([readPhase(token, @"error")[@"issue"] containsString:@"已切换"] && !tap);
    token = begin(1);
    online = 0; notifyChange(); readPhase(token, @"error"); CHECK(!tap); online = 1;
    token = begin(0);
    feed(1, NO); micAllowed = NO; fire(300); readPhase(token, @"error"); CHECK(!tap); micAllowed = YES;
    token = begin(0);
    settle(token); emit(latheListeningRead(token, "mute"), @"listening");
    speechAllowed = NO; fire(5000); readPhase(token, @"error"); CHECK(!tap); speechAllowed = YES;
    for (int i = 0; i < 12; ++i) {
        token = begin(i % 3);
        feed(1, NO); changeFormat(); readPhase(token, @"restarting"); cancelStream(token);
        int before = starts;
        int next = begin(i % 3);
        fire(400); CHECK(starts == before + 1);
        settle(next);
        cancelStream(next);
        fire(5000); CHECK(!tap && starts == stops);
    }
}

static int single(void) {
    captureMode = "recording";
    int token = [emit(latheSpeechStart(0, 1, ++nextTrace), @"authorizing")[@"id"] intValue];
    fire(0);
    return token;
}

static void testDiagnostics(void) {
    // 三次不同的无效格式触发同一个用户提示，但诊断必须保留逐次参数。
    hardwareOverride = pendingFormat(0, 1);
    int token = begin(2);
    readPhase(token, @"restarting");
    hardwareOverride = nil;
    engineOverride = pendingFormat(16000, 0);
    fire(400); readPhase(token, @"restarting");
    engineOverride = pendingFormat(48000, 2);
    fire(400);
    CHECK([readPhase(token, @"error")[@"issue"] containsString:@"系统默认麦克风不可用"]);
    engineOverride = nil;
    CHECK(!tap && !engine && !micTrace);

    hardwareOverride = pendingFormat(16000, 2);
    token = single();
    emit(latheSpeechState(token, 0, 0), @"restarting");
    hardwareOverride = nil;
    fire(400); feed(10, YES); fire(450);
    emit(latheSpeechState(token, 0, 0), @"listening");
    char *finished = latheSpeechState(token, 1, 0);
    CHECK(finished && strstr(finished, "\"wav\"") && !micTrace && !tap);
    free(finished);

    token = single(); feed(3, YES); fire(450);
    [voiceBuffer release];
    voiceBuffer = [[FailedConversion alloc] initWithRate:rate recording:YES];
    CHECK([emit(latheSpeechState(token, 1, 0), @"error")[@"issue"] isEqual:@"PRIVATE-conversion"]);
    CHECK(!micTrace && !tap && !engine);

    failStart = YES;
    token = single();
    CHECK([emit(latheSpeechState(token, 0, 0), @"error")[@"issue"] containsString:@"PRIVATE-device"]);
    failStart = NO;
    micAllowed = NO;
    token = single();
    emit(latheSpeechState(token, 0, 0), @"error");
    micAllowed = YES;
    queryError = -50;
    token = begin(1); readPhase(token, @"error"); queryError = 0;
    token = single(); fire(5000); emit(latheSpeechState(token, 0, 0), @"error");

    token = begin(2);
    captureMode = "recording";
    char *busy = latheSpeechStart(0, 1, ++nextTrace);
    CHECK(busy && strstr(busy, "error")); free(busy);
    captureMode = "continuous_direct";
    settle(token);
    latheSpeechShutdown();
    CHECK(!micTrace && !current && !capturing && !engine && !tap);
}

int main(int argc, char **argv) {
    @autoreleasepool {
        CHECK(argc == 2 && (diagnostics = fopen(argv[1], "w")));
        timers = [NSMutableDictionary dictionary];
        testWireStates();
        testSilence();
        testNotifications();
        testStartup();
        testInterruptions();
        CHECK(starts == stops && !current && !capturing && !engine && !tap);
        testDiagnostics();
        CHECK(!fclose(diagnostics));
    }
    return 0;
}
