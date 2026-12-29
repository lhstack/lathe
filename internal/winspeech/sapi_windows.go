//go:build windows && !web

// Package winspeech 只将内存中的单声道 16 kHz PCM16 交给 Windows 桌面 SAPI。
// 不创建共享识别器，不使用系统默认音频输入，也不需要 cgo 或外部进程。
package winspeech

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var ErrNotInstalled = errors.New("未安装对应语言的 Windows 桌面听写引擎")

// Windows SDK sapi.h 中的 COM 接口槽位（含继承的 IUnknown 等方法）。
const (
	setID      = 15 // ISpObjectTokenCategory
	enumTokens = 18
	nextToken  = 3 // IEnumSpObjectTokens

	setRecognizer     = 7 // ISpRecognizer
	setInput          = 9
	createRecoContext = 12
	setRecoState      = 17

	setNotifyWin32Event = 7 // ISpRecoContext
	waitForNotifyEvent  = 8
	setInterest         = 10
	getEvents           = 11
	createGrammar       = 14

	loadDictation     = 20 // ISpRecoGrammar
	setDictationState = 22
	getText           = 5  // ISpRecoResult
	setBaseStream     = 15 // ISpStream
)

var (
	ole32                = windows.NewLazySystemDLL("ole32.dll")
	coCreateInstance     = ole32.NewProc("CoCreateInstance")
	createStreamOnGlobal = ole32.NewProc("CreateStreamOnHGlobal")
)

type object struct{ vtable *[23]uintptr }

func hresult(hr uintptr) error {
	if int32(hr) < 0 {
		return fmt.Errorf("SAPI HRESULT 0x%08X", uint32(hr))
	}
	return nil
}

// COM 调用同步消费指针；标记变参中的指针，确保调用期间 Go 不回收或移动它们。
//
//go:uintptrescapes
func (o *object) call(slot int, args ...uintptr) error {
	params := append([]uintptr{uintptr(unsafe.Pointer(o))}, args...)
	hr, _, _ := syscall.SyscallN(o.vtable[slot], params...)
	return hresult(hr)
}

func (o *object) release() { syscall.SyscallN(o.vtable[2], uintptr(unsafe.Pointer(o))) }

func create(classID, interfaceID string) (*object, error) {
	clsid, err := windows.GUIDFromString(classID)
	if err != nil {
		return nil, err
	}
	iid, err := windows.GUIDFromString(interfaceID)
	if err != nil {
		return nil, err
	}
	var obj *object
	hr, _, _ := coCreateInstance.Call(uintptr(unsafe.Pointer(&clsid)), 0, 1, // CLSCTX_INPROC_SERVER
		uintptr(unsafe.Pointer(&iid)), uintptr(unsafe.Pointer(&obj)))
	return obj, hresult(hr)
}

// 每次操作在一个线程内完成初始化、调用及逆序释放。探测只枚举引擎，不开始识别。
func withToken(lang string, use func(*object) error) error {
	var language string
	switch lang {
	case "zh-CN":
		language = "804"
	case "en-US":
		language = "409"
	default:
		return errors.New("请选择支持的听写语言")
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	// S_FALSE 表示线程已在同一套间内初始化，仍需配对 CoUninitialize。
	if err := windows.CoInitializeEx(0, windows.COINIT_MULTITHREADED); err != nil && err != syscall.Errno(1) {
		return err
	}
	defer windows.CoUninitialize()

	category, err := create("{A910187F-0C7A-45AC-92CC-59EDAFB77B53}", "{2D3D3845-39AF-4850-BBF9-40B49780011D}")
	if err != nil {
		return err
	}
	defer category.release()
	path, _ := windows.UTF16PtrFromString(`HKEY_LOCAL_MACHINE\SOFTWARE\Microsoft\Speech\Recognizers`)
	if err := category.call(setID, uintptr(unsafe.Pointer(path)), 0); err != nil {
		return err
	}
	filter, _ := windows.UTF16PtrFromString("Language=" + language + ";Vendor=Microsoft;Dictation")
	var tokens, token *object
	if err := category.call(enumTokens, uintptr(unsafe.Pointer(filter)), 0, uintptr(unsafe.Pointer(&tokens))); err != nil {
		return err
	}
	defer tokens.release()
	var fetched uint32
	if err := tokens.call(nextToken, 1, uintptr(unsafe.Pointer(&token)), uintptr(unsafe.Pointer(&fetched))); err != nil {
		return err
	}
	if fetched == 0 {
		return ErrNotInstalled
	}
	defer token.release()
	return use(token)
}

func Check(lang string) error {
	return withToken(lang, func(*object) error { return nil })
}

func Recognize(ctx context.Context, lang string, pcm []byte) (string, error) {
	if len(pcm) == 0 || len(pcm)%2 != 0 || len(pcm) > 32000*60 {
		return "", errors.New("无效的听写音频长度")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	var text string
	err := withToken(lang, func(token *object) error {
		recognizer, err := create("{41B89B6B-9399-11D2-9623-00C04F8EE628}", "{C2B5F241-DAA0-4507-9E16-5A1EAA2B7A5C}")
		if err != nil {
			return err
		}
		defer recognizer.release()
		if err := recognizer.call(setRecognizer, uintptr(unsafe.Pointer(token))); err != nil {
			return fmt.Errorf("SetRecognizer: %w", err)
		}
		if err := bindPCM(recognizer, pcm); err != nil {
			return fmt.Errorf("SetInput: %w", err)
		}
		var reco *object
		if err := recognizer.call(createRecoContext, uintptr(unsafe.Pointer(&reco))); err != nil {
			return fmt.Errorf("CreateRecoContext: %w", err)
		}
		defer reco.release()
		text, err = dictate(ctx, reco)
		if err != nil {
			// SPRST_INACTIVE_WITH_PURGE：终止剩余输入，不接受部分结果。
			return errors.Join(err, recognizer.call(setRecoState, 3))
		}
		return nil
	})
	return text, err
}

func bindPCM(recognizer *object, pcm []byte) error {
	// IStream 复制 PCM，最后一个引用释放时自动释放 HGLOBAL。
	var memory *object
	hr, _, _ := createStreamOnGlobal.Call(0, 1, uintptr(unsafe.Pointer(&memory)))
	if err := hresult(hr); err != nil {
		return err
	}
	defer memory.release()
	var written uint32
	if err := memory.call(4, uintptr(unsafe.Pointer(&pcm[0])), uintptr(len(pcm)), uintptr(unsafe.Pointer(&written))); err != nil {
		return err
	}
	if int(written) != len(pcm) {
		return errors.New("Windows 听写音频写入不完整")
	}
	// IStream::Seek 的第一个参数 LARGE_INTEGER 在 Win32 占两个栈槽。
	var err error
	if unsafe.Sizeof(uintptr(0)) == 4 {
		err = memory.call(5, 0, 0, 0, 0)
	} else {
		err = memory.call(5, 0, 0, 0)
	}
	if err != nil {
		return err
	}
	stream, err := create("{715D9C59-4442-11D2-9605-00C04F8EE628}", "{12E3CCA9-7518-44C5-A5E7-BA5A79CB929E}")
	if err != nil {
		return err
	}
	defer stream.release()
	format, err := windows.GUIDFromString("{C31ADBAE-527F-4FF5-A230-F62BB61FF70C}") // SPDFID_WaveFormatEx
	if err != nil {
		return err
	}
	wave := struct {
		Format, Channels uint16
		Rate, Bytes      uint32
		Align, Bits, Ext uint16
	}{1, 1, 16000, 32000, 2, 16, 0}
	if err := stream.call(setBaseStream, uintptr(unsafe.Pointer(memory)), uintptr(unsafe.Pointer(&format)), uintptr(unsafe.Pointer(&wave))); err != nil {
		return err
	}
	return recognizer.call(setInput, uintptr(unsafe.Pointer(stream)), 0)
}

const (
	endStream   = 34                                            // SPEI_END_SR_STREAM
	recognition = 38                                            // SPEI_RECOGNITION
	interest    = 1<<endStream | 1<<recognition | 1<<30 | 1<<33 // SPFEI_FLAGCHECK
)

// SPEVENT 的最后一个字是联合体：RECOGNITION 为 ISpRecoResult*，END_SR_STREAM 为 HRESULT。
type speechEvent struct {
	id, kind uint16
	stream   uint32
	offset   uint64
	flags    uintptr
	param    uintptr
}

func dictate(ctx context.Context, reco *object) (string, error) {
	if err := reco.call(setNotifyWin32Event); err != nil {
		return "", err
	}
	var grammar *object
	var err error
	if unsafe.Sizeof(uintptr(0)) == 4 {
		const lo, hi = interest & 0xffffffff, interest >> 32
		err = reco.call(setInterest, lo, hi, lo, hi)
		if err == nil {
			err = reco.call(createGrammar, 1, 0, uintptr(unsafe.Pointer(&grammar)))
		}
	} else {
		mask := uint64(interest)
		err = reco.call(setInterest, uintptr(mask), uintptr(mask))
		if err == nil {
			err = reco.call(createGrammar, 1, uintptr(unsafe.Pointer(&grammar)))
		}
	}
	if err != nil {
		return "", err
	}
	defer grammar.release()
	if err := grammar.call(loadDictation, 0, 0); err != nil {
		return "", fmt.Errorf("LoadDictation: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := grammar.call(setDictationState, 1); err != nil {
		return "", fmt.Errorf("SetDictationState: %w", err)
	}
	var phrases []string
	for ctx.Err() == nil {
		var event speechEvent
		var fetched uint32
		if err := reco.call(getEvents, 1, uintptr(unsafe.Pointer(&event)), uintptr(unsafe.Pointer(&fetched))); err != nil {
			return "", err
		}
		if fetched == 0 {
			if err := reco.call(waitForNotifyEvent, 80); err != nil {
				return "", err
			}
			continue
		}
		switch event.id {
		case endStream:
			if err := hresult(event.param); err != nil {
				return "", err
			}
			return strings.Join(phrases, " "), nil
		case recognition:
			if event.kind != 2 || event.param == 0 { // SPET_LPARAM_IS_OBJECT
				return "", errors.New("Windows 返回的听写事件无效")
			}
			result := *(**object)(unsafe.Pointer(&event.param))
			text, err := result.text()
			result.release()
			if err != nil {
				return "", err
			}
			if text != "" {
				phrases = append(phrases, text)
			}
		}
	}
	return "", ctx.Err()
}

func (result *object) text() (string, error) {
	var text *uint16
	if err := result.call(getText, 0, 0xffffffff, 1, uintptr(unsafe.Pointer(&text)), 0); err != nil {
		return "", err
	}
	defer windows.CoTaskMemFree(unsafe.Pointer(text))
	return strings.TrimSpace(windows.UTF16PtrToString(text)), nil
}
