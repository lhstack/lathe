package generation

import (
	"encoding/binary"
	"errors"
)

// Validate the movie header before sending user media to the Files API. No
// external probe, shell command or decoding of the media stream is required.
func validateVideoDuration(data []byte) error {
	movie := mp4Box(data, "moov")
	header := mp4Box(movie, "mvhd")
	if len(header) < 20 {
		return errors.New("无法读取 MP4 时长，请使用包含电影头的完整视频")
	}
	var scale, ticks uint64
	switch header[0] {
	case 0:
		scale = uint64(binary.BigEndian.Uint32(header[12:16]))
		ticks = uint64(binary.BigEndian.Uint32(header[16:20]))
	case 1:
		if len(header) < 32 {
			return errors.New("MP4 电影头不完整")
		}
		scale = uint64(binary.BigEndian.Uint32(header[20:24]))
		ticks = binary.BigEndian.Uint64(header[24:32])
	default:
		return errors.New("不支持的 MP4 电影头版本")
	}
	if scale == 0 || ticks == 0 || ticks > 15*scale {
		return errors.New("视频编辑需要时长不超过 15 秒的 MP4 视频")
	}
	return nil
}

func mp4Box(data []byte, name string) []byte {
	for len(data) >= 8 {
		header := 8
		size := uint64(binary.BigEndian.Uint32(data[:4]))
		if size == 0 {
			size = uint64(len(data))
		} else if size == 1 {
			if len(data) < 16 {
				return nil
			}
			size = binary.BigEndian.Uint64(data[8:16])
			header = 16
		}
		if size < uint64(header) || size > uint64(len(data)) {
			return nil
		}
		if string(data[4:8]) == name {
			return data[header:size]
		}
		data = data[size:]
	}
	return nil
}
