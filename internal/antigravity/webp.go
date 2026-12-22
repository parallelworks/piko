package antigravity

import (
	"encoding/binary"
	"slices"
)

// The flags of a WebP's VP8X chunk.
const (
	webpAnimation = 1 << 1
	webpAlpha     = 1 << 4
)

// webpFrame is an animated WebP's first frame as a still one, which Go's decoder reads where it can't an animation; nil when the file is cut short or holds no frame that fits it. animated is false for any other data.
func webpFrame(data []byte) (still []byte, animated bool) {
	if len(data) < 30 || string(data[:4]) != "RIFF" || string(data[8:16]) != "WEBPVP8X" || data[20]&webpAnimation == 0 {
		return nil, false
	}
	size := int64(binary.LittleEndian.Uint32(data[4:]))
	if size < 4 || size > int64(len(data)-8) {
		return nil, true
	}
	framed := false
	for rest := data[12 : 8+size]; len(rest) > 0; {
		if len(rest) < 8 {
			return nil, true
		}
		length := int64(binary.LittleEndian.Uint32(rest[4:]))
		// Chunks are padded to an even length.
		end := 8 + length + length&1
		if end > int64(len(rest)) {
			return nil, true
		}
		if !framed && string(rest[:4]) == "ANMF" && length >= 16 {
			still, framed = stillWebP(data[24:30], rest[8:24], rest[24:end]), true
		}
		rest = rest[end:]
	}
	return still, true
}

// stillWebP is a frame as a file of its own, under a header naming the frame's size, which Go's decoder holds the image to; nil for a frame larger than its canvas, which could take any amount of memory to decode.
func stillWebP(canvas, frame, image []byte) []byte {
	size := frame[6:12]
	if uint24(size) > uint24(canvas) || uint24(size[3:]) > uint24(canvas[3:]) {
		return nil
	}
	flags := byte(0)
	if len(image) >= 4 && string(image[:4]) == "ALPH" {
		flags = webpAlpha
	}
	body := slices.Concat([]byte("WEBPVP8X\x0a\x00\x00\x00"), []byte{flags, 0, 0, 0}, size, image)
	return slices.Concat([]byte("RIFF"), binary.LittleEndian.AppendUint32(nil, uint32(len(body))), body)
}

func uint24(b []byte) int { return int(b[0]) | int(b[1])<<8 | int(b[2])<<16 }
