#pragma once
#include <stdint.h>

// 预检提示只返回界面。诊断通过独立的窄接口传递，不接收语音状态或 NSError。
typedef struct {
    const char *issue;
    const char *code;
} LatheVoiceCapability;

LatheVoiceCapability latheMicrophoneIssue(void);
LatheVoiceCapability latheSpeechIssue(int english);
char *latheSpeechStart(int english, int recording, uintptr_t trace);
char *latheListeningStart(int english, int recording, int direct, uintptr_t trace);
char *latheSpeechState(int id, int finish, int cancel);
char *latheListeningRead(int id, const char *action);
void latheSpeechShutdown(void);

typedef struct {
    const char *phase;
    const char *code;
    int attempt;
    int64_t systemCode;
    double hardwareHz, engineHz;
    uint32_t hardwareChannels, engineChannels;
} LatheMicEvent;

void latheMicDiagnostic(uintptr_t trace, LatheMicEvent event);
