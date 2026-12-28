//go:build darwin && cgo && !web

#import "control_pcm_darwin.h"
#import <math.h>

static const uint32_t outputRate = 16000;
static const uint32_t maxSeconds = 60;

@implementation LatheVoiceBuffer {
    double _rate;
    AVAudioPCMBuffer *_mono;
    BOOL _sealed;
    int _level;
    NSString *_failure;
    BOOL _listening, _direct, _muted, _receivedAudio;
    uint64_t _receivedFrames;
    AVAudioFrameCount _silent, _taken, _block, _blockSize;
    double _sum, _energy, _floor, _low, _high;
    unsigned _window;
    BOOL _speech;
}

- (instancetype)initWithRate:(double)rate recording:(BOOL)recording {
    self = [super init];
    if (!self) return nil;
    if (!isfinite(rate) || rate < 8000 || rate > 192000) { [self release]; return nil; }
    _rate = rate;
    if (recording) {
        AVAudioFormat *format = [[AVAudioFormat alloc] initStandardFormatWithSampleRate:rate channels:1];
        _mono = [[AVAudioPCMBuffer alloc] initWithPCMFormat:format frameCapacity:(AVAudioFrameCount)(rate * maxSeconds)];
        [format release];
        if (!_mono) { [self release]; return nil; }
    }
    return self;
}

- (void)dealloc {
    [_mono release];
    [super dealloc];
}

- (void)enableListening:(BOOL)direct {
    _listening = YES;
    _direct = direct;
    _blockSize = (AVAudioFrameCount)lround(_rate * 0.02);
}

// 直发的上限属于整条待发录音，不因停顿、试听而重置。转写则每句单独限长。
- (AVAudioFrameCount)remaining {
    return _direct ? _mono.frameCapacity - _taken : (AVAudioFrameCount)(_rate * 30);
}

// 与 listening.worklet.js 一致。按 20 ms 分析交流分量，不把 tap 大小或直流偏置当作语音。
// 首帧可能只有半个音节，从第二帧看起伏；短脉冲和稳定底噪不独立成句。
- (void)trackSpeech {
    const double mean = _sum / _block;
    const double rms = sqrt(fmax(0, _energy / _block - mean * mean));
    const double gate = _speech ? fmax(0.003, _floor * 1.4) : fmax(0.0045, _floor * 2);
    if (rms < gate) {
        _floor += (rms - _floor) * 0.08;
        _silent += _block;
        _window = 0;
    } else {
        ++_window;
        if (_window == 2) _low = _high = rms;
        if (_window > 2) { _low = fmin(_low, rms); _high = fmax(_high, rms); }
        if (_window >= 4 && _high > _low * 1.35) {
            _speech = YES;
            _window = 0;
        } else if (_window >= (_speech ? 15 : 7)) {
            // 持续、平稳的声音也可能在一句话中途出现。学习其音量，避免一直拖到上限。
            _floor = (_low + _high) * 0.5;
            _window = 0;
        }
        _silent = 0;
    }
    _block = 0;
    _sum = _energy = 0;
    if (_speech || _window) return;
    // 等待说话时只保留短前导；不计入本条录音的配额。
    AVAudioFrameCount keep = MIN((AVAudioFrameCount)(_rate * 0.18), [self remaining] / 2);
    if (_mono.frameLength > keep) {
        float *data = _mono.floatChannelData[0];
        memmove(data, data + _mono.frameLength - keep, keep * sizeof(float));
        _mono.frameLength = keep;
    }
    _silent = MIN(_silent, keep);
}

// 只做有界的单声道混合和电平计算。不要从 tap 中转换采样率、编码或操作 UI。
- (NSString *)append:(AVAudioPCMBuffer *)pcm {
    @synchronized (self) {
        if (_sealed || _failure || !pcm.frameLength) return nil;
        float *const *data = pcm.floatChannelData;
        const NSUInteger channels = pcm.format.channelCount, stride = pcm.stride;
        const AVAudioFrameCount length = pcm.frameLength, offset = _mono.frameLength;
        if (!data || !channels || !stride || pcm.format.sampleRate != _rate) {
            return _failure = @"麦克风输入格式发生变化，录音已中断，请检查输入设备。";
        }
        // 只判定设备是否仍在返回帧。正常静音、暂停录入和已满等待均是有效心跳。
        if (_listening) {
            _receivedAudio = YES;
            _receivedFrames += length;
        }
        const AVAudioFrameCount limit = _listening ? [self remaining] : 0;
        if (_listening && (_muted || !limit)) { _level = 0; return nil; }
        if (!_listening && _mono && length > _mono.frameCapacity - offset) {
            return _failure = @"录音超过 60 秒，已取消。";
        }
        const AVAudioFrameCount count = _listening ? MIN(length, limit - offset) : length;
        if (!count) return nil;
        float *samples = _mono ? _mono.floatChannelData[0] : NULL;
        AVAudioFrameCount size = offset;
        double energy = 0;
        for (AVAudioFrameCount i = 0; i < count; ++i) {
            float value = 0;
            for (NSUInteger ch = 0; ch < channels; ++ch) value += data[ch][i * stride];
            value /= channels;
            if (!isfinite(value)) return _failure = @"麦克风音频数据无效，已中断采集。";
            if (samples) samples[size++] = value;
            if (_listening) {
                _sum += value;
                _energy += value * value;
                if (++_block == _blockSize || size == limit) {
                    _mono.frameLength = size;
                    [self trackSpeech];
                    size = _mono.frameLength;
                }
            }
            energy += value * value;
        }
        if (_mono) _mono.frameLength = size;
        double rms = sqrt(energy / count);
        _level = rms > 0 ? (int)lround(fmin(100, fmax(0, 100 + 40 * log10(rms)))) : 0;
        return nil;
    }
}

- (BOOL)takeHeartbeat {
    @synchronized (self) {
        BOOL received = _receivedAudio;
        _receivedAudio = NO;
        return received;
    }
}

- (uint64_t)receivedFrames { @synchronized (self) { return _receivedFrames; } }
- (int)level { @synchronized (self) { return _level; } }
- (void)seal { @synchronized (self) { _sealed = YES; } }

// 主线程按序取段。只在锁内复制有效 PCM；识别、重采样和编码都不占用 tap 的锁。
- (AVAudioPCMBuffer *)readListening:(NSString *)action ready:(BOOL)ready state:(NSMutableDictionary *)state {
    @synchronized (self) {
        if (_failure) { state[@"issue"] = _failure; return nil; }
        BOOL cut = [action isEqual:@"cut"], discard = [action isEqual:@"discard"];
        if ([action isEqual:@"mute"]) _muted = YES;
        if ([action isEqual:@"resume"]) _muted = NO;
        BOOL limit = _mono.frameLength >= [self remaining];
        BOOL speech = _speech || (limit && _window && _taken && [self remaining] < _rate * 0.08);
        BOOL boundary = cut || _muted || limit || _silent >= _rate;
        // 等待断句期间的静音不先计时再扣回，碰到容量上限也只留短尾。
        AVAudioFrameCount tail = MIN(_silent, (AVAudioFrameCount)(_rate * 0.2));
        AVAudioFrameCount n = _mono.frameLength - (_silent - tail);
        AVAudioPCMBuffer *part = nil;
        if (!discard && speech && boundary && ready) {
            part = [[[AVAudioPCMBuffer alloc] initWithPCMFormat:_mono.format frameCapacity:n] autorelease];
            if (!part) { state[@"issue"] = @"无法分配语音片段缓冲区。"; return nil; }
            part.frameLength = n;
            memcpy(part.floatChannelData[0], _mono.floatChannelData[0], n * sizeof(float));
            if (_direct) _taken += n;
        }
        if (part || discard || cut || ((_muted || limit) && !speech)) {
            _mono.frameLength = _silent = _block = _window = 0;
            _sum = _energy = 0;
            _speech = NO;
        }
        if (discard || cut) _taken = 0;
        // Objective-C 的逻辑表达式可能装箱为 int，Go 的 bool 必须接收 JSON 布尔值。
        state[@"full"] = [NSNumber numberWithBool:_direct && _taken == _mono.frameCapacity];
        state[@"activeMs"] = @(_speech ? (int)ceil(n * 1000.0 / _rate) : 0);
        state[@"level"] = @(_muted ? 0 : _level);
        return part;
    }
}

// 在移除 tap 并封存后由 Finish 调用。WAV 不经过文件系统或全局快照。
- (NSData *)recordingWAV:(NSString **)issue {
    @synchronized (self) {
        if (!_sealed || _failure || !_mono.frameLength) {
            *issue = _failure ?: @"未采集到有效录音，请检查麦克风。";
            return nil;
        }
    }
    return [LatheVoiceBuffer convertToWAV:_mono issue:issue];
}

+ (NSData *)convertToWAV:(AVAudioPCMBuffer *)mono issue:(NSString **)issue {
    AVAudioFormat *target = [[[AVAudioFormat alloc] initWithCommonFormat:AVAudioPCMFormatInt16
        sampleRate:outputRate channels:1 interleaved:NO] autorelease];
    AVAudioConverter *converter = [[[AVAudioConverter alloc] initFromFormat:mono.format toFormat:target] autorelease];
    AVAudioPCMBuffer *source = [[[AVAudioPCMBuffer alloc] initWithPCMFormat:mono.format frameCapacity:8192] autorelease];
    AVAudioPCMBuffer *dest = [[[AVAudioPCMBuffer alloc] initWithPCMFormat:target frameCapacity:2048] autorelease];
    if (!converter || !source || !dest) {
        *issue = @"本机无法初始化 WAV 转换器。";
        return nil;
    }
    __block AVAudioFrameCount offset = 0;
    AVAudioConverterInputBlock read = ^AVAudioBuffer *(AVAudioPacketCount count, AVAudioConverterInputStatus *status) {
        if (offset == mono.frameLength) {
            *status = AVAudioConverterInputStatus_EndOfStream;
            return nil;
        }
        AVAudioFrameCount n = MIN(MIN(count, source.frameCapacity), mono.frameLength - offset);
        source.frameLength = n;
        memcpy(source.floatChannelData[0], mono.floatChannelData[0] + offset, n * sizeof(float));
        offset += n;
        *status = AVAudioConverterInputStatus_HaveData;
        return source;
    };
    NSMutableData *wav = [NSMutableData dataWithLength:44];
    for (;;) {
        NSError *error = nil;
        dest.frameLength = 0;
        AVAudioConverterOutputStatus status = [converter convertToBuffer:dest error:&error withInputFromBlock:read];
        if (status == AVAudioConverterOutputStatus_Error || error) {
            *issue = [NSString stringWithFormat:@"本机 WAV 转换失败（%ld）。", (long)error.code];
            return nil;
        }
        if (dest.frameLength) [wav appendBytes:dest.int16ChannelData[0] length:dest.frameLength * 2];
        if (wav.length > 44 + maxSeconds * outputRate * 2) {
            *issue = @"转换后的录音超过 60 秒，已取消。";
            return nil;
        }
        if (status == AVAudioConverterOutputStatus_EndOfStream) break;
        if (!dest.frameLength) { *issue = @"本机 WAV 转换未产生音频。"; return nil; }
    }
    if (wav.length == 44 || offset != mono.frameLength) { *issue = @"本机 WAV 转换不完整。"; return nil; }
    // 支持的两种 macOS 架构均为小端，PCM16 单声道，16 kHz。
    uint8_t *header = wav.mutableBytes;
    memcpy(header, "RIFF....WAVEfmt \x10\0\0\0\1\0\1\0\x80\x3e\0\0\0\x7d\0\0\2\0\x10\0data", 40);
    uint32_t size = (uint32_t)wav.length - 8, bytes = (uint32_t)wav.length - 44;
    memcpy(header + 4, &size, sizeof(size));
    memcpy(header + 40, &bytes, sizeof(bytes));
    return wav;
}
@end
