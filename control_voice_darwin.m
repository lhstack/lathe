//go:build darwin && cgo && !web

#import <Cocoa/Cocoa.h>
#import <AVFoundation/AVFoundation.h>
#import <CoreAudio/CoreAudio.h>
#import <Speech/Speech.h>
#import "control_pcm_darwin.h"
#import "control_voice_darwin.h"

// 主线程拥有采集状态。每次启动的 tap 只访问本次缓冲区与听写请求。
static int serial, current;
static NSDictionary *snapshot;
static SFSpeechRecognizer *recognizer;
static SFSpeechAudioBufferRecognitionRequest *request;
static SFSpeechRecognitionTask *task;
static AVAudioEngine *engine;
static BOOL tapped;
static NSMutableArray *observers;
static id deviceObserver;
static int attempt;
static AudioDeviceID listeningDevice;
static double inputRateHz;
static AVAudioChannelCount inputChannels;
static BOOL checkingInput;
static unsigned int recoveries;
static BOOL recordingMode, capturing;
static LatheVoiceBuffer *voiceBuffer;
static BOOL continuousMode, directMode;
static NSTimeInterval lastRead;
static unsigned int phraseSerial;
static NSMutableArray *waitingPhrases;
static NSString *phraseText;
static unsigned int phraseRetries;
static NSTimeInterval retryAfter;
static uintptr_t micTrace;
static BOOL firstFrame, recovering;

// 仅主线程提交固定阶段、分类和数字。不要把状态 JSON、设备标识、异常或识别结果传给日志。
static void micEvent(const char *phase, const char *code, int64_t systemCode) {
    if (micTrace) latheMicDiagnostic(micTrace, (LatheMicEvent){
        .phase = phase, .code = code, .attempt = attempt, .systemCode = systemCode
    });
}

static const char *logFormat(AVAudioFormat *hardware, AVAudioFormat *format) {
    const char *code = NULL;
    if (!isfinite(hardware.sampleRate) || !isfinite(format.sampleRate)) code = "invalid_rate";
    else if (hardware.sampleRate <= 0) code = "hardware_rate_zero";
    else if (format.sampleRate <= 0) code = "engine_rate_zero";
    else if (!hardware.channelCount) code = "hardware_channels_zero";
    else if (!format.channelCount) code = "engine_channels_zero";
    else if (hardware.sampleRate != format.sampleRate) code = "rate_mismatch";
    else if (hardware.channelCount != format.channelCount) code = "channels_mismatch";
    if (micTrace) latheMicDiagnostic(micTrace, (LatheMicEvent){
        .phase = "format", .code = code, .attempt = attempt,
        .hardwareHz = isfinite(hardware.sampleRate) ? hardware.sampleRate : 0, .hardwareChannels = hardware.channelCount,
        .engineHz = isfinite(format.sampleRate) ? format.sampleRate : 0, .engineChannels = format.channelCount
    });
    return code;
}

static SFSpeechRecognizer *makeRecognizer(int english) API_AVAILABLE(macos(10.15)) {
    NSLocale *locale = [NSLocale localeWithLocaleIdentifier:english ? @"en-US" : @"zh-CN"];
    return [[[SFSpeechRecognizer alloc] initWithLocale:locale] autorelease];
}

// 能力查询不触发任何权限请求。不带用途说明的开发二进制不得调用申请接口。
LatheVoiceCapability latheMicrophoneIssue(void) {
    @autoreleasepool {
        if (@available(macOS 10.15, *)) {
            if (![NSBundle.mainBundle objectForInfoDictionaryKey:@"NSMicrophoneUsageDescription"])
                return (LatheVoiceCapability){"当前应用缺少麦克风权限说明，请使用桌面发行版。", "mic_usage_missing"};
            switch ([AVCaptureDevice authorizationStatusForMediaType:AVMediaTypeAudio]) {
                case AVAuthorizationStatusDenied:
                    return (LatheVoiceCapability){"麦克风权限已关闭，请在系统设置 → 隐私与安全性 → 麦克风中允许 Lathe。", "mic_denied"};
                case AVAuthorizationStatusRestricted:
                    return (LatheVoiceCapability){"系统策略限制了麦克风访问，请检查设备管理或家长控制。", "mic_restricted"};
                case AVAuthorizationStatusAuthorized:
                case AVAuthorizationStatusNotDetermined:
                    return (LatheVoiceCapability){"", ""};
                default: return (LatheVoiceCapability){"无法确定系统麦克风权限。", "mic_permission_unknown"};
            }
        }
        return (LatheVoiceCapability){"当前系统版本不支持原生录音。", "unsupported_system"};
    }
}

LatheVoiceCapability latheSpeechIssue(int english) {
    @autoreleasepool {
        if (@available(macOS 10.15, *)) {
            LatheVoiceCapability mic = latheMicrophoneIssue();
            if (*mic.issue) return mic;
            if (![NSBundle.mainBundle objectForInfoDictionaryKey:@"NSSpeechRecognitionUsageDescription"])
                return (LatheVoiceCapability){"当前应用缺少系统听写权限说明，请使用桌面发行版。", "speech_usage_missing"};
            SFSpeechRecognizerAuthorizationStatus speech = SFSpeechRecognizer.authorizationStatus;
            if (speech == SFSpeechRecognizerAuthorizationStatusDenied || speech == SFSpeechRecognizerAuthorizationStatusRestricted)
                return (LatheVoiceCapability){"请在系统设置 → 隐私与安全性 → 语音识别中允许 Lathe。录音不需要此权限。",
                    speech == SFSpeechRecognizerAuthorizationStatusDenied ? "speech_denied" : "speech_restricted"};
            SFSpeechRecognizer *r = makeRecognizer(english);
            if (!r.supportsOnDeviceRecognition || !r.available)
                return (LatheVoiceCapability){"该语言的系统离线听写不可用，请检查语言包或选择本地模型。", "speech_unavailable"};
            return (LatheVoiceCapability){"", ""};
        }
        return (LatheVoiceCapability){"当前系统版本不支持本机听写。", "unsupported_system"};
    }
}

static void setState(NSString *phase, NSString *text, NSString *issue) {
    [snapshot release];
    snapshot = [@{@"id": @(current), @"phase": phase, @"text": text ?: @"", @"issue": issue ?: @""} retain];
}

static char *jsonState(NSDictionary *value) {
    NSData *data = [NSJSONSerialization dataWithJSONObject:value options:0 error:nil];
    return data ? strndup(data.bytes, data.length) : NULL;
}

static void stopInput(void) {
    checkingInput = NO;
    [voiceBuffer seal];
    if (deviceObserver) [NSNotificationCenter.defaultCenter removeObserver:deviceObserver];
    [deviceObserver release]; deviceObserver = nil;
    if (tapped) [engine.inputNode removeTapOnBus:0];
    tapped = NO;
    [engine stop];
    [engine release]; engine = nil;
    [voiceBuffer release]; voiceBuffer = nil;
}

static void releaseDictation(void) {
    ++phraseSerial;
    [task cancel];
    [task release]; task = nil;
    [request release]; request = nil;
}

static void stopAttempt(void) {
    stopInput();
    releaseDictation();
    [waitingPhrases removeAllObjects];
    phraseRetries = 0;
    retryAfter = 0;
    [phraseText release]; phraseText = nil;
}

static void stopTrace(uintptr_t trace, int run, const char *reason) {
    if (trace) latheMicDiagnostic(trace, (LatheMicEvent){.phase = "stop", .attempt = run, .code = reason});
}

static void complete(NSString *text, NSString *issue, const char *reason) {
    capturing = NO;
    setState(issue ? @"error" : @"finished", text, issue);
    for (id observer in observers) [NSNotificationCenter.defaultCenter removeObserver:observer];
    [observers release]; observers = nil;
    stopAttempt();
    [waitingPhrases release]; waitingPhrases = nil;
    [recognizer release]; recognizer = nil;
    stopTrace(micTrace, attempt, reason);
    micTrace = 0;
}

static void clearSpeech(const char *reason) {
    if (capturing) complete(nil, @"已取消语音输入", reason);
    current = 0;
    [snapshot release]; snapshot = nil;
}

static BOOL active(int token) {
    return current == token && capturing;
}

static void startListening(int token) API_AVAILABLE(macos(10.15));

// 只保存本次显式开启期间的设备 ID。重建引擎不能跟随新的默认麦克风。
static AudioDeviceID defaultMicrophone(BOOL report, const char **failure) {
    AudioObjectPropertyAddress property = { kAudioHardwarePropertyDefaultInputDevice, kAudioObjectPropertyScopeGlobal, kAudioObjectPropertyElementMain };
    AudioDeviceID device = kAudioObjectUnknown;
    UInt32 size = sizeof(device);
    OSStatus status = AudioObjectGetPropertyData(kAudioObjectSystemObject, &property, 0, NULL, &size, &device);
    if (status != noErr || size != sizeof(device) || device == kAudioObjectUnknown) {
        *failure = status != noErr || size != sizeof(device) ? "default_query_failed" : "no_default_device";
        micEvent("device", *failure, status);
        return kAudioObjectUnknown;
    }
    property.mSelector = kAudioDevicePropertyDeviceIsAlive;
    UInt32 alive = 0;
    size = sizeof(alive);
    status = AudioObjectGetPropertyData(device, &property, 0, NULL, &size, &alive);
    if (status != noErr || size != sizeof(alive) || !alive) {
        *failure = status != noErr || size != sizeof(alive) ? "device_query_failed" : "device_offline";
        micEvent("device", *failure, status);
        return kAudioObjectUnknown;
    }
    if (report) micEvent("device_online", NULL, 0);
    return device;
}

static BOOL checkListeningDevice(BOOL starting) API_AVAILABLE(macos(10.15)) {
    if ([AVCaptureDevice authorizationStatusForMediaType:AVMediaTypeAudio] != AVAuthorizationStatusAuthorized) {
        complete(nil, @"麦克风权限已失效，已停止收音。请检查系统设置。", "mic_revoked");
        return NO;
    }
    if (!recordingMode && SFSpeechRecognizer.authorizationStatus != SFSpeechRecognizerAuthorizationStatusAuthorized) {
        complete(nil, @"语音识别权限已失效，已停止收音。请检查系统设置。", "speech_revoked");
        return NO;
    }
    const char *failure = NULL;
    AudioDeviceID device = defaultMicrophone(starting, &failure);
    if (device == kAudioObjectUnknown) {
        complete(nil, @"无法确认默认麦克风仍在线，已停止收音。请检查系统输入设备。", failure);
        return NO;
    }
    if (listeningDevice != kAudioObjectUnknown && device != listeningDevice) {
        complete(nil, @"系统默认麦克风已切换，已停止收音。请确认输入设备后重新开启。", "device_changed");
        return NO;
    }
    listeningDevice = device;
    return YES;
}

// 只在启动期、尚未向前端交付任何片段时重建。旧回调按轮次及尝试号作废。
static void retryOrStop(int token, int run, NSString *reason, const char *code) API_AVAILABLE(macos(10.15)) {
    if (!active(token) || attempt != run || !engine) return;
    if (continuousMode && !checkListeningDevice(NO)) return;
    if (![snapshot[@"phase"] isEqual:@"starting"] || run >= 3) {
        if (!continuousMode) reason = @"录音设备发生变化，语音输入已中断。请等蓝牙或默认输入设备稳定后重试。";
        else if ([snapshot[@"phase"] isEqual:@"starting"])
            reason = [reason stringByAppendingString:@"启动已重试两次，请检查系统输入设备后重新开启。"];
        complete(nil, reason, code);
        return;
    }
    micEvent("retry", code, 0);
    ++attempt;
    stopAttempt();
    setState(@"restarting", nil, nil);
    dispatch_after(dispatch_time(DISPATCH_TIME_NOW, 400 * NSEC_PER_MSEC), dispatch_get_main_queue(), ^{
        if (active(token) && attempt == run + 1) startListening(token);
    });
}

// 音频配置通知可能来自输出端。输入格式仍匹配时，保留原 tap、静音状态和已采集的片段。
static BOOL checkInput(int token, int run) API_AVAILABLE(macos(10.15)) {
    if (!active(token) || attempt != run || !engine || !checkListeningDevice(NO)) return NO;
    @try {
        AVAudioInputNode *input = engine.inputNode;
        AVAudioFormat *hardware = [input inputFormatForBus:0];
        AVAudioFormat *format = [input outputFormatForBus:0];
        if (hardware.sampleRate != inputRateHz || format.sampleRate != inputRateHz ||
            hardware.channelCount != inputChannels || format.channelCount != inputChannels) {
            const char *code = logFormat(hardware, format);
            retryOrStop(token, run, @"麦克风采样率或声道已变化，已停止当前采集。", code ?: "format_changed");
            return NO;
        }
        if (engine.running) return YES;
        if (recoveries >= 2) {
            complete(nil, @"音频引擎反复停止，已尝试恢复两次。请检查系统输入设备后重新开启。", "recovery_limit");
            return NO;
        }
        ++recoveries;
        recovering = YES;
        micEvent("recover", "engine_stopped", 0);
        NSError *error = nil;
        [engine prepare];
        if (![engine startAndReturnError:&error]) {
            micEvent("engine", "recovery_failed", error.code);
            retryOrStop(token, run, [NSString stringWithFormat:@"音频引擎恢复失败（%ld）。", (long)error.code], "recovery_failed");
            return NO;
        }
        // 恢复前的旧帧不能证明本次启动成功，等待下一轮检查。
        return NO;
    } @catch (NSException *exception) {
        complete(nil, [NSString stringWithFormat:@"无法确认麦克风输入状态（%@），已停止收音。", exception.name], "input_exception");
        return NO;
    }
}

static void observeInput(int token, int run, uint64_t before, BOOL grace) API_AVAILABLE(macos(10.15));

static void configurationChanged(int token, int run) API_AVAILABLE(macos(10.15)) {
    if (!active(token) || attempt != run || !engine) return;
    if (!continuousMode) { retryOrStop(token, run, nil, "configuration_changed"); return; }
    if (!checkListeningDevice(NO)) return;
    // 启动中的检查已覆盖每个 300 ms 窗口。运行时合并同一批通知，避免在引擎内部回调中拆机。
    if (![snapshot[@"phase"] isEqual:@"listening"] || checkingInput) return;
    checkingInput = YES;
    observeInput(token, run, [voiceBuffer receivedFrames], NO);
}

static void confirmRecovery(void) {
    if (!recovering) return;
    recovering = NO;
    micEvent("recovered", NULL, 0);
}

// 每个窗口都重验设备、格式及引擎。仅实际重启才延长观察，次数由 checkInput 限制。
static void observeInput(int token, int run, uint64_t before, BOOL grace) API_AVAILABLE(macos(10.15)) {
    dispatch_after(dispatch_time(DISPATCH_TIME_NOW, (grace ? 1500 : 300) * NSEC_PER_MSEC), dispatch_get_main_queue(), ^{
        if (!active(token) || attempt != run) return;
        BOOL ready = checkInput(token, run);
        if (!active(token) || attempt != run) return;
        uint64_t frames = [voiceBuffer receivedFrames];
        if (ready && frames > before) { confirmRecovery(); checkingInput = NO; return; }
        if (ready && grace) {
            complete(nil, @"音频配置变化后麦克风未恢复返回数据，已停止收音。请检查输入设备后重新开启。", "no_new_frames");
            return;
        }
        observeInput(token, run, frames, YES);
    });
}

// 启动期间蓝牙可能先送来一帧，再切换采样率。连续两个窗口有新帧才允许读段，静音也算。
static void confirmListening(int token, int run, uint64_t previous, BOOL hadFrames) API_AVAILABLE(macos(10.15)) {
    dispatch_after(dispatch_time(DISPATCH_TIME_NOW, 300 * NSEC_PER_MSEC), dispatch_get_main_queue(), ^{
        if (!active(token) || attempt != run || ![snapshot[@"phase"] isEqual:@"starting"]) return;
        if (!checkInput(token, run)) {
            if (active(token) && attempt == run) confirmListening(token, run, [voiceBuffer receivedFrames], NO);
            return;
        }
        uint64_t frames = [voiceBuffer receivedFrames];
        if (hadFrames && frames > previous) {
            confirmRecovery();
            micEvent("stable", NULL, 0);
            setState(@"listening", nil, nil);
            return;
        }
        // 五秒启动超时和主动取消均会作废后续检查。
        confirmListening(token, run, frames, frames > previous);
    });
}

static NSString *audioIssue(NSString *reason, NSError *error) {
    if (!error) return reason;
    if (error.code == 201 && [error.domain isEqual:@"kLSRErrorDomain"])
        return @"系统听写未启用，请在系统设置 → 键盘 → 听写中开启（kLSRErrorDomain · 201）。";
    return [NSString stringWithFormat:@"%@ %@（%@ · %ld）", reason, error.localizedDescription, error.domain, (long)error.code];
}

// 队首保留正在识别的 PCM。只有完成（含空句）才移除，切换请求不动采集引擎。
static void finishPhrase(NSString *text) {
    releaseDictation();
    [waitingPhrases removeObjectAtIndex:0];
    phraseRetries = 0;
    retryAfter = 0;
    if (text.length) phraseText = [text copy];
}

// 由后续前台 read 驱动有限重试，关闭后没有定时器可以重新开启设备。
static void retryPhrase(NSString *issue, const char *code, NSInteger systemCode) {
    releaseDictation();
    if (++phraseRetries > 2) {
        micEvent("dictation", code, systemCode);
        complete(nil, [issue stringByAppendingString:@" 连续重试失败，已停止收音。"], "dictation_retry_limit");
        return;
    }
    micEvent("dictation_retry", code, systemCode);
    retryAfter = NSProcessInfo.processInfo.systemUptime + (phraseRetries == 1 ? 0.3 : 1.0);
}

static void dictationFailed(NSError *error) {
    BOOL assistant = [error.domain isEqual:@"kAFAssistantErrorDomain"];
    if (continuousMode && assistant && error.code == 1110) { finishPhrase(nil); return; }
    NSString *issue = audioIssue(@"本机听写中断。", error);
    if (continuousMode && ((assistant && (error.code == 1100 || error.code == 1101 || error.code == 1107 || error.code == 203)) ||
        ([error.domain isEqual:@"kLSRErrorDomain"] && error.code == 300))) {
        retryPhrase(issue, "dictation_error", error.code);
        return;
    }
    micEvent("dictation", "dictation_error", error.code);
    complete(nil, issue, "dictation_error");
}

static void prepareDictation(int token, int run) API_AVAILABLE(macos(10.15)) {
    const unsigned int phrase = ++phraseSerial;
    request = [SFSpeechAudioBufferRecognitionRequest new];
    request.requiresOnDeviceRecognition = YES;
    request.shouldReportPartialResults = NO;
    task = [[recognizer recognitionTaskWithRequest:request resultHandler:^(SFSpeechRecognitionResult *result, NSError *error) {
        dispatch_async(dispatch_get_main_queue(), ^{
            if (!active(token) || attempt != run || phrase != phraseSerial) return;
            if (error) dictationFailed(error);
            else if (result.isFinal) {
                NSString *text = result.bestTranscription.formattedString;
                if (continuousMode) { finishPhrase(text); return; }
                complete(text, text.length ? nil : @"未识别到文字，请检查输入音量并重试。", text.length ? "finished" : "no_text");
            }
        });
    }] retain];
}

// 只轮换离线识别请求，上一句识别期间 tap 可以继续接收下一句。
static void recognizePhrase(int token) API_AVAILABLE(macos(10.15)) {
    if (task || !waitingPhrases.count || NSProcessInfo.processInfo.systemUptime < retryAfter) return;
    if (!recognizer.supportsOnDeviceRecognition || SFSpeechRecognizer.authorizationStatus != SFSpeechRecognizerAuthorizationStatusAuthorized) {
        complete(nil, @"系统离线听写不可用，未联网识别。", "speech_unavailable");
        return;
    }
    if (!recognizer.available) { retryPhrase(@"系统本机听写服务暂不可用。", "speech_unavailable", 0); return; }
    prepareDictation(token, attempt);
    if (!task) { retryPhrase(@"无法启动系统听写。", "dictation_start_failed", 0); return; }
    [request appendAudioPCMBuffer:waitingPhrases.firstObject];
    [request endAudio];
    const unsigned int phrase = phraseSerial;
    dispatch_after(dispatch_time(DISPATCH_TIME_NOW, 30 * NSEC_PER_SEC), dispatch_get_main_queue(), ^{
        if (active(token) && phrase == phraseSerial && task) retryPhrase(@"系统听写处理超时。", "dictation_timeout", 0);
    });
}

static void startListening(int token) API_AVAILABLE(macos(10.15)) {
    firstFrame = recovering = NO;
    if (continuousMode) {
        if (!checkListeningDevice(YES)) return;
    } else {
        // 单次录音只观察默认设备，不因额外的诊断查询失败而改变原有启动策略。
        const char *failure = NULL;
        defaultMicrophone(YES, &failure);
    }
    if (!recordingMode && (!recognizer.supportsOnDeviceRecognition || !recognizer.available)) {
        complete(nil, @"系统离线听写不可用，未联网识别。", "speech_unavailable");
        return;
    }
    @try {
        const int run = attempt;
        setState(@"starting", nil, nil);
        micEvent("engine_init", NULL, 0);
        engine = [AVAudioEngine new];
        // 通知可能来自引擎内部队列，不能在回调中同步停机或析构。
        deviceObserver = [[NSNotificationCenter.defaultCenter addObserverForName:AVAudioEngineConfigurationChangeNotification object:engine queue:nil usingBlock:^(NSNotification *note) {
            dispatch_async(dispatch_get_main_queue(), ^{ configurationChanged(token, run); });
        }] retain];
        AVAudioInputNode *input = engine.inputNode;
        AVAudioFormat *hardware = [input inputFormatForBus:0];
        AVAudioFormat *format = [input outputFormatForBus:0];
        const char *formatIssue = logFormat(hardware, format);
        if (formatIssue) {
            if (run < 3) { retryOrStop(token, run, @"麦克风输入格式尚未就绪。", formatIssue); return; }
            complete(nil, @"系统默认麦克风不可用，请检查输入设备。", formatIssue);
            return;
        }
        inputRateHz = format.sampleRate;
        inputChannels = format.channelCount;
        voiceBuffer = [[LatheVoiceBuffer alloc] initWithRate:format.sampleRate recording:recordingMode || continuousMode];
        if (!voiceBuffer) { complete(nil, @"麦克风采样率不支持或录音缓冲区不可用。", "buffer_unavailable"); return; }
        if (continuousMode) [voiceBuffer enableListening:directMode];
        else if (!recordingMode) {
            prepareDictation(token, run);
            if (!task) { complete(nil, @"无法启动系统听写。", "dictation_start_failed"); return; }
        }
        LatheVoiceBuffer *samples = voiceBuffer;
        SFSpeechAudioBufferRecognitionRequest *destination = request;
        const BOOL continuous = continuousMode;
        __block BOOL waitingForAudio = YES;
        micEvent("tap_install", NULL, 0);
        [input installTapOnBus:0 bufferSize:1024 format:format block:^(AVAudioPCMBuffer *pcm, AVAudioTime *when) {
            if (!pcm.frameLength) return;
            if (continuous && (pcm.format.sampleRate != format.sampleRate || pcm.format.channelCount != format.channelCount)) {
                dispatch_async(dispatch_get_main_queue(), ^{ retryOrStop(token, run, @"麦克风音频帧格式发生变化，已停止收音。", "frame_format_changed"); });
                return;
            }
            NSString *issue = [samples append:pcm];
            if (issue) {
                dispatch_async(dispatch_get_main_queue(), ^{
                    if (active(token) && attempt == run && samples == voiceBuffer) complete(nil, issue, "buffer_append_failed");
                });
                return;
            }
            if (waitingForAudio) {
                waitingForAudio = NO;
                dispatch_async(dispatch_get_main_queue(), ^{
                    if (!active(token) || attempt != run || !engine) return;
                    firstFrame = YES;
                    micEvent("first_frame", NULL, 0);
                });
                if (!continuous) dispatch_after(dispatch_time(DISPATCH_TIME_NOW, 450 * NSEC_PER_MSEC), dispatch_get_main_queue(), ^{
                    if (!active(token) || attempt != run || !engine || ![snapshot[@"phase"] isEqual:@"starting"]) return;
                    micEvent("stable", NULL, 0);
                    setState(@"listening", nil, nil);
                });
            }
            if (destination) [destination appendAudioPCMBuffer:pcm];
        }];
        tapped = YES;
        micEvent("engine_start", NULL, 0);
        [engine prepare];
        NSError *error = nil;
        if (![engine startAndReturnError:&error]) {
            micEvent("engine", "engine_start_failed", error.code);
            complete(nil, audioIssue(@"无法启动默认麦克风。", error), "engine_start_failed");
            return;
        }
        micEvent("engine_started", NULL, 0);
        if (continuous) confirmListening(token, run, 0, NO);
        dispatch_after(dispatch_time(DISPATCH_TIME_NOW, 5 * NSEC_PER_SEC), dispatch_get_main_queue(), ^{
            if (active(token) && attempt == run && [snapshot[@"phase"] isEqual:@"starting"])
                complete(nil, @"麦克风未返回音频，请检查系统默认输入设备或蓝牙连接。", firstFrame ? "unstable_frames" : "no_first_frame");
        });
    } @catch (NSException *exception) {
        complete(nil, [NSString stringWithFormat:@"音频输入启动失败（%@），请检查默认麦克风。", exception.name], "startup_exception");
    }
}

static void authorizeMicrophone(int token) API_AVAILABLE(macos(10.15)) {
    micEvent("mic_authorize", NULL, 0);
    [AVCaptureDevice requestAccessForMediaType:AVMediaTypeAudio completionHandler:^(BOOL allowed) {
        dispatch_async(dispatch_get_main_queue(), ^{
            if (!active(token)) return;
            if (!allowed) {
                complete(nil, @"麦克风权限未获允许，请在系统设置 → 隐私与安全性 → 麦克风中允许 Lathe。", "mic_denied");
                return;
            }
            micEvent("mic_authorized", NULL, 0);
            startListening(token);
        });
    }];
}

static void authorize(int token) API_AVAILABLE(macos(10.15)) {
    if (recordingMode) { authorizeMicrophone(token); return; }
    micEvent("speech_authorize", NULL, 0);
    [SFSpeechRecognizer requestAuthorization:^(SFSpeechRecognizerAuthorizationStatus status) {
        dispatch_async(dispatch_get_main_queue(), ^{
            if (!active(token)) return;
            if (status != SFSpeechRecognizerAuthorizationStatusAuthorized) {
                complete(nil, @"语音识别权限未获允许，请检查系统设置。", "speech_denied");
                return;
            }
            micEvent("speech_authorized", NULL, 0);
            authorizeMicrophone(token);
        });
    }];
}

static void onMain(dispatch_block_t block) {
    if (NSThread.isMainThread) block();
    else dispatch_sync(dispatch_get_main_queue(), block);
}

// 只要前台仍在读取就续期。WebView 崩溃后不能让常驻模式无限占用麦克风。
static void watchListening(int token) {
    dispatch_after(dispatch_time(DISPATCH_TIME_NOW, 5 * NSEC_PER_SEC), dispatch_get_main_queue(), ^{
        if (!active(token)) return;
        if (NSProcessInfo.processInfo.systemUptime - lastRead > 12) {
            complete(nil, @"主控页面超过 12 秒未读取麦克风，已停止收音。请重新开启。", "reader_timeout");
            return;
        }
        if ([snapshot[@"phase"] isEqual:@"listening"]) {
            // 静音或面板暂停期间不会启动下一句，仍须响应系统撤权。
            if (@available(macOS 10.15, *)) {
                if (!checkListeningDevice(NO)) return;
            }
            if (!checkingInput && ![voiceBuffer takeHeartbeat]) {
                complete(nil, @"麦克风已停止返回音频，请检查输入设备或蓝牙连接。", "no_new_frames");
                return;
            }
        }
        watchListening(token);
    });
}

static char *startVoice(int english, int recording, BOOL continuous, BOOL direct, uintptr_t trace) {
    __block char *reply = NULL;
    onMain(^{
        if (@available(macOS 10.15, *)) {
            if (capturing) {
                stopTrace(trace, 0, "busy");
                reply = jsonState(@{@"phase": @"error", @"issue": @"已有语音输入正在运行，请先结束。"});
                return;
            }
            clearSpeech("cancelled");
            micTrace = trace;
            serial = serial == INT_MAX ? 1 : serial + 1;
            int token = current = serial;
            capturing = YES;
            recordingMode = recording != 0;
            continuousMode = continuous;
            directMode = direct;
            if (continuous && !recordingMode) waitingPhrases = [NSMutableArray new];
            if (!recordingMode) recognizer = [makeRecognizer(english) retain];
            attempt = 1;
            recoveries = 0;
            listeningDevice = kAudioObjectUnknown;
            setState(@"authorizing", nil, nil);
            observers = [NSMutableArray new];
            for (NSString *name in @[NSApplicationWillTerminateNotification, NSApplicationDidHideNotification, NSWindowDidMiniaturizeNotification]) {
                id observer = [NSNotificationCenter.defaultCenter addObserverForName:name object:nil queue:NSOperationQueue.mainQueue usingBlock:^(NSNotification *note) {
                    if (current != token) return;
                    if (continuousMode && capturing && ![note.name isEqual:NSApplicationWillTerminateNotification])
                        complete(nil, @"窗口已隐藏或最小化，已停止收音。请返回主控后重新开启。", "window_hidden");
                    else clearSpeech([note.name isEqual:NSApplicationWillTerminateNotification] ? "shutdown" : "window_hidden");
                }];
                [observers addObject:observer];
            }
            if (!recordingMode && !recognizer.supportsOnDeviceRecognition) complete(nil, @"该语言不支持本机听写。", "speech_unavailable");
            else authorize(token);
            reply = jsonState(snapshot);
            if (continuous) {
                lastRead = NSProcessInfo.processInfo.systemUptime;
                watchListening(token);
                return;
            }
            // 即使 WebView 崩溃或不再轮询，也必须独立停止采集并清除结果。
            dispatch_after(dispatch_time(DISPATCH_TIME_NOW, 60 * NSEC_PER_SEC), dispatch_get_main_queue(), ^{
                if (active(token) && ![snapshot[@"phase"] isEqual:@"transcribing"]) complete(nil, @"语音输入超过 60 秒，已取消。", "recording_timeout");
            });
            dispatch_after(dispatch_time(DISPATCH_TIME_NOW, 90 * NSEC_PER_SEC), dispatch_get_main_queue(), ^{
                if (current == token) clearSpeech("dictation_timeout");
            });
        } else stopTrace(trace, 0, "unsupported_system");
    });
    return reply;
}

char *latheSpeechStart(int english, int recording, uintptr_t trace) { return startVoice(english, recording, NO, NO, trace); }
char *latheListeningStart(int english, int recording, int direct, uintptr_t trace) { return startVoice(english, recording, YES, direct != 0, trace); }

// 常驻读取是唯一的分段出口。结果由调用者独占，不经状态轮询重复返回。
char *latheListeningRead(int token, const char *command) {
    __block NSMutableDictionary *state = nil;
    __block AVAudioPCMBuffer *audio = nil;
    onMain(^{
        if (current != token || !continuousMode) return;
        lastRead = NSProcessInfo.processInfo.systemUptime;
        state = [snapshot mutableCopy];
        if (!capturing) { clearSpeech("cancelled"); return; }
        NSString *action = [NSString stringWithUTF8String:command];
        if ((!directMode && ([action isEqual:@"cut"] || [action isEqual:@"discard"])) ||
            (![action isEqual:@"read"] && ![snapshot[@"phase"] isEqual:@"listening"])) {
            complete(nil, @"当前语音输入状态不允许此操作。", "invalid_action");
        } else if ([snapshot[@"phase"] isEqual:@"listening"]) {
            @try {
                AVAudioPCMBuffer *part = [voiceBuffer readListening:action ready:YES state:state];
                if ([state[@"issue"] length]) complete(nil, state[@"issue"], "read_failed");
                else if (recordingMode) audio = [part retain];
                else if (@available(macOS 10.15, *)) {
                    if (phraseText) {
                        state[@"text"] = phraseText;
                        [phraseText release]; phraseText = nil;
                    }
                    if (part) [waitingPhrases addObject:part];
                    if (waitingPhrases.count > 4) complete(nil, @"系统听写处理速度不足，已停止收音。请分段重试。", "dictation_backlog");
                    else recognizePhrase(token);
                    state[@"processing"] = [NSNumber numberWithBool:waitingPhrases.count > 0];
                }
            } @catch (NSException *exception) {
                complete(nil, @"本机语音分段失败，已停止收音。", "segment_exception");
            }
        }
        if (!capturing) { [state release]; state = [snapshot mutableCopy]; clearSpeech("cancelled"); }
    });
    @autoreleasepool {
        if (!state) return jsonState(@{@"id": @(token), @"phase": @"error", @"issue": @"常驻麦克风已关闭或过期。"});
        @try {
            if (audio) {
                NSString *issue = nil;
                NSData *wav = [LatheVoiceBuffer convertToWAV:audio issue:&issue];
                if (wav) state[@"wav"] = [wav base64EncodedStringWithOptions:0];
                else { state[@"phase"] = @"error"; state[@"issue"] = issue; }
            }
        } @catch (NSException *exception) {
            state[@"phase"] = @"error"; state[@"issue"] = @"本机语音分段转换失败，未上传。";
        } @finally { [audio release]; }
        if ([state[@"phase"] isEqual:@"error"]) onMain(^{ if (current == token) clearSpeech("conversion_failed"); });
        char *reply = jsonState(state);
        [state release];
        return reply;
    }
}

char *latheSpeechState(int token, int finish, int cancel) {
    __block char *reply = NULL;
    __block LatheVoiceBuffer *finished = nil;
    __block uintptr_t finishingTrace = 0;
    __block int finishingAttempt = 0;
    onMain(^{
        if (current != token || cancel) {
            if (current == token) clearSpeech("cancelled");
            reply = jsonState(@{@"id": @(token), @"phase": @"error", @"issue": @"语音输入已取消或过期。"});
            return;
        }
        if (continuousMode) {
            reply = jsonState(@{@"id": @(token), @"phase": @"error", @"issue": @"请使用常驻麦克风的分段操作。"});
            return;
        }
        if (finish && [snapshot[@"phase"] isEqual:@"listening"]) {
            if (recordingMode) {
                // 只让结束操作取得音频。先释放设备，再在绑定调用线程中转换。
                finished = [voiceBuffer retain];
                // 转换在绑定线程进行，可能与下次启动重叠。移交本次句柄，不提前报成功。
                finishingTrace = micTrace;
                finishingAttempt = attempt;
                micTrace = 0;
                clearSpeech("finished");
                return;
            }
            setState(@"transcribing", nil, nil);
            micEvent("transcribing", NULL, 0);
            stopInput();
            [request endAudio];
        }
        if ([snapshot[@"phase"] isEqual:@"listening"]) {
            NSMutableDictionary *state = [NSMutableDictionary dictionaryWithDictionary:snapshot];
            state[@"level"] = @([voiceBuffer level]);
            reply = jsonState(state);
        } else reply = jsonState(snapshot);
        if (!capturing) clearSpeech("cancelled");
    });
    if (finished) {
        @autoreleasepool {
            const char *outcome = "conversion_failed";
            @try {
                NSString *issue = nil;
                NSData *wav = [finished recordingWAV:&issue];
                if (wav) {
                    reply = jsonState(@{@"id": @(token), @"phase": @"finished", @"wav": [wav base64EncodedStringWithOptions:0]});
                    outcome = reply ? "finished" : "state_encoding_failed";
                } else reply = jsonState(@{@"id": @(token), @"phase": @"error", @"issue": issue});
            } @catch (NSException *exception) {
                reply = jsonState(@{@"id": @(token), @"phase": @"error", @"issue": @"本机音频转换失败，未上传。"});
            } @finally {
                [finished release];
                stopTrace(finishingTrace, finishingAttempt, outcome);
            }
        }
    }
    return reply;
}

void latheSpeechShutdown(void) {
    if (NSThread.isMainThread) clearSpeech("shutdown");
    else dispatch_async(dispatch_get_main_queue(), ^{ clearSpeech("shutdown"); });
}
